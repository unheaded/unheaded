// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

// Pages, and what is owed. A page at once (the immediate list under
// delivery: digest, every page under delivery: immediate) goes the same way
// whoever starts it, Alertmanager's notification or the mailer's own tick:
//
//  1. What is news is written down as owed before anything is sent: a page
//     key nobody was told of, or one whose alert began after the mail that
//     told of it. The state is on the disk before the relay is spoken to, so
//     a process that ends inside the send still owes the mail.
//  2. One mail carries everything that is owed. What it told is told; what
//     the relay refused, or did not answer for, stays owed and is tried
//     again by the tick.
//  3. An intrusion's page stays owed when its alert ends (these alerts end
//     two minutes after the touch): it goes at the first moment it can and
//     says that it is over. Only a page that was told leaves the list. Any
//     other page that ends unmailed is a line in the digest.
//
// How many mails an intrusion may cost, from the first:
//
//   - one a key (alert name, host, decoy) and mailer.immediate_key_window: a
//     key that fires again inside its window waits for the window's end;
//   - as any mail while the caps are fresh (max_per_hour, max_per_day);
//   - then mailer.immediate_past_cap a day past a spent cap, each at once;
//   - then one mail a window, the first of them at once, which names every
//     place touched since the last. So whatever else is going on, a touch is
//     told inside one window, and a flood is one mail an hour.

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// unansweredMax is how many mails in a row the relay takes whole and does
// not answer before it counts as a relay that is broken, and how many
// copies of one mail are handed to it before the tries become rare.
const unansweredMax = 2

// tries counts how often one mail was handed to the relay with no answer: a
// try is written down before the send and taken back when the relay refuses
// (a refused mail is not delivered and costs no copy). From the second one
// on the next waits, a window first and then twice as long each time.
type tries struct {
	N     int       `json:"n,omitempty"`
	First time.Time `json:"first"`
	Next  time.Time `json:"next"`
}

func (t tries) may(now time.Time) bool { return !now.Before(t.Next) }

func (t *tries) begin(now time.Time, window time.Duration) {
	if t.N == 0 {
		t.First = now
	}
	if t.N++; t.N >= unansweredMax {
		t.Next = now.Add(max(window, now.Sub(t.First)))
	}
}

// owedPage is one alert whose page at once has not gone.
type owedPage struct {
	Alert   Alert     `json:"alert"`
	Since   time.Time `json:"since"`          // owed since
	First   time.Time `json:"first"`          // when the first touch that is owed began
	Touches int       `json:"touches"`        // how often it fired while it was owed
	Ended   time.Time `json:"ended"`          // zero: it still fires, as far as is known
	Why     string    `json:"why"`            // new, window, capped, refused, unanswered
	Tries   tries     `json:"tries,omitzero"` // hand-overs the relay did not answer
}

// toldPage is a page key a mail has told of and that still fires.
type toldPage struct {
	At     time.Time `json:"at"`     // when the last mail that named it went
	Alerts []string  `json:"alerts"` // the fingerprints under it at the last notification
}

// window is the time one page key, and one mail past the allowance, has for
// itself.
func (m *Mailer) window() time.Duration {
	if m.cfg.ImmediateKeyWindow > 0 {
		return m.cfg.ImmediateKeyWindow
	}
	return time.Hour
}

func (m *Mailer) intrusion(a Alert) bool { return m.cfg.Immediate[a.Labels["alertname"]] }

// whyOwed is the reason a page has not gone, for a person.
func (m *Mailer) whyOwed(why string) string {
	switch why {
	case "capped":
		return "the caps held it"
	case "window":
		return "the last one for it was under " + m.window().String() + " old"
	case "unanswered":
		return "the relay took it and did not answer"
	case "refused":
		return "the relay refused it"
	}
	return "it was being sent when the mailer stopped"
}

// Page mails an Alertmanager page notification only when it says something
// new: something starts firing, or everything has stopped. Tier changes and
// partial recoveries are recorded as "unchanged", not mailed; a page still
// burning after Settings.Reminder is mailed again. One incident: two mails.
func (m *Mailer) Page(w Webhook) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	defer m.publish()
	return m.page(w)
}

// page is Page's work. Called with m.mu held.
func (m *Mailer) page(w Webhook) error {
	if m.cfg.digestOnly() {
		// Only the alerts on the immediate list are mailed now; the rest
		// are kept, as tickets are, and lead the digest.
		var now, later []Alert
		for _, a := range w.Alerts {
			if m.intrusion(a) {
				now = append(now, a)
			} else {
				later = append(later, a)
			}
		}
		for _, a := range later {
			delete(m.st.OwedPages, ticketKey(a)) // it left the list while it was owed: a ticket like the others
			if _, open := m.st.Tickets[ticketKey(a)]; !open && a.Status != "resolved" {
				m.record(Message{Urgency: "page", Subject: "[page] " + name(a) + ": firing"}, "digest")
			}
		}
		m.keep(later, true)
		if len(now) == 0 {
			return m.save()
		}
		w.Alerts = now
	}
	firing, resolved := split(w.Alerts)
	if len(firing)+len(resolved) == 0 {
		return nil
	}
	now := m.now()
	m.endOwed(resolved, now)
	fresh := m.oweNews(firing, now)
	// What a person was told is firing, and no longer is, leaves the list
	// here: the next time is news, whether or not an all-clear ever went.
	var ended []string
	names := m.pageNames(firing)
	for _, n := range m.st.PageFiring {
		if !contains(names, n) {
			ended = append(ended, n)
		}
	}
	for n, told := range m.st.PageTold {
		if contains(names, n) {
			told.Alerts = m.printsOf(firing, n)
			m.st.PageTold[n] = told
		}
	}
	if m.anyDue(now) {
		m.forget(ended)
		err := m.sendOwed(firing, resolved, now)
		if len(m.st.OwedPages) > 0 && len(ended) > 0 {
			// The mail that would have said so did not go.
			m.st.Resolved = append(m.st.Resolved, fmt.Sprintf("%s: over at %s", strings.Join(ended, ", "), now.In(m.cfg.Loc).Format("Jan 2 15:04")))
			err = errors.Join(err, m.save())
		}
		return err
	}
	switch {
	case len(names) == 0 && len(ended) > 0:
		return m.allClear(ended, resolved, now)
	case len(names) == 0:
		return m.save() // a resolution nobody was told about
	}
	m.forget(ended)
	if now.Sub(m.st.PageMailedAt) >= m.cfg.Reminder && len(m.st.PageFiring) > 0 {
		if m.wouldHold(nil) {
			return m.save() // a reminder waits for the caps and is not owed
		}
		var b strings.Builder
		m.writePage(&b, firing, nil, resolved)
		_, err := m.hand(parcel{msg: Message{Urgency: "page", Subject: "[still burning] " + strings.Join(names, ", "), Body: b.String()},
			sent: func() { m.st.PageMailedAt = now }})
		if errors.Is(err, errUnconfirmed) {
			m.st.PageMailedAt = now
			err = nil
		}
		return errors.Join(err, m.save())
	}
	if fresh || len(m.st.OwedPages) == 0 {
		m.record(Message{Urgency: "page", Subject: "[page] " + strings.Join(names, ", ") + ": firing"}, "unchanged")
	}
	return m.save()
}

// oweNews writes down as owed every firing alert whose page key nobody was
// told of, and says whether there was one that was not owed already.
func (m *Mailer) oweNews(firing []Alert, now time.Time) (fresh bool) {
	began := m.pageBegan(firing)
	for _, a := range firing {
		key, n := ticketKey(a), m.pageKey(a)
		if o, owed := m.st.OwedPages[key]; owed {
			// Owed already. Touched again after it ended, or begun anew: one
			// page still, that says how often.
			if !o.Ended.IsZero() || a.StartsAt.After(o.Alert.StartsAt) {
				o.Touches++
				o.Ended = time.Time{}
			}
			o.Alert = a
			m.st.OwedPages[key] = o
			continue
		}
		if contains(m.st.PageFiring, n) {
			// Told already, and still the same one: all of it began before the
			// mail that told of it. One that began since is another, even when
			// nobody was told that the one before had ended: the all-clear was
			// held by a cap, refused by the relay, or never came because the
			// host went off for the night.
			at := m.st.PageMailedAt
			if t, known := m.st.PageTold[n]; known {
				at = t.At
			}
			if !began[n].After(at) {
				continue
			}
		}
		o := owedPage{Alert: a, Since: now, First: a.StartsAt, Touches: 1, Why: "new"}
		if m.keyMailedRecently(n, now) {
			o.Why = "window"
		}
		if m.st.OwedPages == nil {
			m.st.OwedPages = map[string]owedPage{}
		}
		m.st.OwedPages[key] = o
		fresh = true
	}
	return fresh
}

// endOwed notes that alerts ended whose page is owed. An intrusion stays
// owed; any other page is settled as a line in the next digest.
func (m *Mailer) endOwed(alerts []Alert, now time.Time) {
	for _, a := range alerts {
		key := ticketKey(a)
		o, owed := m.st.OwedPages[key]
		switch {
		case !owed:
		case m.intrusion(a):
			if o.Ended.IsZero() {
				o.Ended = now
				m.st.OwedPages[key] = o
			}
		default:
			delete(m.st.OwedPages, key)
			m.st.Resolved = append(m.st.Resolved, fmt.Sprintf("%s: fired %s and has ended; the page for it was never mailed (%s)",
				m.pageKey(a), o.Since.In(m.cfg.Loc).Format("Jan 2 15:04"), m.whyOwed(o.Why)))
		}
	}
}

// due reports whether an owed page may be tried now: it is not inside its
// key's window, and not waiting after tries nobody answered.
func (m *Mailer) due(o owedPage, now time.Time) bool {
	return o.Tries.may(now) && !m.keyMailedRecently(m.pageKey(o.Alert), now)
}

func (m *Mailer) anyDue(now time.Time) bool {
	for _, o := range m.st.OwedPages {
		if m.due(o, now) {
			return true
		}
	}
	return false
}

// owedCheck tries what is owed, by the mailer itself. Called with m.mu held,
// from the tick.
func (m *Mailer) owedCheck() error {
	now := m.now()
	if !m.anyDue(now) {
		return nil
	}
	return m.sendOwed(nil, nil, now)
}

// sendOwed sends one mail with everything that is owed. firing and resolved
// are Alertmanager's notification, when one is what started it: the mail
// then says what else fires and what has ended. Called with m.mu held.
func (m *Mailer) sendOwed(firing, resolved []Alert, now time.Time) error {
	keys := m.owedKeys()
	var allow *allowance
	fresh := false
	for _, k := range keys {
		o := m.st.OwedPages[k]
		if m.intrusion(o.Alert) {
			allow = m.intrusionAllowance()
		}
		fresh = fresh || (m.due(o, now) && o.Why != "capped")
	}
	if m.wouldHold(allow) && !fresh {
		if firing == nil && resolved == nil {
			return nil // the tick: held, said once, and still held
		}
		return m.save()
	}
	var b strings.Builder
	owed := make([]owedPage, 0, len(keys))
	for _, k := range keys {
		owed = append(owed, m.st.OwedPages[k])
	}
	m.writePage(&b, firing, owed, resolved)
	before := map[string]tries{}
	why := func(w string) {
		for _, k := range keys {
			if o := m.st.OwedPages[k]; m.due(o, now) || w != "capped" {
				o.Why = w
				m.st.OwedPages[k] = o
			}
		}
	}
	outcome, err := m.hand(parcel{
		msg: Message{Urgency: "page", Subject: m.pageSubject(firing, owed), Body: b.String()}, allow: allow,
		begin: func() {
			for _, k := range keys {
				o := m.st.OwedPages[k]
				before[k] = o.Tries
				o.Tries.begin(now, m.window())
				m.st.OwedPages[k] = o
			}
		},
		refused: func() {
			for _, k := range keys {
				o := m.st.OwedPages[k]
				o.Tries = before[k]
				m.st.OwedPages[k] = o
			}
			why("refused")
		},
		sent: func() { m.toldOwed(firing, now) },
	})
	switch {
	case held(outcome):
		why("capped")
	case errors.Is(err, errUnconfirmed):
		why("unanswered")
		err = nil // the mailer tries again by itself; Alertmanager need not
	}
	if serr := m.save(); err == nil {
		err = serr
	}
	return err
}

// owedKeys is what is owed, the newest first.
func (m *Mailer) owedKeys() []string {
	keys := make([]string, 0, len(m.st.OwedPages))
	for k := range m.st.OwedPages {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := m.st.OwedPages[keys[i]], m.st.OwedPages[keys[j]]
		if !a.Alert.StartsAt.Equal(b.Alert.StartsAt) {
			return a.Alert.StartsAt.After(b.Alert.StartsAt)
		}
		return keys[i] < keys[j]
	})
	return keys
}

// toldOwed is the state after a mail that carried everything owed: each is
// told, and those that still fire are what a person knows to be firing.
func (m *Mailer) toldOwed(firing []Alert, now time.Time) {
	names := m.pageNames(firing)
	var fires []Alert
	for _, o := range m.st.OwedPages {
		n := m.pageKey(o.Alert)
		if !contains(names, n) {
			names = append(names, n)
		}
		if o.Ended.IsZero() {
			fires = append(fires, o.Alert)
		}
	}
	m.markKeysMailed(names, now)
	m.st.OwedPages = nil
	m.st.PageMailedAt = now
	if m.st.PageTold == nil {
		m.st.PageTold = map[string]toldPage{}
	}
	fires = append(fires, firing...)
	for _, n := range m.pageNames(fires) {
		m.st.PageTold[n] = toldPage{At: now, Alerts: m.printsOf(fires, n)}
		if !contains(m.st.PageFiring, n) {
			m.st.PageFiring = append(m.st.PageFiring, n)
		}
	}
	sort.Strings(m.st.PageFiring)
}

// printsOf is the fingerprints of the alerts under one page key.
func (m *Mailer) printsOf(as []Alert, n string) []string {
	var out []string
	for _, a := range as {
		if m.pageKey(a) == n && a.Fingerprint != "" && !contains(out, a.Fingerprint) {
			out = append(out, a.Fingerprint)
		}
	}
	sort.Strings(out)
	return out
}

// forget takes names out of what a person knows to be firing.
func (m *Mailer) forget(names []string) {
	var left []string
	for _, n := range m.st.PageFiring {
		if contains(names, n) {
			delete(m.st.PageTold, n)
		} else {
			left = append(left, n)
		}
	}
	m.st.PageFiring = left
}

// allClear says that what was told has stopped. The caps hold it like any
// mail, and then the digest says it; refused, it is Alertmanager's to hand
// over again.
func (m *Mailer) allClear(ended []string, resolved []Alert, now time.Time) error {
	var b strings.Builder
	m.writePage(&b, nil, nil, resolved)
	outcome, err := m.hand(parcel{msg: Message{Urgency: "page", Subject: "[resolved] " + strings.Join(ended, ", "), Body: b.String()},
		sent: func() { m.forget(ended); m.st.PageMailedAt = now }})
	if held(outcome) || errors.Is(err, errUnconfirmed) {
		m.forget(ended)
		m.st.Resolved = append(m.st.Resolved, fmt.Sprintf("%s: over at %s", strings.Join(ended, ", "), now.In(m.cfg.Loc).Format("Jan 2 15:04")))
		err = nil
	}
	return errors.Join(err, m.save())
}

// pageSubject names what is owed, and beside it what else fires. More than
// three places are the newest and a number.
func (m *Mailer) pageSubject(firing []Alert, owed []owedPage) string {
	var names []string
	over, intrusions, slo := true, true, false
	for _, o := range owed {
		if n := m.pageKey(o.Alert); !contains(names, n) {
			names = append(names, n)
		}
		over = over && !o.Ended.IsZero()
		intrusions = intrusions && m.intrusion(o.Alert)
		slo = slo || o.Alert.Labels["slo"] != ""
	}
	if over {
		if len(owed) == 1 {
			return fmt.Sprintf("[page] %s: fired %s, has ended", names[0], owed[0].First.In(m.cfg.Loc).Format("15:04"))
		}
	} else {
		for _, n := range m.pageNames(firing) {
			if !contains(names, n) {
				names = append(names, n)
			}
		}
	}
	if len(names) > 3 && intrusions {
		return fmt.Sprintf("[page] %s and %d more places touched", names[0], len(names)-1)
	}
	sort.Strings(names)
	// An SLO page says its budget is burning; a promoted cause alert (no slo
	// label, e.g. HeartbeatMissing) only that it fires.
	what := ": firing"
	switch {
	case over:
		what = ": fired, and over"
	case slo:
		what = ": error budget burning"
	}
	return "[page] " + strings.Join(names, ", ") + what
}

// writePage is a page's text: what burns, what fired and was over before a
// mail could go, what has ended.
func (m *Mailer) writePage(b *strings.Builder, firing []Alert, owed []owedPage, resolved []Alert) {
	burning := append([]Alert{}, firing...)
	seen := map[string]bool{}
	for _, a := range firing {
		seen[ticketKey(a)] = true
	}
	var over []owedPage
	for _, o := range owed {
		key := ticketKey(o.Alert)
		switch {
		case !o.Ended.IsZero():
			over = append(over, o)
		case !seen[key]:
			burning = append(burning, o.Alert)
		}
		seen[key] = true
	}
	if len(burning) > 0 {
		b.WriteString("Burning now:\n\n")
		for _, a := range burning {
			writeAlert(b, a)
		}
	}
	if len(over) > 0 {
		b.WriteString("Fired, and over before a mail could go:\n\n")
		for _, o := range over {
			m.writeOwed(b, o)
		}
	}
	var told []Alert
	for _, a := range resolved {
		if !seen[ticketKey(a)] {
			told = append(told, a)
		}
	}
	if len(told) > 0 {
		b.WriteString("Resolved:\n\n")
		for _, a := range told {
			fmt.Fprintf(b, "- %s%s, since %s\n", name(a), tierNote(a), a.StartsAt.In(m.cfg.Loc).Format("Jan 2 15:04"))
		}
		b.WriteString("\n")
	}
	b.WriteString(footer)
}

// writeOwed is one owed page: the alert, when it fired and how often, whether
// it is over, and why no mail went before.
func (m *Mailer) writeOwed(b *strings.Builder, o owedPage) {
	alertLines(b, o.Alert)
	at := func(t time.Time) string { return t.In(m.cfg.Loc).Format("Jan 2 15:04 MST") }
	line := "  Fired " + at(o.First)
	if !o.Ended.IsZero() {
		line += ", has ended"
	}
	if o.Touches > 1 {
		line += fmt.Sprintf("; %d times, the last at %s", o.Touches, at(o.Alert.StartsAt))
	}
	fmt.Fprintf(b, "%s. Not mailed before: %s.\n\n", line, m.whyOwed(o.Why))
}
