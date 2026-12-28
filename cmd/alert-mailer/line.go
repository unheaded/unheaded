// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

// The daily line (ADR-116 R8, S-MONITOR-MONITORS Step 135; wiki/Alerting.md
// "The daily line"): what was expected and what is missing, in the day's one
// digest, from the newest beat of each host's warden (beat.go) and this
// mailer's own copy of the registry (pkg/expectations).
//
// "All present" is said only of what is known now. It is withheld while any
// host this mailer watches has not been heard for three beat intervals or was
// shut down, while a row could not be read or waits for a hand, and while a
// warden went through other rows than the registry here gives it. The rows
// nobody looked at are counted apart, with what is known of them.
//
// A beat is another process's word, so nothing of it is printed: a missing
// signal's id finds a row in the registry here, and that row's own id and
// sentence go into the mail. An id with no such row is counted.

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"unheaded/pkg/expectations"
)

// mailer.daily_line.
const (
	lineWhenOpen = "when-open" // the line goes into a digest that goes anyway
	lineAlways   = "always"    // the digest goes every day, with the line
)

// mailer.known_gaps_on: a weekday in lower case, or lineDaily.
const (
	lineDaily     = "daily"
	defaultGapsOn = "monday"
)

// validGapsOn reports whether v is one of them. The same rule is in
// cmd/alert-policy's validate.
func validGapsOn(v string) bool {
	_, ok := weekday(v)
	return ok || v == lineDaily
}

func weekday(v string) (time.Weekday, bool) {
	for d := time.Sunday; d <= time.Saturday; d++ {
		if strings.ToLower(d.String()) == v {
			return d, true
		}
	}
	return 0, false
}

// nameGaps reports whether today's digest names the known gaps in full: it is
// that weekday, or the last one passed with no digest that did (the host was
// off), or none ever has.
func (m *Mailer) nameGaps(now time.Time) bool {
	day, ok := weekday(cmp.Or(m.cfg.GapsOn, defaultGapsOn))
	if !ok || m.st.GapsNamed == "" {
		return true
	}
	local := now.In(m.cfg.Loc)
	last := local.AddDate(0, 0, -int((local.Weekday()-day+7)%7))
	return m.st.GapsNamed < last.Format(time.DateOnly) || m.st.GapsNamed == local.Format(time.DateOnly)
}

const (
	// lineFresh is how many beat intervals a host's newest beat may be old and
	// still say what is there now.
	lineFresh = 3
	// lineMissingMax is how many missing signals are named.
	lineMissingMax = 20
)

// registryFiles is where the installed copy of the registry lies; an empty
// path is none.
type registryFiles struct{ registry, logSources string }

// load reads the registry as it is on the disk now: the mailer outlives a
// change of it.
func (r registryFiles) load() (*expectations.File, error) {
	if r.registry == "" {
		return nil, errors.New("ALERT_MAILER_REGISTRY is not set")
	}
	return expectations.Load(r.registry, expectations.Options{LogSources: r.logSources})
}

// dailyLine is the line as it would be sent now.
type dailyLine struct {
	subject string // what the digest's subject gains, with its leading comma
	text    string
	// boots is, by host, the boot whose manual starts the text names: named
	// once a boot, so it is kept when the mail was accepted.
	boots map[string]string
	gaps  bool // the text names the known log gaps in full
}

// lineHost is one watched host as the line sees it.
type lineHost struct {
	name string
	own  bool // this mailer's own host
	view beatView
	beat expectations.Beat
	ok   bool                        // the beat may be told as what is there now
	rows map[string]expectations.Row // the rows its warden looks at, by signal; nil without a registry
	hash string                      // their name here (File.WardenHash)
	mods int                         // how many of them belong to a module
}

// lineHosts is every watched host, this mailer's own first. Called with m.mu held.
func (m *Mailer) lineHosts(now time.Time, reg *expectations.File) []lineHost {
	var out []lineHost
	for _, v := range m.beats.views(now) {
		h := lineHost{name: v.Host, own: v.Host == m.role.host, view: v}
		var seen time.Time
		h.beat, seen, h.ok = m.beats.newest(v.Host)
		h.ok = h.ok && !v.Leaving && v.State != beatSilent && now.Sub(seen) <= lineFresh*m.beats.cfg.interval
		if reg != nil {
			h.rows = map[string]expectations.Row{}
			h.hash = reg.WardenHash(v.Host)
			for _, r := range reg.WardenRows(v.Host) {
				h.rows[r.Signal] = r
				h.mods += b2i(r.Module != "")
			}
		}
		out = append(out, h)
	}
	slices.SortStableFunc(out, func(a, b lineHost) int {
		return cmp.Compare(b2i(!a.own), b2i(!b.own))
	})
	return out
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// missingRow is one missing signal for the mail.
type missingRow struct {
	row   expectations.Row
	since int64
}

// dailyLine builds the line. Called with m.mu held.
func (m *Mailer) dailyLine(now time.Time) dailyLine {
	if m.beats == nil {
		if m.cfg.DailyLine != lineAlways {
			return dailyLine{}
		}
		return dailyLine{subject: ", nothing checked", text: "No warden reports to this mailer (BEAT_HOSTS is not set): nothing is known about the expected signals.\n"}
	}
	reg, err := m.loadedRegistry()
	if err != nil {
		log.Error().Err(err).Msg("the registry of expected signals cannot be read: the daily line names nothing")
	}
	at := func(t time.Time) string { return t.In(m.cfg.Loc).Format("Jan 2 15:04 MST") }
	hosts := m.lineHosts(now, reg)

	var checked, notKnown, short []string // sentences and parts, by host
	var missing []missingRow
	var pages []string
	var total struct{ missing, unknown, waiting, unnamed, off int }
	out := dailyLine{boots: map[string]string{}}
	var hands []string
	for _, h := range hosts {
		if !h.ok {
			// A digest says above, and in its subject, that a host is silent.
			if f, said := m.st.BeatOpen[h.name]; said && f.Kind == beatSilent && h.view.State == beatSilent {
				notKnown = append(notKnown, h.name+" is silent and not in that count.")
				continue
			}
			notKnown = append(notKnown, notKnownText(h, at))
			if !h.view.Leaving || h.own {
				out.subject += ", " + h.name + " not known"
			}
			continue
		}
		b := h.beat
		checked = append(checked, fmt.Sprintf("%d%s on %s", b.Checked, map[bool]string{true: " expected signals"}[len(checked) == 0], h.name))
		total.missing += b.Missing
		total.unknown += b.Unknown
		total.waiting += b.Waiting
		total.off += b.Off
		if reg != nil {
			short = append(short, h.differs()...)
		}
		for _, f := range b.Findings {
			if r, ok := h.rows[f.Signal]; ok {
				missing = append(missing, missingRow{r, f.Since})
			} else {
				total.unnamed++
			}
		}
		var units []string
		hang := 0
		for _, s := range b.Manual {
			r, ok := h.rows[s]
			switch {
			case !ok:
			case r.Kind == expectations.KindPage:
				pages = append(pages, fmt.Sprintf("The page %s on %s cannot be opened until somebody starts %s.", signalName(s), h.name, signalName(r.Hand())))
			case r.Kind == expectations.KindUnit || r.Kind == expectations.KindContainer:
				units = append(units, signalName(s))
			default:
				hang++
			}
		}
		if len(units) > 0 && m.st.HandBoots[h.name] != b.BootID {
			out.boots[h.name] = b.BootID
			more := ""
			if hang > 0 {
				more = fmt.Sprintf(", and %d that %s on them", hang, map[bool]string{true: "hangs", false: "hang"}[hang == 1])
			}
			hands = append(hands, fmt.Sprintf("Waiting for a manual start since %s booted%s: %s%s.", h.name, m.bootedText(h.name, b.BootID), strings.Join(units, ", "), more))
		}
	}
	allKnown := len(checked) > 0 && len(notKnown)+len(short) == 0 && reg != nil && total.unknown+total.waiting == 0

	// The sentence.
	var b strings.Builder
	if len(checked) == 0 {
		b.WriteString("Nothing is known about the expected signals.\n")
		out.subject = ", nothing known" + out.subject
	} else {
		fmt.Fprintf(&b, "Checked %s.", joinAnd(checked))
		var rest []string
		if total.waiting > 0 {
			rest = append(rest, fmt.Sprintf("%d %s for a manual start", total.waiting, map[bool]string{true: "waits", false: "wait"}[total.waiting == 1]))
		}
		if total.unknown > 0 {
			rest = append(rest, fmt.Sprintf("%d could not be read", total.unknown))
		}
		switch {
		case total.missing > 0:
			fmt.Fprintf(&b, " %d missing", total.missing)
			out.subject = fmt.Sprintf(", %d missing", total.missing) + out.subject
		case allKnown:
			b.WriteString(" All present")
			out.subject = ", all present" + out.subject
		default:
			b.WriteString(" None of them is missing")
			out.subject = ", none missing" + out.subject
		}
		if len(rest) > 0 {
			b.WriteString("; " + strings.Join(rest, ", "))
		}
		b.WriteString(".\n")
		if total.unknown > 0 {
			out.subject += fmt.Sprintf(", %d not read", total.unknown)
		}
		if len(short) > 0 {
			out.subject += ", not all checked"
		}
	}
	for _, s := range slices.Concat(notKnown, short) {
		b.WriteString(s + "\n")
	}
	m.writeMissing(&b, missing, total.missing, total.unnamed, reg != nil, at)
	for _, s := range slices.Concat(pages, hands) {
		b.WriteString(s + "\n")
	}
	if reg != nil {
		out.gaps = m.nameGaps(now)
		m.writeApart(&b, reg, hosts, total.off, out.gaps, now)
	} else {
		b.WriteString("This mailer cannot read its copy of the registry (ALERT_MAILER_REGISTRY): what is missing is counted and not named.\n")
	}
	out.text = b.String()
	return out
}

// differs is what does not fit between a host's beat and the registry here:
// another number of rows, more left out for a module than have one, or other
// rows. Any of them, and it is not known that all is there.
func (h lineHost) differs() []string {
	switch b := h.beat; {
	case b.Checked+b.Off != len(h.rows):
		return []string{fmt.Sprintf("%s's warden looked at %d signals, and the registry here gives it %d: the difference is not known.", h.name, b.Checked+b.Off, len(h.rows))}
	case b.Off > h.mods:
		return []string{fmt.Sprintf("%s's warden left out %d signals because their module is switched off, and the registry here has %d with one: the difference is not known.", h.name, b.Off, h.mods)}
	case b.Rows != h.hash:
		return []string{fmt.Sprintf("%s's warden works from another copy of the registry than this mailer: some of its signals are not known. Restart it, or install the registry there.", h.name)}
	}
	return nil
}

// notKnownText is why nothing is said of a host.
func notKnownText(h lineHost, at func(time.Time) string) string {
	switch {
	case h.view.LastSeen.IsZero():
		return fmt.Sprintf("%s's warden has not reported yet: nothing is known about %s's signals.", h.name, h.name)
	case h.view.Leaving && !h.own:
		return fmt.Sprintf("%s was shut down at %s; its warden said so, and nothing is known about its signals since.", h.name, at(h.view.LastSeen))
	}
	return fmt.Sprintf("%s's warden has not reported since %s: nothing is known about %s's signals.", h.name, at(h.view.LastSeen), h.name)
}

// writeMissing names the missing signals, the newest first: what broke since
// yesterday is not to stand behind what has been missing for a month.
func (m *Mailer) writeMissing(b *strings.Builder, rows []missingRow, total, unnamed int, named bool, at func(time.Time) string) {
	if total == 0 {
		return
	}
	slices.SortStableFunc(rows, func(x, y missingRow) int {
		return cmp.Or(cmp.Compare(y.since, x.since), cmp.Compare(x.row.Signal, y.row.Signal))
	})
	b.WriteString("\n")
	shown := rows[:min(len(rows), lineMissingMax)]
	for _, r := range shown {
		fmt.Fprintf(b, "- %s, since %s\n  %s\n", r.row.Signal, at(time.Unix(r.since, 0)), strings.TrimSuffix(strings.TrimSpace(r.row.Absence), "."))
	}
	if n := total - len(shown) - unnamed; n > 0 && named {
		fmt.Fprintf(b, "- and %d more: status.json of the warden there names them\n", n)
	}
	if unnamed > 0 && named {
		fmt.Fprintf(b, "- and %d that the registry here does not know: its copy and the warden's differ\n", unnamed)
	}
	b.WriteString("\n")
}

// rulesSay is what the alert rules' judgement of n rows is worth in this mail.
// A rule whose alert is promoted is in the digest when it fires; any other
// one mails nobody; and while no heartbeat of the alert stack comes, or on a
// mailer that takes no alert, nothing is known of either.
func (m *Mailer) rulesSay(noted, mailed int, now time.Time) []string {
	all := noted + mailed
	switch {
	case all == 0:
		return nil
	case m.refusesAlerts():
		return []string{fmt.Sprintf("%d that only an alert rule judges, and this mailer takes no alert: nothing is known of them here", all)}
	case m.cfg.PipelineSilentAfter > 0 && now.Sub(m.st.PipelineLast.Round(0)) > m.cfg.PipelineSilentAfter:
		return []string{fmt.Sprintf("%d that only an alert rule judges: the alert stack is silent, so nothing is known of them", all)}
	}
	var out []string
	if noted > 0 {
		out = append(out, fmt.Sprintf("%d whose alert rule notes them and mails nobody yet", noted))
	}
	if mailed > 0 {
		out = append(out, fmt.Sprintf("%d whose alert is in this mail when it fires", mailed))
	}
	return out
}

// writeApart is what "checked" does not hold: the rows left out because their
// module is off, the rows no warden looks at and what is known of them, what
// is planned or waived, and the logs that are known not to arrive: in full,
// one sentence for each cause, or in one line.
func (m *Mailer) writeApart(b *strings.Builder, reg *expectations.File, hosts []lineHost, off int, full bool, now time.Time) {
	looked := map[string]bool{}
	for _, h := range hosts {
		for s := range h.rows {
			looked[s] = true
		}
	}
	var noted, mailed, inCI, nobody, planned, waived, gaps int
	type cause struct {
		words string
		n     int
		since expectations.Day
	}
	var causes []*cause
	for _, r := range reg.Rows {
		switch r.State() {
		case expectations.StatePlanned:
			planned++
		case expectations.StateWaived:
			waived++
		case expectations.StateGap:
			words := cmp.Or(r.Cause, "no cause is written down")
			i := slices.IndexFunc(causes, func(c *cause) bool { return c.words == words })
			if i < 0 {
				i = len(causes)
				causes = append(causes, &cause{words: words, since: r.Since})
			}
			gaps++
			causes[i].n++
			causes[i].since = min(causes[i].since, r.Since)
		default:
			switch {
			case looked[r.Signal]:
			default:
				var names []string
				ci := false
				for _, e := range reg.Evaluators(r) {
					switch e.Where {
					case expectations.InStack:
						names = append(names, e.Name)
					case expectations.InWarden: // a live one this mailer does not hear speaks by this rule
						names = append(names, "ExpectationMissing")
					case expectations.InCI:
						ci = true
					}
				}
				switch {
				case slices.ContainsFunc(names, func(n string) bool { return m.cfg.Promoted[n] }):
					mailed++
				case len(names) > 0:
					noted++
				case ci:
					inCI++
				default:
					nobody++
				}
			}
		}
	}
	var parts []string
	if off > 0 {
		parts = append(parts, fmt.Sprintf("%d not looked at because their module is switched off", off))
	}
	parts = append(parts, m.rulesSay(noted, mailed, now)...)
	for _, p := range []struct {
		n    int
		text string
	}{{inCI, "judged in CI"}, {nobody, "judged by nothing yet"}, {planned, "planned"}, {waived, "waived"}} {
		if p.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", p.n, p.text))
		}
	}
	if len(parts) > 0 {
		fmt.Fprintf(b, "Not in that count: %s.\n", strings.Join(parts, "; "))
	}
	if n := len(reg.ToReview(now)); n > 0 {
		fmt.Fprintf(b, "%d of those were last decided over %s ago; `warden check` names them.\n", n, reg.Defaults.ReviewAfter)
	}
	if gaps > 0 && !full {
		day, _ := weekday(cmp.Or(m.cfg.GapsOn, defaultGapsOn))
		fmt.Fprintf(b, "Logs known not to arrive: %d, for %d causes (named on %ss).\n", gaps, len(causes), day)
	}
	if gaps > 0 && full {
		slices.SortStableFunc(causes, func(x, y *cause) int { return cmp.Or(cmp.Compare(y.n, x.n), cmp.Compare(x.words, y.words)) })
		b.WriteString("Logs known not to arrive:\n")
		for _, c := range causes {
			fmt.Fprintf(b, "- %d since %s: %s\n", c.n, c.since.Time().Format("Jan 2"), c.words)
		}
	}
}

// signalName is the last part of a signal's id.
func signalName(s string) string { return s[strings.LastIndex(s, "/")+1:] }

// joinAnd is "a", "a and b", "a, b and c".
func joinAnd(l []string) string {
	if len(l) < 2 {
		return strings.Join(l, "")
	}
	return strings.Join(l[:len(l)-1], ", ") + " and " + l[len(l)-1]
}

// bootedText is when a boot began, with its leading space, as this host's own
// record of its boots has it; empty for another host's, or a boot that is not
// in it.
func (m *Mailer) bootedText(host, id string) string {
	if host != m.role.host || m.cfg.BootEventsFile == "" {
		return ""
	}
	for _, e := range m.hostFiles().events {
		if e.BootID == id {
			return " " + time.Unix(e.BootedAt, 0).In(m.cfg.Loc).Format(bootTimeLayout)
		}
	}
	return ""
}

// lineDelivered keeps which boots' manual starts a delivered digest named.
// Called with m.mu held; the caller saves.
func (m *Mailer) lineDelivered(l dailyLine) {
	for host, id := range l.boots {
		if m.st.HandBoots == nil {
			m.st.HandBoots = map[string]string{}
		}
		m.st.HandBoots[host] = id
	}
	if l.gaps {
		m.st.GapsNamed = m.today()
	}
}

// awaitBeats reports whether a digest that is due waits a little for the
// wardens: this mailer started a moment ago (the host was switched on after
// digest_at) and has not heard a host yet, so the line would say that nothing
// is known. It waits for as long as a beat stays fresh, and with another
// mailer named never past this one's own time.
func (m *Mailer) awaitBeats(now, due time.Time) bool {
	if m.beats == nil || now.Before(m.started) || now.Sub(m.started) >= lineFresh*m.beats.cfg.interval {
		return false
	}
	if m.role.peer != "" && !now.Add(2*tickInterval).Before(due.Add(m.cfg.StandbyDelay/2)) {
		return false
	}
	for _, v := range m.beats.views(now) {
		// Another host that said goodbye is off. This one said it last night,
		// and is up: this mailer runs on it.
		if (!v.Leaving || v.Host == m.role.host) && v.LastSeen.Before(m.started) {
			return true
		}
	}
	return false
}

// LineView is GET /v1/line.
type LineView struct {
	Setting string `json:"daily_line"` // always or when-open
	Subject string `json:"subject"`    // what the digest's subject gains
	Text    string `json:"text"`       // empty: a digest that went now would have no line
}

// Line is the daily line as it would be sent now. It changes nothing.
func (m *Mailer) Line() LineView {
	look := m.lookAtHost(m.beats != nil)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.look = look
	defer func() { m.look = nil }()
	l := m.dailyLine(m.now())
	return LineView{m.cfg.DailyLine, strings.TrimPrefix(l.subject, ", "), l.text}
}

// registryFromEnv is where this host's copy of the registry lies.
func registryFromEnv(getenv func(string) string) (registryFiles, error) {
	r := registryFiles{strings.TrimSpace(getenv("ALERT_MAILER_REGISTRY")), strings.TrimSpace(getenv("ALERT_MAILER_LOG_SOURCES"))}
	if (r.registry == "") != (r.logSources == "") {
		return r, errors.New("ALERT_MAILER_REGISTRY and ALERT_MAILER_LOG_SOURCES go together: the registry includes the log sources")
	}
	for _, f := range []string{r.registry, r.logSources} {
		if f != "" && !strings.HasPrefix(f, string(os.PathSeparator)) {
			return r, fmt.Errorf("%q is not an absolute path", f)
		}
	}
	return r, nil
}
