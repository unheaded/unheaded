// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

// Two mailers, one digest a day (Stevie, 2026-11-17: "one digest email per
// day"; S-MONITOR-MONITORS D15; ADR-150 answer 13). The primary takes the
// alerts and sends the day's digest. The standby runs on the other host, takes
// no alert, and sends the day's digest only when the primary did not.
//
// What one mailer knows of the other is what the other host's warden carries
// in its beats (beat.go): the other mailer's role, its road to a mail, and the
// last day whose digest it dealt with. From that, in plain words:
//
//  1. The day is split in time. With digest_at D and mailer.standby_delay S,
//     the primary may send the day's digest from D until D + S/2 and not after;
//     the standby may send it from D + S on and not before. The half of S
//     between them is longer than a beat takes to carry the primary's word
//     across, clock difference included, so the two never write at once.
//  2. A primary that could not send inside its time (the relay refused)
//     gives the day up: its alerts stay open and lead tomorrow's digest. It
//     does not try again that day, so a relay that comes back at noon cannot
//     make a second digest after the standby's. With no other mailer named
//     (ALERT_MAILER_PEER unset) there is nobody to give the day to, and it
//     keeps trying all day, as before.
//  3. The standby sends only on the primary's own word, carried by its
//     host's warden: a beat of that host, taken at or after D + S, that holds
//     the primary mailer's answer (or says the mailer gave none) and whose
//     digest day is not today. That beat was made after the primary's time
//     ended, so it is final. A beat of a warden that has not asked its mailer
//     yet shows the host alive and is no word.
//  4. A beat that says the primary dealt with today ends the standby's day
//     with nothing sent, whenever it comes. (The reverse does not hold: the
//     primary does not ask what the standby did; see 6.)
//  5. When the standby cannot tell (the primary's host is silent, or its
//     last beat is from before D + S) it sends no digest. Silence does not
//     say whether the primary is dead or only cut off, and a cut-off primary
//     has sent its own. The standby says once in its outbox that it holds
//     the day, and sends the moment a beat gives it rule 3's word. That the
//     primary's host is silent is told apart from the digest: a line for the
//     next digest, or with beat.immediate one mail at once per outage, which
//     says that the host is silent and that no digest will come from it. So
//     a day on which the primary's whole host is dead is one mail from the
//     standby, not silence.
//  6. A role is a setting, written down on each host (with another mailer
//     named there is no default), and never the other host's word: nothing a
//     beat says makes a primary stop sending. Inside its own time the primary
//     sends whatever the other host claims, so the key of the other host's
//     warden cannot silence it. Each mailer tells its own warden its role and
//     the beat carries it over, so two mailers set to the same role are seen
//     on the first beat: unheaded_alert_mailer_role_conflict is 1 on both, the
//     log says so, and every digest says so in its first line until one
//     setting is changed. Two primaries each go on as primaries: that is two
//     digests on a day both have something to say, each naming the fault.
//     Of two standbys, neither of which takes an alert, the one whose host
//     name sorts first sends the digest as a primary would, so that one mail
//     a day still says the settings are wrong.
//
// What this cannot do: a primary that sends its digest and stops within one
// beat interval, before its warden has asked it again, is seen by the standby
// as a mailer that did not send. Phase 6's delivery receipt, which the warden
// reads from a file, closes that.

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"unheaded/pkg/expectations"
)

// beatFinding is one host the mailer holds as silent or with its alert path
// down, from when it opened until beats are in order again: one outage.
type beatFinding struct {
	Kind   string    `json:"kind"`           // beatSilent or beatPathDown, as it is now
	Since  time.Time `json:"since"`          // when the outage began, this mailer's clock
	Mailed bool      `json:"mailed"`         // the mail at once for this outage went
	Owed   bool      `json:"owed,omitempty"` // it is this mailer's to send and has not gone
	// Deferred: why the mail that is owed may not go yet: "window" (the last
	// one for this host is under immediate_key_window old), "capped",
	// "refused" or "unanswered" by this mailer's own relay.
	// Written down once; it goes at the first tick that lets it, if the
	// outage still stands. OwedSaid: how many mails that go at once and wait
	// on that host a mail from here has told of.
	Deferred string `json:"deferred,omitempty"`
	OwedSaid int    `json:"owed_said,omitempty"`
	// Tries this mailer's own relay did not answer; TriedFor: how many waited
	// there when they began, so that one more is tried at once.
	Tries    tries `json:"tries,omitzero"`
	TriedFor int   `json:"tried_for,omitempty"`
}

// peerView is the other mailer's host as its beats show it; the zero view
// with no beats or no peer.
func (m *Mailer) peerView(now time.Time) beatView {
	if m.beats == nil || m.role.peer == "" {
		return beatView{State: beatUnknown}
	}
	return m.beats.of(m.role.peer, now)
}

// actingRole is the role this mailer acts in for the day's digest, and
// whether the other mailer says it has the same one (rule 6). A primary is
// a primary whatever the other says. Of two standbys the host whose name
// sorts first acts as the primary.
func (m *Mailer) actingRole(peer beatView) (role string, conflict bool) {
	role = m.role.role
	if m.role.peer == "" || peer.Role == "" || peer.Role != role {
		return role, false
	}
	if role == expectations.RoleStandby && m.role.host < m.role.peer {
		role = expectations.RolePrimary
	}
	return role, true
}

// conflictNote is the first line of a digest while both mailers are set to
// the same role: this mailer's own settings and its own words.
func (m *Mailer) conflictNote() string {
	if m.role.role == expectations.RolePrimary {
		return fmt.Sprintf("Both mailers are set primary (ALERT_MAILER_ROLE on %s and on %s): each sends its own digest until one is set standby.\n\n", m.role.host, m.role.peer)
	}
	return fmt.Sprintf("Both mailers are set standby (ALERT_MAILER_ROLE on %s and on %s): neither takes an alert until one is set primary.\n\n", m.role.host, m.role.peer)
}

// digestTurn is whose turn the day's digest is at now.
type digestTurn int

const (
	turnSend     digestTurn = iota // this mailer sends
	turnWait                       // not yet, or not known: nothing is sent and the day stays open
	turnDone                       // the other mailer dealt with the day
	turnYield                      // the primary's time is over: the day is the standby's
	turnHeldBack                   // the standby cannot tell (rule 5)
)

// digestTurn decides rules 1 to 5 for a digest that is due (now is at or
// after due, and this mailer has not dealt with today).
func (m *Mailer) digestTurn(now, due time.Time) digestTurn {
	if m.role.peer == "" {
		return turnSend
	}
	peer := m.peerView(now)
	role, _ := m.actingRole(peer)
	delay := m.cfg.StandbyDelay
	if role == expectations.RolePrimary {
		// Rules 1, 2 and 6: its own time and nothing else. What the other
		// host says of its mailer's day or role does not enter into it.
		if now.Before(due.Add(delay / 2)) {
			return turnSend
		}
		return turnYield
	}
	// Rule 4: the primary has dealt with today.
	if peer.DigestDay != "" && peer.DigestDay >= m.today() {
		return turnDone
	}
	standbyFrom := due.Add(delay)
	if now.Before(standbyFrom) {
		return turnWait
	}
	switch {
	case peer.State == beatSilent:
		// Rule 5: no word, and none to wait for.
		return turnHeldBack
	case peer.State == beatUnknown, peer.LastSeen.Before(standbyFrom), !peer.Word:
		// The host beats, or this mailer has only just started, or the
		// primary's warden has not asked its mailer yet: the beat that
		// says it is a beat interval or two away. A word that does not
		// come for a whole silence window is no word (rule 5).
		from := standbyFrom
		if m.started.After(from) {
			from = m.started
		}
		if now.Sub(from) > m.cfg.BeatSilentAfter {
			return turnHeldBack
		}
		return turnWait
	}
	// Rule 3: the word of the primary's mailer, by its host's warden, heard
	// in the standby's time.
	return turnSend
}

// beatCheck judges every expected host and writes down what changed: an
// outage opens once and closes once. Called with m.mu held, from Tick.
func (m *Mailer) beatCheck() error {
	if m.beats == nil {
		return nil
	}
	now := m.now()
	peer := m.peerView(now)
	role, conflict := m.actingRole(peer)
	if conflict != m.conflictSaid {
		m.conflictSaid = conflict
		if conflict {
			log.Error().Str("host", m.role.host).Str("peer", m.role.peer).Str("set", m.role.role).Str("acting", role).
				Msg("both mailers are set to the same role (ALERT_MAILER_ROLE): two primaries each send a digest; of two standbys the host whose name sorts first sends it")
		}
	}
	var firstErr error
	changed := false
	for _, v := range m.beats.views(now) {
		open, was := m.st.BeatOpen[v.Host]
		switch v.State {
		case beatSilent, beatPathDown:
			if !was {
				open = beatFinding{Since: beatSince(v)}
			}
			// Written down once when the outage opens, and once more when
			// it changes its kind (a silent host that beats again and says
			// its alert path is down): the same outage, other news.
			if open.Kind != v.State {
				m.record(Message{Urgency: "page", Subject: "[page] " + beatSubject(v.Host, v.State)}, "digest")
			}
			open.Kind = v.State
			atOnce, waiting := m.beatAtOnce(v)
			// Fewer wait than were told of: some went or ended, and the
			// next one that waits is news.
			open.OwedSaid = min(open.OwedSaid, waiting)
			switch {
			case waiting > open.OwedSaid:
				// Mail that goes at once waits on that host and cannot
				// leave it: said now, whatever was said of the outage.
				if err := m.mailBeat(v, now, &open, waiting); err != nil && firstErr == nil {
					firstErr = err
				}
			case atOnce && !open.Mailed:
				if err := m.mailBeat(v, now, &open, 0); err != nil && firstErr == nil {
					firstErr = err
				}
			default:
				open.Owed = false // said, or not this mailer's to say at once: the digest has it
			}
			if cur, ok := m.st.BeatOpen[v.Host]; !ok || cur != open {
				if m.st.BeatOpen == nil {
					m.st.BeatOpen = map[string]beatFinding{}
				}
				m.st.BeatOpen[v.Host] = open
				changed = true
			}
		case beatOK, beatAway:
			if was {
				delete(m.st.BeatOpen, v.Host)
				end := "in order again at"
				if v.State == beatAway {
					end = "heard again when it was shut down at"
				}
				line := fmt.Sprintf("%s: %s since %s, %s %s", v.Host, beatWords(open.Kind),
					open.Since.In(m.cfg.Loc).Format("Jan 2 15:04"), end, v.LastSeen.In(m.cfg.Loc).Format("Jan 2 15:04"))
				if open.Owed {
					line += "; the mail at once for it never went (" + m.deferredWhy(open.Deferred) + ")"
				}
				if v.State == beatAway && open.Kind == beatPathDown {
					// Shut down with its road to a mail still broken: that is
					// nothing that was resolved.
					m.st.StillDown = append(m.st.StillDown, fmt.Sprintf("%s: %s since %s, and was still down when the host was shut down at %s", v.Host, beatWords(open.Kind),
						open.Since.In(m.cfg.Loc).Format("Jan 2 15:04"), v.LastSeen.In(m.cfg.Loc).Format("Jan 2 15:04")))
				} else {
					m.st.Resolved = append(m.st.Resolved, line)
				}
				m.record(Message{Urgency: "page", Subject: "[page] " + v.Host + " back"}, "digest")
				changed = true
			}
		}
		// beatUnknown: nothing is known, so nothing opens and nothing closes.
	}
	if changed {
		if err := m.save(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// deferredWhy is why a mail at once has not gone, for a person.
func (m *Mailer) deferredWhy(why string) string {
	switch why {
	case "window":
		return "the last one for this host is under " + m.cfg.ImmediateKeyWindow.String() + " old"
	case "":
		return "it has not been tried yet"
	}
	return m.whyOwed(why)
}

// beatAtOnce says whether a host's outage is this mailer's to mail at once,
// and how many mails that go at once wait on that host for this one to say.
//
// One outage is said at once by one mailer, the one that can; said by both
// it is the same news twice.
//
// A standby mails at once about one host only, the primary's: that host's
// alert path is the one a person is told by. With beat.immediate it does so
// when the primary's mailer cannot say it itself: its host is silent, or
// its mailer does not answer its own warden. A primary whose mailer answers
// and has only lost Alertmanager (no-receipt) mails that itself
// (pipelineCheck). And whatever beat.immediate says, the standby mails when
// the primary says its relay refuses and mail that goes at once waits there
// (an intrusion page, which no ruling holds for the digest; the pipeline's
// mail; a beat's). A relay that refused the digest and nothing else is no
// mail at once: the digest goes by the day's rule, and the standby's says
// why it writes. The standby's own warden's silence is the primary's to say.
//
// A primary mails at once for a beat only under delivery: immediate, where
// every finding is a page; but not for its own host when a standby with
// beat.immediate is named, which says that one.
func (m *Mailer) beatAtOnce(v beatView) (atOnce bool, waiting int) {
	if m.role.role == expectations.RoleStandby {
		if v.Host != m.role.peer {
			return false, 0
		}
		if v.State == beatPathDown && relayDown(v.Path) {
			waiting = v.Owed
		}
		// A relay that takes mail and answers none may be losing all of it, and
		// the primary cannot say so by that relay.
		gone := v.State == beatSilent || v.Path == expectations.PathNoAnswer || v.Path == expectations.PathRelaySilent
		return m.cfg.BeatImmediate && gone, waiting
	}
	if m.cfg.digestOnly() {
		return false, 0
	}
	standbysToSay := v.Host == m.role.host && m.role.peer != "" && m.cfg.BeatImmediate
	return !standbysToSay, 0
}

// beatSince is when the state a view is in began.
func beatSince(v beatView) time.Time {
	if v.State == beatPathDown && !v.PathSince.IsZero() {
		return v.PathSince
	}
	return v.SilentSince
}

func beatWords(kind string) string {
	if kind == beatPathDown {
		return "alert path down"
	}
	return "silent"
}

// beatSubject is the few words of a subject: the host from this mailer's own
// settings, the state in this file's words.
func beatSubject(host, state string) string {
	if state == beatPathDown {
		return host + " up, alert path down"
	}
	return host + " silent"
}

// beatLine is one host's line for a mail. Every word is this mailer's own:
// the host from its settings, the times from its clock but the two the
// sender's mailer gave, which are bounded numbers printed as times.
func (m *Mailer) beatLine(v beatView) string {
	at := func(t time.Time) string { return t.In(m.cfg.Loc).Format("Jan 2 15:04 MST") }
	switch {
	case v.State == beatSilent && v.Leaving:
		return fmt.Sprintf("%s silent since %s, when it was shut down (its warden said so); it has not come back in over %s (beat.planned_max).", v.Host, at(v.LastSeen), m.cfg.BeatPlannedMax)
	case v.State == beatSilent && v.LastSeen.IsZero():
		return fmt.Sprintf("%s silent: no beat from its warden since this mailer started at %s. Nothing is known about %s's signals.", v.Host, at(v.SilentSince), v.Host) + m.refusedNote(v)
	case v.State == beatSilent:
		return fmt.Sprintf("%s silent since %s: no beat from its warden for over %s. Nothing is known about %s's signals.", v.Host, at(v.SilentSince), m.cfg.BeatSilentAfter, v.Host) + m.refusedNote(v)
	case v.Path == expectations.PathNoAnswer:
		return fmt.Sprintf("%s up, alert path down since %s: its mailer does not answer its own warden.", v.Host, at(beatSince(v)))
	case relayDown(v.Path):
		line := fmt.Sprintf("%s up, alert path down since %s: its mailer cannot send, its relay has refused its mail since %s.", v.Host, at(beatSince(v)), at(time.Unix(v.RefusedSince, 0)))
		if v.Path == expectations.PathRelaySilent {
			line = fmt.Sprintf("%s up, alert path down since %s: its relay takes its mail and does not answer, since %s; what it was given may not have arrived.", v.Host, at(beatSince(v)), at(time.Unix(v.RefusedSince, 0)))
		}
		if v.Owed > 0 {
			line += fmt.Sprintf(" %d mail(s) of the kind that goes at once (an intrusion alert is one) wait there and have not left %s.", v.Owed, v.Host)
		}
		return line
	case v.LastReceipt > 0:
		return fmt.Sprintf("%s up, alert path down since %s: its mailer has had no receipt from Alertmanager since %s.", v.Host, at(beatSince(v)), at(time.Unix(v.LastReceipt, 0)))
	}
	return fmt.Sprintf("%s up, alert path down since %s: its mailer has had no receipt from Alertmanager.", v.Host, at(beatSince(v)))
}

// refusedNote is the second sentence of a silent host's line when the beats'
// door has refused requests since the silence began: the host may be alive
// and its beats not taken (a clock more than the token allows apart, a key,
// this mailer's own settings). The door cannot say whose they were.
func (m *Mailer) refusedNote(v beatView) string {
	n, last := m.beats.refusedSince(v.SilentSince)
	if n == 0 {
		return ""
	}
	return fmt.Sprintf(" The beats' listener here has refused %d request(s) since then, the last at %s: %s may be alive and its beats not taken (its clock, its key, or this mailer's settings).",
		n, last.In(m.cfg.Loc).Format("Jan 2 15:04 MST"), v.Host)
}

// mailBeat sends the mail at once of an outage: under the caps, and at most
// once per immediate_key_window for a host. It is owed until it has gone:
// the relay refused it or did not answer (the error), or it may not go yet
// (the window, a spent cap), which is written down once in the outage's
// Deferred; every tick tries again for as long as the outage stands. waiting
// is not 0 for the mail that says so many mails wait on that host, an
// intrusion page among them: it does not wait for the window and has the
// intrusions' allowance past a spent cap.
func (m *Mailer) mailBeat(v beatView, now time.Time, open *beatFinding, waiting int) error {
	key := "beat/" + v.Host
	subject := "[page] " + beatSubject(v.Host, v.State)
	open.Owed = true
	var allow *allowance
	if waiting > 0 {
		allow = m.intrusionAllowance()
		if waiting > open.TriedFor {
			open.Tries, open.TriedFor = tries{}, waiting
		}
	} else if t, ok := m.st.BeatMailed[key]; ok && m.cfg.ImmediateKeyWindow > 0 && now.Sub(t) < m.cfg.ImmediateKeyWindow {
		if open.Deferred != "window" {
			open.Deferred = "window"
			m.record(Message{Urgency: "page", Subject: subject}, "unchanged")
		}
		return nil
	}
	if !open.Tries.may(now) || (open.Deferred == "capped" && m.wouldHold(allow)) {
		return nil // said once, and it still may not go
	}
	body := m.beatLine(v) + "\n"
	if v.Host == m.role.peer {
		body += fmt.Sprintf("Until it is in order again no alert of %s's can reach you by its own mailer, an intrusion alert included.\n", v.Host)
		if v.State == beatSilent && m.role.role == expectations.RoleStandby {
			body += fmt.Sprintf("If its mailer is gone with it, no digest comes from %s while this lasts. None comes from here: this mailer cannot tell whether %s sent its own, and holds the day's.\n", v.Host, v.Host)
		}
	}
	body += fmt.Sprintf("This mail comes from the mailer on %s, once for this outage.\n  Runbook: wiki/Alerting.md#beats\n\n%s", m.role.host, footer)
	// The finding is in the state the send begins with, owed: a process that
	// ends inside the send finds it so.
	put := func() {
		if m.st.BeatOpen == nil {
			m.st.BeatOpen = map[string]beatFinding{}
		}
		m.st.BeatOpen[v.Host] = *open
	}
	before := open.Tries
	outcome, err := m.hand(parcel{msg: Message{Urgency: "page", Subject: subject, Body: body}, allow: allow,
		begin:   func() { open.Tries.begin(now, m.window()); put() },
		refused: func() { open.Tries, open.Deferred = before, "refused"; put() },
		sent: func() {
			open.Mailed, open.Owed, open.Deferred, open.Tries, open.TriedFor = true, false, "", tries{}, 0
			if waiting > 0 {
				open.OwedSaid = waiting
			}
			if m.st.BeatMailed == nil {
				m.st.BeatMailed = map[string]time.Time{}
			}
			m.st.BeatMailed[key] = now
			put()
		},
	})
	switch {
	case held(outcome):
		open.Deferred = "capped"
	case outcome == "unconfirmed":
		open.Deferred = "unanswered"
	}
	return err
}

// beatDigest is what the open outages add to a digest: the subject's words
// and the lines, in the order of the hosts' names.
func (m *Mailer) beatDigest(now time.Time) (subject string, lines []string) {
	if m.beats == nil || len(m.st.BeatOpen) == 0 {
		return "", nil
	}
	hosts := make([]string, 0, len(m.st.BeatOpen))
	for h := range m.st.BeatOpen {
		hosts = append(hosts, h)
	}
	sort.Strings(hosts)
	for _, h := range hosts {
		v := m.beats.of(h, now)
		if v.State != beatSilent && v.State != beatPathDown {
			// In order again since the last judgement: the next tick closes it.
			v.State = m.st.BeatOpen[h].Kind
		}
		subject += ", " + beatSubject(h, v.State)
		line := m.beatLine(v)
		if f := m.st.BeatOpen[h]; f.Owed {
			line += " The mail at once for it has not gone: " + m.deferredWhy(f.Deferred) + "."
		}
		lines = append(lines, line)
	}
	return subject, lines
}

// awayNote is a line for each host that was shut down with a goodbye and is
// not back: said in a digest that goes anyway, and no reason for one.
func (m *Mailer) awayNote(now time.Time) string {
	if m.beats == nil {
		return ""
	}
	var b strings.Builder
	for _, v := range m.beats.views(now) {
		if v.State == beatAway {
			fmt.Fprintf(&b, "%s was shut down at %s; its warden said so, and nothing is known of it since.\n\n", v.Host, v.LastSeen.In(m.cfg.Loc).Format("Jan 2 15:04 MST"))
		}
	}
	return b.String()
}

// standbyNote is the first lines of a digest the standby sends: why it is
// the one that writes today.
func (m *Mailer) standbyNote(now time.Time) string {
	peer := m.peerView(now)
	var why string
	switch {
	case peer.Path == expectations.PathNoAnswer:
		why = fmt.Sprintf("%s's mailer does not answer its own warden", m.role.peer)
	case peer.DigestDay == "":
		why = fmt.Sprintf("%s's mailer has dealt with no day's digest that its warden knows of", m.role.peer)
	default:
		why = fmt.Sprintf("the last day %s's mailer dealt with is %s", m.role.peer, peer.DigestDay)
	}
	open := fmt.Sprintf("What %s's mailer holds open is not in here; it leads its next digest.", m.role.peer)
	if peer.Open > 0 {
		open = fmt.Sprintf("%s's mailer holds %d alerts open; they are not in here and lead its next digest.", m.role.peer, peer.Open)
	}
	return fmt.Sprintf("This digest comes from the standby mailer on %s: %s has not sent today's, by the beat of its warden at %s (%s).\n%s\n\n",
		m.role.host, m.role.peer, peer.LastSeen.In(m.cfg.Loc).Format("15:04 MST"), why, open)
}

// beatAnswer is what this mailer tells its own host's warden: its role, its
// road to a mail, the last day it dealt with. It reads the gauges' copy and
// never waits for a mail in flight.
func (m *Mailer) beatAnswer() expectations.BeatAnswer {
	g := m.Gauges()
	now := m.now()
	a := expectations.BeatAnswer{Path: expectations.AlertPath{State: expectations.PathUnknown, Role: m.role.role, Open: g.OpenTickets + g.OwedPages}, DigestDay: g.LastDigest}
	if !g.PipelineLast.IsZero() {
		a.Path.LastReceipt = g.PipelineLast.Unix()
	}
	// "ok" is about mail that went out, not about a mailer that runs: a
	// relay that refuses is said as what it is, at once, with since when and
	// how many mails that go at once wait for it. Either role can say it.
	if !g.RefusedSince.IsZero() {
		a.Path.State, a.Path.Since, a.Path.Owed = expectations.PathNoRelay, g.RefusedSince.Unix(), g.OwedAtOnce
		if g.Unanswered >= unansweredMax {
			a.Path.State = expectations.PathRelaySilent
		}
		return a
	}
	// A standby takes no alert and has no pipeline to speak of; neither has
	// a mailer whose policy turns the receipt off.
	if m.role.role == expectations.RoleStandby || m.cfg.PipelineSilentAfter <= 0 {
		return a
	}
	since := g.PipelineLast
	if m.started.After(since) {
		since = m.started
	}
	switch {
	case now.Sub(since) > m.cfg.PipelineSilentAfter:
		a.Path.State = expectations.PathNoReceipt
	case !g.PipelineLast.IsZero():
		a.Path.State = expectations.PathOK
	}
	return a
}

// roleGauges is 1 on the role this mailer acts in, and whether both mailers
// are set to the same one.
func (m *Mailer) roleGauges() (acting string, conflict bool) {
	return m.actingRole(m.peerView(m.now()))
}

// unpairedNote is the first line of a digest of a mailer that names no other
// mailer while another host's beats say its mailer is a standby: the
// standby sends when this one has not by its own time, and this one, which
// does not know of it, keeps trying all day. Said, not acted on: the
// setting is the host's.
func (m *Mailer) unpairedNote(now time.Time) string {
	if m.beats == nil || m.role.peer != "" {
		return ""
	}
	for _, v := range m.beats.views(now) {
		if v.Host != m.role.host && v.Role == expectations.RoleStandby {
			return fmt.Sprintf("%s's mailer says it is a standby and this mailer names no other (ALERT_MAILER_PEER is not set on %s): on a day this one sends late, both send. Set ALERT_MAILER_PEER=%s here.\n\n",
				v.Host, m.role.host, v.Host)
		}
	}
	return ""
}

// refusesAlerts is the answer a standby gives a webhook: it is not the
// mailer Alertmanager hands alerts to, and taking one would make a second
// list of open tickets and a second digest.
func (m *Mailer) refusesAlerts() bool { return m.role.role == expectations.RoleStandby }

// joinLines is the lines as a list.
func joinLines(lines []string) string {
	var b strings.Builder
	for _, l := range lines {
		b.WriteString("- " + l + "\n")
	}
	return b.String()
}
