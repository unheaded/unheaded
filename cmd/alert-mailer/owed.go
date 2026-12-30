// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

// Pages, and what is owed. A page at once (the immediate list under
// delivery: digest, every page under delivery: immediate) goes the same way
// whoever starts it, Alertmanager's notification or the mailer's own tick:
//
//  1. What is news is written down as owed before anything is sent: an
//     intrusion's alert that began at a time no mail has told of, whether it
//     is handed over as firing or only as ended; any other page whose key
//     nobody was told of. The state is on the disk before the relay is spoken
//     to, so a process that ends inside the send still owes the mail.
//  2. One mail carries everything that is owed. What it told is told; what
//     the relay refused, or did not answer for, stays owed and is tried
//     again by the tick.
//  3. An intrusion's page stays owed when its alert ends (these alerts end
//     two minutes after the touch): it goes at the first moment it can and
//     says that it is over. Only a page that was told leaves the list. Any
//     other page that ends unmailed is a line in the digest.
//  4. That a told intrusion is over is a line in the digest and never a mail
//     (Stevie, 2026-12-26). Any other page's end, under delivery: immediate,
//     is a mail.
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
// on the next waits, a window first and then twice as long each time, at most
// longestWait windows. Any mail the relay accepts ends the wait.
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
		t.Next = now.Add(min(max(window, now.Sub(t.First)), longestWait*window))
	}
}

// longestWait bounds the wait after an unanswered mail, in windows: a relay
// that is mended is found within that.
const longestWait = 4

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

// toldAlert is an alert a mail has told of: its page key, when it began, when
// the mail went, and whether it still fires as far as is known. It is kept
// after its end for toldKept, longer than Alertmanager keeps its notification
// log (120 h): the end of a touch may be handed over late, and a second touch
// only as an end, and each is told apart by its start.
type toldAlert struct {
	Key   string    `json:"key"`
	Start time.Time `json:"start"`
	At    time.Time `json:"at"`
	Fires bool      `json:"fires,omitempty"`
}

const toldKept = 7 * 24 * time.Hour

// toldByName is the record of a page key told by a version that knew names
// only (migrateTold): which alert it was is not known.
const toldByName = "name/"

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
	w.Alerts = m.takeCanary(w.Alerts)
	if w.Truncated > 0 {
		m.cut("pages", w.Truncated)
	}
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
	fresh := m.news(firing, resolved, now)
	names, ended := m.pageNames(firing), m.endedPages(firing)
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
		return m.save() // an intrusion is over: a line in the digest, or nothing nobody was told about
	}
	m.forget(ended)
	if now.Sub(m.st.PageMailedAt) >= m.cfg.Reminder && m.anyTold(names) {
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

// news holds a notification against what is owed and what was told, writes
// down as owed what is neither, and says whether there was any.
func (m *Mailer) news(firing, resolved []Alert, now time.Time) (fresh bool) {
	began := m.pageBegan(firing)
	for _, a := range append(append([]Alert{}, firing...), resolved...) {
		key, n, over := ticketKey(a), m.pageKey(a), a.Status == "resolved"
		if o, owed := m.st.OwedPages[key]; owed {
			switch {
			case over && !m.intrusion(a):
				delete(m.st.OwedPages, key)
				m.st.Resolved = append(m.st.Resolved, fmt.Sprintf("%s: fired %s and has ended; the page for it was never mailed (%s)",
					n, o.Since.In(m.cfg.Loc).Format("Jan 2 15:04"), m.whyOwed(o.Why)))
				continue
			case !a.StartsAt.Equal(o.Alert.StartsAt):
				o.Touches++ // touched again: one page still, that says how often, and does not wait for old tries
				o.Ended, o.Tries = time.Time{}, tries{}
			case !over:
				o.Ended = time.Time{}
			}
			if over && o.Ended.IsZero() {
				o.Ended = now
			}
			o.Alert = a
			m.st.OwedPages[key] = o
			continue
		}
		if t, told := m.told(a, began[n]); told {
			if over && t.Fires && m.intrusion(a) {
				m.st.Resolved = append(m.st.Resolved, fmt.Sprintf("%s: fired %s, over at %s", n, a.StartsAt.In(m.cfg.Loc).Format("Jan 2 15:04"), now.In(m.cfg.Loc).Format("Jan 2 15:04")))
			}
			if t.Fires = !over; !over || m.intrusion(a) {
				m.st.Told[key] = t
			}
			continue
		}
		if over && !m.intrusion(a) {
			continue
		}
		// Alertmanager's log outlives a night off and knows an alert by its
		// labels alone: the touch of the next morning may be handed over as
		// ended and never as firing. It is news all the same.
		o := owedPage{Alert: a, Since: now, First: a.StartsAt, Touches: 1, Why: "new"}
		if over {
			o.Ended = now
		}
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

// told is the record of a mail that told of this alert, and whether there is
// one. An intrusion is judged by its own start, whatever else fires under its
// key and whatever the clock did. Any other page is judged by its key: a
// second tier that joins a burn already told of is no news, so what counts is
// when the oldest of them began.
func (m *Mailer) told(a Alert, began time.Time) (toldAlert, bool) {
	n := m.pageKey(a)
	old, byName := m.st.Told[toldByName+n]
	if m.intrusion(a) {
		if t, ok := m.st.Told[ticketKey(a)]; ok {
			return t, t.Start.Equal(a.StartsAt)
		}
		return toldAlert{Key: n, Start: a.StartsAt, At: old.At, Fires: true}, byName && !a.StartsAt.After(old.At)
	}
	for _, t := range m.st.Told {
		if t.Key == n && t.Fires && !began.After(t.At) {
			return toldAlert{Key: n, Start: a.StartsAt, At: t.At, Fires: true}, true
		}
	}
	return toldAlert{}, false
}

// anyTold reports whether a mail has told of one of the names.
func (m *Mailer) anyTold(names []string) bool {
	for _, t := range m.st.Told {
		if t.Fires && contains(names, t.Key) {
			return true
		}
	}
	return false
}

// endedPages is the keys a person knows to be firing that are no intrusion
// and are not in the notification any more.
func (m *Mailer) endedPages(firing []Alert) []string {
	names := m.pageNames(firing)
	var out []string
	for _, t := range m.st.Told {
		if n, _, _ := strings.Cut(t.Key, "{"); t.Fires && !m.cfg.Immediate[n] && !contains(names, t.Key) && !contains(out, t.Key) {
			out = append(out, t.Key)
		}
	}
	sort.Strings(out)
	return out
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
		sent: func() { m.toldOwed(now); m.st.PageMailedAt = now },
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

// toldOwed is the state after a mail that carried everything owed.
func (m *Mailer) toldOwed(now time.Time) {
	if m.st.Told == nil {
		m.st.Told = map[string]toldAlert{}
	}
	for key, t := range m.st.Told {
		if now.Sub(t.At) > toldKept && (!t.Fires || strings.HasPrefix(key, toldByName)) {
			delete(m.st.Told, key)
		}
	}
	for key, o := range m.st.OwedPages {
		m.st.Told[key] = toldAlert{Key: m.pageKey(o.Alert), Start: o.Alert.StartsAt, At: now, Fires: o.Ended.IsZero()}
	}
	m.st.OwedPages = nil
}

// forget drops the records of page keys.
func (m *Mailer) forget(names []string) {
	for key, t := range m.st.Told {
		if contains(names, t.Key) {
			delete(m.st.Told, key)
		}
	}
}

// allClear says that pages that are no intrusion have stopped. The caps hold
// it like any mail, and then the digest says it; refused, it is
// Alertmanager's to hand over again.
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
		// The newest place, and every other kind of alert once: a canary key
		// used is not to be hidden behind the touches after it.
		first, _, _ := strings.Cut(names[0], "{")
		kinds := []string{first}
		for _, n := range names {
			if k, _, _ := strings.Cut(n, "{"); !contains(kinds, k) {
				kinds = append(kinds, k)
			}
		}
		also := ""
		if len(kinds) > 1 {
			also = " (" + strings.Join(kinds[1:], ", ") + " too)"
		}
		return fmt.Sprintf("[page] %s and %d more places touched%s", names[0], len(names)-1, also)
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
	m.writeKinds(b, burning, over)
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

// headFrom is how many alerts a page tells of before it begins with a line for
// each kind, and headNewest how many of a kind that line names.
const (
	headFrom   = 10
	headNewest = 3
)

// writeKinds begins a long page: a line for each kind, with how many there are
// and the newest, the rarest kind first. A flood of one kind does not bury
// the one alert of another. The processes of one tunnel program are one kind.
func (m *Mailer) writeKinds(b *strings.Builder, burning []Alert, over []owedPage) {
	all := append([]Alert{}, burning...)
	for _, o := range over {
		all = append(all, o.Alert)
	}
	if len(all) < headFrom {
		return
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].StartsAt.After(all[j].StartsAt) })
	kinds := map[string][]Alert{}
	var order []string // the newest first
	for _, a := range all {
		k := name(a)
		if m.intrusion(a) {
			k, _, _ = strings.Cut(m.pageKey(a), ",process=")
			if a.Labels["process"] != "" {
				k += "}"
			}
		}
		if len(kinds[k]) == 0 {
			order = append(order, k)
		}
		kinds[k] = append(kinds[k], a)
	}
	sort.SliceStable(order, func(i, j int) bool { return len(kinds[order[i]]) < len(kinds[order[j]]) })
	fmt.Fprintf(b, "%d alerts, the rarest kind first:\n", len(all))
	for _, k := range order {
		as := kinds[k]
		var newest []string
		for _, a := range as[:min(len(as), headNewest)] {
			newest = append(newest, strings.TrimSpace(a.Labels["process"]+" ("+a.StartsAt.In(m.cfg.Loc).Format("Jan 2 15:04")+")"))
		}
		sep := ": "
		if len(as) > 1 {
			sep = ", the newest: "
		}
		fmt.Fprintf(b, "- %d x %s%s%s\n", len(as), k, sep, strings.Join(newest, ", "))
	}
	b.WriteString("\n")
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
