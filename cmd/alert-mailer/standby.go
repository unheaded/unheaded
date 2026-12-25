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
//     next digest, or with beat.immediate one mail at once per outage.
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
	Kind   string    `json:"kind"`   // beatSilent or beatPathDown, as it is now
	Since  time.Time `json:"since"`  // when the outage began, this mailer's clock
	Mailed bool      `json:"mailed"` // the mail at once for this outage is done with: sent, or not owed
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
			// One mail at once per outage, when the host is the one whose
			// alert path this is: the primary's, as its standby sees it.
			// Under delivery: immediate every such finding is a page.
			if !open.Mailed {
				switch {
				case !m.cfg.digestOnly(), m.cfg.BeatImmediate && role == expectations.RoleStandby && v.Host == m.role.peer:
					done, err := m.mailBeat(v, now)
					if err != nil && firstErr == nil {
						firstErr = err
					}
					open.Mailed = done
				default:
					open.Mailed = true // not owed: the digest says it
				}
			}
			if cur, ok := m.st.BeatOpen[v.Host]; !ok || cur != open {
				if m.st.BeatOpen == nil {
					m.st.BeatOpen = map[string]beatFinding{}
				}
				m.st.BeatOpen[v.Host] = open
				changed = true
			}
		case beatOK:
			if was {
				delete(m.st.BeatOpen, v.Host)
				m.st.Resolved = append(m.st.Resolved, fmt.Sprintf("%s: %s since %s, in order again at %s", v.Host, beatWords(open.Kind),
					open.Since.In(m.cfg.Loc).Format("Jan 2 15:04"), v.LastSeen.In(m.cfg.Loc).Format("Jan 2 15:04")))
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
// the host from its settings, the times from its clock but the receipt time,
// which is a bounded number printed as a time.
func (m *Mailer) beatLine(v beatView) string {
	at := func(t time.Time) string { return t.In(m.cfg.Loc).Format("Jan 2 15:04 MST") }
	switch {
	case v.State == beatSilent && v.LastSeen.IsZero():
		return fmt.Sprintf("%s silent: no beat from its warden since this mailer started at %s. Nothing is known about %s's signals.", v.Host, at(v.SilentSince), v.Host)
	case v.State == beatSilent:
		return fmt.Sprintf("%s silent since %s: no beat from its warden for over %s. Nothing is known about %s's signals.", v.Host, at(v.SilentSince), m.cfg.BeatSilentAfter, v.Host)
	case v.Path == expectations.PathNoAnswer:
		return fmt.Sprintf("%s up, alert path down since %s: its mailer does not answer its own warden.", v.Host, at(beatSince(v)))
	case v.LastReceipt > 0:
		return fmt.Sprintf("%s up, alert path down since %s: its mailer has had no receipt from Alertmanager since %s.", v.Host, at(beatSince(v)), at(time.Unix(v.LastReceipt, 0)))
	}
	return fmt.Sprintf("%s up, alert path down since %s: its mailer has had no receipt from Alertmanager.", v.Host, at(beatSince(v)))
}

// mailBeat sends the one mail at once of an outage, under the caps and at
// most once per immediate_key_window for a host. done is false only when the
// relay refused, so that the next tick tries again.
func (m *Mailer) mailBeat(v beatView, now time.Time) (done bool, err error) {
	key := "beat/" + v.Host
	subject := "[page] " + beatSubject(v.Host, v.State)
	if t, ok := m.st.BeatMailed[key]; ok && m.cfg.ImmediateKeyWindow > 0 && now.Sub(t) < m.cfg.ImmediateKeyWindow {
		m.record(Message{Urgency: "page", Subject: subject}, "unchanged")
		return true, nil
	}
	body := m.beatLine(v) + "\n"
	if v.Host == m.role.peer {
		body += fmt.Sprintf("Until it is in order again no alert of %s's can reach you by its own mailer, an intrusion alert included.\n", v.Host)
	}
	body += fmt.Sprintf("This mail comes from the mailer on %s, once for this outage.\n  Runbook: wiki/Alerting.md#beats\n\n%s", m.role.host, footer)
	outcome, err := m.deliver(Message{Urgency: "page", Subject: subject, Body: body})
	if err != nil {
		return false, err
	}
	if !held(outcome) {
		if m.st.BeatMailed == nil {
			m.st.BeatMailed = map[string]time.Time{}
		}
		m.st.BeatMailed[key] = now
	}
	return true, nil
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
		lines = append(lines, m.beatLine(v))
	}
	return subject, lines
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
	return fmt.Sprintf("This digest comes from the standby mailer on %s: %s has not sent today's, by the beat of its warden at %s (%s).\n"+
		"What %s's mailer holds open is not in here; it leads its next digest.\n\n",
		m.role.host, m.role.peer, peer.LastSeen.In(m.cfg.Loc).Format("15:04 MST"), why, m.role.peer)
}

// beatAnswer is what this mailer tells its own host's warden: its role, its
// road to a mail, the last day it dealt with. It reads the gauges' copy and
// never waits for a mail in flight.
func (m *Mailer) beatAnswer() expectations.BeatAnswer {
	g := m.Gauges()
	now := m.now()
	a := expectations.BeatAnswer{Path: expectations.AlertPath{State: expectations.PathUnknown, Role: m.role.role}, DigestDay: g.LastDigest}
	if !g.PipelineLast.IsZero() {
		a.Path.LastReceipt = g.PipelineLast.Unix()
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
