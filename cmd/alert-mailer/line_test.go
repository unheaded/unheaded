// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/expectations"
	"unheaded/pkg/metrics"
)

// The daily line (S-MONITOR-MONITORS Steps 135 and 136).

const lineHead = `schema: unheaded.monitoring.expectations/v1
defaults:
  heartbeat_max_silence: 10m
  timer_factor: 2
  daily_max_silence: 26h
  ready_max_silence: 5m
  gap_max_age: 30d
  review_after: 90d
  host_up_limit: 14d
  ceilings: {scrape: 1d, series: 1d, unit: 1d, container: 1d, artifact: 30d, ready: 1d, page: 1d, log-source: 14d, volume: 1d, job: 14d, heartbeat: 1d, delivery: 3d, stated: 7d}
  volume: {below: 0.10, of: median, over: 7d, min_days: 4}
hosts:
  west: {warden: planned}
  east: {warden: planned}
  pihole: {warden: none, watched_by: west}
include:
  log_sources: sources.yaml
expectations:
`

const lineSources = `schema: unheaded.logging.sources/v1
sources:
  - {id: pihole/dns, host: pihole, kind: syslog-device, match: 192.0.2.9 dns, retention: operational, max_silence: 1h, canary: logger, owner: architect, status: shipped}
  - {id: west/one, host: west, kind: file, match: /var/log/one, retention: operational, max_silence: 1h, canary: logger, owner: architect, status: gap, since: "2026-11-20", cause: files that nothing reads yet}
  - {id: west/two, host: west, kind: file, match: /var/log/two, retention: operational, max_silence: 1h, canary: logger, owner: architect, status: gap, since: "2026-11-03", cause: files that nothing reads yet}
  - {id: east/ssh, host: east, kind: journal-unit, match: ssh.service, retention: operational, max_silence: 1h, canary: logger, owner: architect, status: gap, since: "2026-11-04", cause: east has no log shipper yet}
  - {id: east/old, host: east, kind: journal-unit, match: old.service, retention: operational, max_silence: 1h, canary: logger, owner: architect, status: "blocked:D7", since: "2026-11-05"}
`

func lineRow(host, kind, name, absence, rest string) string {
	return fmt.Sprintf("  - {signal: %s/%s/%s, host: %s, kind: %s, absence: %q, owner: stevie, runbook: wiki/Page.md#x, %s}\n", host, kind, name, host, kind, absence, rest)
}

func lineUnit(host, name, boot string) string {
	return lineRow(host, "unit", name, name+" does not run and its work is not done", "match: "+name+".service, boot: "+boot)
}

// lineRows is a registry of west's five rows a warden looks at (two units, one
// started by hand, the page behind it, a source of the Pi-hole's), one of
// east's, and rows of every other fate.
func lineRows() string {
	return lineUnit("west", "app", "enabled") + lineUnit("west", "db", "enabled") + lineUnit("west", "chat", "manual") + lineUnit("east", "app", "enabled") +
		lineRow("west", "page", "chat-ui", "nobody can open the chat in a browser", `match: cmd/chat, url: "http://127.0.0.1:1/", behind: west/unit/chat`) +
		lineRow("west", "series", "judged", "a counter that is read by a rule is gone", "match: app_total, form: present, max_silence: 5m, produced_by: app") +
		lineRow("west", "unit", "later", "this one is not built at this time", `match: later.service, boot: enabled, status: "planned: built next month", since: "2026-12-01"`) +
		lineRow("west", "unit", "never", "this one was given up for a reason", `match: never.service, boot: enabled, status: "waived: nobody needs it here", since: "2026-12-01"`)
}

// lineRig is a mailer on west that hears wardens, with a registry of its own.
type lineRig struct {
	t    *testing.T
	m    *Mailer
	mail *fakeSender
	c    *clock
	dir  string
	seq  uint64
	// hashes is what the wardens say of their copy of the registry, by host.
	hashes map[string]string
}

func newLineRig(t *testing.T, daily string, hosts ...string) *lineRig {
	t.Helper()
	r := &lineRig{t: t, mail: &fakeSender{}, c: &clock{time.Date(2026, 12, 26, 9, 0, 0, 0, chicago)}, dir: t.TempDir()}
	r.registry(lineRows())
	r.boot(daily, hosts...)
	return r
}

func (r *lineRig) registry(rows string) {
	r.t.Helper()
	r.hashes = nil
	for name, text := range map[string]string{"expectations.yaml": lineHead + rows, "sources.yaml": lineSources} {
		if err := os.WriteFile(filepath.Join(r.dir, name), []byte(text), 0o600); err != nil {
			r.t.Fatal(err)
		}
	}
}

// boot starts the mailer, with the state an earlier one left.
func (r *lineRig) boot(daily string, hosts ...string) {
	r.t.Helper()
	cfg := Settings{Mode: "send", Delivery: "digest", MaxPerDay: 6, MaxPerHour: 3, Reminder: 12 * time.Hour, DigestH: 12, Loc: chicago, DailyLine: daily,
		BeatSilentAfter: 10 * time.Minute, BeatPlannedMax: 24 * time.Hour, StandbyDelay: 30 * time.Minute, BootEventsFile: filepath.Join(r.dir, "boots.jsonl")}
	m, err := NewMailer(cfg, r.mail, r.dir, r.c.now)
	if err != nil {
		r.t.Fatal(err)
	}
	m.role = roleConfig{role: expectations.RolePrimary, host: "west"}
	m.registry = registryFiles{filepath.Join(r.dir, "expectations.yaml"), filepath.Join(r.dir, "sources.yaml")}
	if len(hosts) > 0 {
		by := map[string]string{}
		for _, h := range hosts {
			by[h] = "warden-" + h
		}
		m.beats = newBeats(&beatConfig{hosts: by, order: hosts, self: "west", skew: 5 * time.Minute, minInterval: 10 * time.Second, interval: 2 * time.Minute}, cfg.beatWindows(), r.dir, r.c.now)
	}
	r.m = m
}

// beat is one of host's, with edit's findings in it. West has five rows and
// east one.
func (r *lineRig) beat(host string, edit func(*expectations.Beat)) {
	r.t.Helper()
	r.seq++
	b := beatOf(host, beatBootA, r.seq)
	b.Checked = map[string]int{"west": 5, "east": 1}[host]
	if r.hashes[host] == "" {
		if reg, err := r.m.registry.load(); err == nil {
			r.hashes = map[string]string{"west": reg.WardenHash("west"), "east": reg.WardenHash("east")}
		}
	}
	b.Rows = r.hashes[host]
	if edit != nil {
		edit(&b)
	}
	if status, reason := r.m.beats.take(host, strings.NewReader(string(encode(r.t, b)))); reason != "" {
		r.t.Fatalf("%s's beat refused: %d %s", host, status, reason)
	}
}

func (r *lineRig) line() dailyLine { return r.m.dailyLine(r.c.now()) }

// want holds a line to words it says and words it does not.
func (r *lineRig) want(name string, l dailyLine, subject string, says, not []string) {
	r.t.Helper()
	if l.subject != subject {
		r.t.Errorf("%s: the subject gains %q, want %q", name, l.subject, subject)
	}
	for _, w := range says {
		if !strings.Contains(l.text, w) {
			r.t.Errorf("%s: no %q in:\n%s", name, w, l.text)
		}
	}
	for _, w := range append(not, "%!", "\r") {
		if strings.Contains(l.text+l.subject, w) {
			r.t.Errorf("%s: %q in:\n%s%s", name, w, l.subject, l.text)
		}
	}
}

func missing(since time.Time, ids ...string) func(*expectations.Beat) {
	return func(b *expectations.Beat) {
		b.Missing = len(ids)
		for _, id := range ids {
			b.Findings = append(b.Findings, expectations.BeatFinding{Signal: id, Since: since.Unix()})
		}
	}
}

// 1 and 3: nothing missing, and what is counted apart, a cause a sentence.
func TestAllPresent(t *testing.T) {
	r := newLineRig(t, lineAlways, "east", "west")
	r.beat("west", nil)
	r.beat("east", nil)
	r.want("all well", r.line(), ", all present", []string{
		"Checked 5 expected signals on west and 1 on east. All present.\n",
		"Not in that count: 1 whose alert rule notes them and mails nobody yet; 1 planned; 1 waived.\n",
		"Logs known not to arrive:\n- 2 since Nov 3: files that nothing reads yet\n- 1 since Nov 4: east has no log shipper yet\n- 1 since Nov 5: no cause is written down\n",
	}, []string{"missing", "manual"})
}

// Every way in which it is not known that all is present: the words do not
// appear, in the text or in the subject.
func TestAllPresentIsNeverSaidOfWhatIsNotKnown(t *testing.T) {
	never := []string{"All present", "all present"}
	for name, tc := range map[string]struct {
		do      func(*lineRig)
		subject string
		says    string
	}{
		"a host never heard": {func(r *lineRig) { r.beat("west", nil) }, ", none missing, east not known", "east's warden has not reported yet: nothing is known about east's signals."},
		"a beat over three intervals old": {func(r *lineRig) {
			r.beat("east", nil)
			r.c.t = r.c.t.Add(6*time.Minute + time.Second)
			r.beat("west", nil)
		}, ", none missing, east not known", "east's warden has not reported since Dec 26 09:00 CST: nothing is known about east's signals."},
		"every beat old": {func(r *lineRig) {
			r.beat("east", nil)
			r.beat("west", nil)
			r.c.t = r.c.t.Add(3 * time.Hour)
		}, ", nothing known, west not known, east not known", "Nothing is known about the expected signals.\n"},
		"a host that was shut down": {func(r *lineRig) {
			r.beat("west", nil)
			r.beat("east", func(b *expectations.Beat) { b.Leaving = true })
		}, ", none missing", "east was shut down at Dec 26 09:00 CST"},
		"a warden that looked at too little": {func(r *lineRig) {
			r.beat("west", func(b *expectations.Beat) { b.Checked = 4 })
			r.beat("east", nil)
		}, ", none missing, not all checked", "west's warden looked at 4 signals, and the registry here gives it 5"},
		"a warden with another registry": {func(r *lineRig) {
			r.beat("west", func(b *expectations.Beat) { b.Checked = 6 })
			r.beat("east", nil)
		}, ", none missing, not all checked", "looked at 6 signals"},
		"a row that could not be read": {func(r *lineRig) {
			r.beat("west", func(b *expectations.Beat) { b.Unknown = 1 })
			r.beat("east", nil)
		}, ", none missing, 1 not read", "None of them is missing; 1 could not be read."},
		"a row that waits for a hand": {func(r *lineRig) {
			r.beat("west", func(b *expectations.Beat) { b.Waiting, b.Manual = 1, []string{"west/unit/chat"} })
			r.beat("east", nil)
		}, ", none missing", "None of them is missing; 1 waits for a manual start."},
		"no registry here": {func(r *lineRig) {
			r.beat("west", nil)
			r.beat("east", nil)
			r.m.registry = registryFiles{}
		}, ", none missing", "cannot read its copy of the registry"},
		"a clock that was set back": {func(r *lineRig) {
			r.beat("west", nil)
			r.beat("east", nil)
			r.c.t = r.c.t.Add(-3 * time.Hour)
		}, ", nothing known, west not known, east not known", "Nothing is known about the expected signals.\n"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newLineRig(t, lineAlways, "east", "west")
			tc.do(r)
			r.want(name, r.line(), tc.subject, []string{tc.says}, never)
		})
	}
	// No warden at all: said on a day the digest goes for it, and nothing else.
	r := newLineRig(t, lineAlways)
	r.want("no beats", r.line(), ", nothing checked", []string{"No warden reports to this mailer"}, never)
	if l := newLineRig(t, lineWhenOpen).line(); l.text != "" || l.subject != "" {
		t.Errorf("a mailer that hears nobody and has nothing to say of it: %+v", l)
	}
	// A module that is off is no row that was forgotten.
	r = newLineRig(t, lineAlways, "west")
	r.registry(strings.ReplaceAll(lineRows(), "match: db.service,", "match: db.service, module: zhen,"))
	r.beat("west", func(b *expectations.Beat) { b.Checked, b.Off = 4, 1 })
	r.want("a module off", r.line(), ", all present", []string{"Checked 4 expected signals on west. All present."}, nil)
}

// 2: the missing ones, each with the row's own sentence and since when, the
// newest first; a row of the Pi-hole's is west's warden's to report.
func TestTheMissingAreNamed(t *testing.T) {
	r := newLineRig(t, lineAlways, "east", "west")
	r.beat("west", func(b *expectations.Beat) {
		missing(r.c.t.Add(-30*24*time.Hour), "west/unit/app", "pihole/log-source/dns")(b)
		b.Findings[1].Since = r.c.t.Add(-time.Hour).Unix()
	})
	r.beat("east", missing(r.c.t.Add(-2*time.Hour), "east/unit/app"))
	r.want("three missing", r.line(), ", 3 missing", []string{
		"Checked 5 expected signals on west and 1 on east. 3 missing.\n\n- pihole/log-source/dns, since Dec 26 08:00 CST\n  no line from dns on pihole reaches the log store",
		"- east/unit/app, since Dec 26 07:00 CST\n  app does not run and its work is not done\n- west/unit/app, since Nov 26 09:00 CST\n",
	}, []string{"more"})
}

// At most twenty by name, and the rest a true number, though a beat names
// fifty at most.
func TestTwentyAreNamed(t *testing.T) {
	r := newLineRig(t, lineAlways, "west")
	rows := lineRows()
	var ids []string
	for i := range 60 {
		rows += lineUnit("west", fmt.Sprintf("u%02d", i), "enabled")
		ids = append(ids, fmt.Sprintf("west/unit/u%02d", i))
	}
	r.registry(rows)
	r.beat("west", func(b *expectations.Beat) {
		missing(r.c.t.Add(-time.Hour), ids[:50]...)(b)
		b.Checked, b.Missing = 65, 60
	})
	l := r.line()
	if n := strings.Count(l.text, "- west/unit/"); n != 20 || !strings.Contains(l.text, "- and 40 more: status.json") || l.subject != ", 60 missing" {
		t.Errorf("%d named, subject %q:\n%s", n, l.subject, l.text)
	}
}

// Nothing a sender wrote is printed: an id the registry here does not hold, or
// that is not this sender's to report, is a number, however it is spelt.
func TestABeatInjectsNothing(t *testing.T) {
	r := newLineRig(t, lineAlways, "east", "west")
	r.beat("west", missing(r.c.t.Add(-time.Hour), "west/unit/www.evil.example", "west/unit/app", "west/unit/later"))
	// East's warden speaks of a row that is west's.
	r.beat("east", missing(r.c.t.Add(-time.Hour), "pihole/log-source/dns"))
	r.want("foreign ids", r.line(), ", 4 missing", []string{"- west/unit/app, since", "- and 3 that the registry here does not know"},
		[]string{"evil", "pihole", "unit/later"})
	r.beat2("west", func(b *expectations.Beat) {
		b.Waiting, b.Manual = 2, []string{"west/page/click.evil.example", "west/unit/evil.example"}
	})
	r.want("foreign hands", r.line(), ", 1 missing", []string{"2 wait for a manual start"}, []string{"evil"})
}

// beat2 is a beat a minute later.
func (r *lineRig) beat2(host string, edit func(*expectations.Beat)) {
	r.t.Helper()
	r.c.t = r.c.t.Add(time.Minute)
	r.beat(host, edit)
}

// 6 (Step 136): the units that wait for a hand once a boot, a page that waits
// every day it lasts; a digest that did not go has named nothing.
func TestWhatWaitsForAHand(t *testing.T) {
	r := newLineRig(t, lineAlways, "west")
	writeBootID(t, filepath.Join(r.dir, "boots.jsonl"), beatBootA, time.Date(2026, 12, 26, 7, 59, 0, 0, chicago))
	waits := func(b *expectations.Beat) {
		b.Waiting, b.Manual = 2, []string{"west/page/chat-ui", "west/unit/chat"}
	}
	const units = "Waiting for a manual start since west booted Dec 26 07:59 CST: chat.\n"
	const page = "The page chat-ui on west cannot be opened until somebody starts chat.\n"
	day := func(want ...string) {
		t.Helper()
		before := len(r.mail.sent)
		r.c.t = time.Date(r.c.t.Year(), r.c.t.Month(), r.c.t.Day(), 12, 0, 0, 0, chicago)
		r.beat("west", waits)
		if err := r.m.Tick(); err != nil {
			t.Logf("tick: %v", err)
		}
		if len(want) == 0 {
			if len(r.mail.sent) != before {
				t.Fatalf("a digest went: %+v", r.mail.sent)
			}
			return
		}
		if len(r.mail.sent) != before+1 {
			t.Fatalf("%d digests on %s", len(r.mail.sent)-before, r.c.t)
		}
		body := r.mail.sent[before].Body
		for _, w := range []string{units, page} {
			if strings.Contains(body, w) != contains(want, w) {
				t.Errorf("%s: %q said %t:\n%s", r.c.t.Format("Jan 2"), w, strings.Contains(body, w), body)
			}
		}
	}
	r.mail.err = errUnconfirmed // nobody knows whether this one arrived
	day()
	r.mail.err = nil
	r.c.t = r.c.t.Add(24 * time.Hour)
	day(units, page)
	r.c.t = r.c.t.Add(24 * time.Hour)
	day(page)
	r.boot(lineAlways, "west") // a restart of the mailer is no boot of the host
	r.c.t = r.c.t.Add(24 * time.Hour)
	day(page)
}

// 5: when-open adds the line to a digest that goes anyway and sends none for
// it; always sends one every day.
func TestDailyLineSetting(t *testing.T) {
	for _, tc := range []struct {
		daily   string
		open    bool
		digests int
	}{{lineWhenOpen, false, 0}, {lineWhenOpen, true, 1}, {"", false, 0}, {lineAlways, false, 1}} {
		r := newLineRig(t, tc.daily, "west")
		if tc.open {
			if err := r.m.Ticket(Webhook{Alerts: []Alert{alert("firing", "overlay", "slow")}}); err != nil {
				t.Fatal(err)
			}
		}
		r.c.t = r.c.t.Add(3 * time.Hour)
		r.beat("west", nil)
		for range 10 {
			if err := r.m.Tick(); err != nil {
				t.Fatal(err)
			}
			r.c.t = r.c.t.Add(time.Minute)
			r.beat("west", nil)
		}
		if len(r.mail.sent) != tc.digests {
			t.Errorf("daily_line %q, open %t: %d digests, want %d", tc.daily, tc.open, len(r.mail.sent), tc.digests)
			continue
		}
		if tc.digests == 1 {
			m := r.mail.sent[0]
			if !strings.HasSuffix(m.Subject, " open, all present") || !strings.Contains(m.Body, "Checked 5 expected signals on west. All present.") {
				t.Errorf("daily_line %q: %q\n%s", tc.daily, m.Subject, m.Body)
			}
		}
	}
}

// A mailer that starts after the digest is due waits for the wardens, not for
// ever, and with another mailer named not past its own time.
func TestTheDigestAfterAStartWaitsForTheWardens(t *testing.T) {
	r := newLineRig(t, lineAlways, "east", "west")
	r.c.t = time.Date(2026, 12, 26, 13, 0, 0, 0, chicago)
	r.boot(lineAlways, "east", "west")
	tick := func(want int) {
		t.Helper()
		if err := r.m.Tick(); err != nil {
			t.Fatal(err)
		}
		if len(r.mail.sent) != want {
			t.Fatalf("at %s: %d digests, want %d", r.c.t.Format("15:04"), len(r.mail.sent), want)
		}
	}
	tick(0)
	r.beat2("west", nil)
	tick(0)
	r.c.t = r.c.t.Add(4 * time.Minute)
	r.beat("west", nil)
	tick(0)
	r.c.t = r.c.t.Add(time.Minute)
	tick(1) // six minutes: east is not heard, and that is said
	if s := r.mail.sent[0].Subject; !strings.Contains(s, "east not known") {
		t.Errorf("subject %q", s)
	}

	r = newLineRig(t, lineAlways, "east", "west")
	r.c.t = time.Date(2026, 12, 26, 12, 12, 0, 0, chicago)
	r.boot(lineAlways, "east", "west")
	r.m.role.peer = "east"
	tick(0)
	r.c.t = r.c.t.Add(time.Minute)
	tick(1) // two minutes before the standby's time begins to count
	// Both heard: nothing is waited for.
	r = newLineRig(t, lineAlways, "east", "west")
	r.c.t = time.Date(2026, 12, 26, 13, 0, 0, 0, chicago)
	r.boot(lineAlways, "east", "west")
	r.beat("west", nil)
	r.beat("east", nil)
	tick(1)
}

// West was shut down in order last night and is switched on after noon: its own
// goodbye is no reason to take it for off. The digest waits for its warden; if
// that one does not come, it says so and not that west was shut down.
func TestTheOwnHostsGoodbyeOfLastNight(t *testing.T) {
	for _, comes := range []bool{true, false} {
		r := newLineRig(t, lineAlways, "west")
		r.c.t = time.Date(2026, 12, 25, 23, 10, 0, 0, chicago)
		r.m.st.LastDigest = "2026-12-25"
		r.beat("west", func(b *expectations.Beat) { b.Leaving = true })
		if err := r.m.save(); err != nil {
			t.Fatal(err)
		}
		r.c.t = time.Date(2026, 12, 26, 13, 0, 0, 0, chicago)
		r.boot(lineAlways, "west")
		if err := r.m.Tick(); err != nil || len(r.mail.sent) != 0 {
			t.Fatalf("a digest in the first minute after the boot: %v %q", err, subjects(r.mail))
		}
		r.c.t = r.c.t.Add(6 * time.Minute)
		want := "[digest] 0 open, nothing known, west not known"
		if comes {
			want = "[digest] 0 open, all present"
			r.beat("west", func(b *expectations.Beat) { b.BootID = beatBootB })
		}
		if err := r.m.Tick(); err != nil || len(r.mail.sent) != 1 || r.mail.sent[0].Subject != want || strings.Contains(r.mail.sent[0].Body, "shut down") {
			t.Errorf("its warden comes %t: %v %+v", comes, err, r.mail.sent)
		}
	}
}

// GET /v1/line shows it, behind the webhook token.
func TestLineRoute(t *testing.T) {
	r := newLineRig(t, lineAlways, "west")
	r.beat("west", missing(r.c.t.Add(-time.Hour), "west/unit/db"))
	sum := [32]byte{1}
	get := func(h http.Handler) (int, string) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/line", nil))
		return rec.Code, rec.Body.String()
	}
	if code, body := get(handler(r.m, metrics.NewRegistry(), nil, &sum, nil)); code != http.StatusUnauthorized || strings.Contains(body, "west") {
		t.Errorf("without the token: %d %s", code, body)
	}
	if code, body := get(handler(r.m, metrics.NewRegistry(), nil, nil, nil)); code != http.StatusOK || !strings.HasPrefix(body, `{"daily_line":"always","subject":"1 missing","text":"Checked 5 expected signals on west. 1 missing.\n`) {
		t.Errorf("%d %q", code, body)
	}
	if len(r.mail.sent) != 0 || r.m.st.HandBoots != nil {
		t.Error("a look at the line changed something")
	}
	if _, body := get(handler(newLineRig(t, lineWhenOpen).m, metrics.NewRegistry(), nil, nil, nil)); !strings.Contains(body, `"text":""`) {
		t.Errorf("%q", body)
	}
}

// The registry's settings: both or neither, absolute, and read by
// --check-config, which says what would be named.
func TestRegistrySettings(t *testing.T) {
	h := newHostEnv(t)
	for k, v := range map[string]string{"expectations.yaml": lineHead + lineRows(), "sources.yaml": lineSources} {
		if err := os.WriteFile(filepath.Join(h.dir, k), []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h.env["ALERT_MAILER_REGISTRY"] = filepath.Join(h.dir, "expectations.yaml")
	if cfg, code, _, _ := h.load(t); cfg != nil || code != exitConfig {
		t.Errorf("a registry without its log sources: %d", code)
	}
	h.env["ALERT_MAILER_LOG_SOURCES"] = filepath.Join(h.dir, "sources.yaml")
	h.policy(t, "  daily_line: always", "canary: {alert: DeliveryCanary, window_utc: \"13:00-14:00\"}")
	cfg, code, _, errOut := h.load(t, "--check-config")
	if cfg == nil {
		t.Fatalf("%d %s", code, errOut)
	}
	var out, bad strings.Builder
	if code := cfg.report(h.get, &out, &bad); code != 0 || !strings.Contains(out.String(), "daily line every day; it names what is missing from "+h.env["ALERT_MAILER_REGISTRY"]) ||
		!strings.Contains(out.String(), "delivery canary DeliveryCanary, due 13:00 to 14:00 UTC") {
		t.Errorf("%d\n%s%s", code, out.String(), bad.String())
	}
	if err := os.WriteFile(h.env["ALERT_MAILER_REGISTRY"], []byte("schema: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code := cfg.report(h.get, &out, &bad); code != exitConfig || !strings.Contains(bad.String(), "ALERT_MAILER_REGISTRY") {
		t.Errorf("a registry that is none: %d %s", code, bad.String())
	}
	h.env["ALERT_MAILER_REGISTRY"] = "expectations.yaml"
	if cfg, _, _, _ := h.load(t); cfg != nil {
		t.Error("a relative path was taken")
	}
	h.policy(t, "  daily_line: sometimes", "")
	delete(h.env, "ALERT_MAILER_REGISTRY")
	delete(h.env, "ALERT_MAILER_LOG_SOURCES")
	if cfg, _, _, errOut := h.load(t); cfg != nil || !strings.Contains(errOut, "mailer.daily_line") {
		t.Errorf("daily_line sometimes: %s", errOut)
	}
}

// writeBootID writes one boot of west with a given id.
func writeBootID(t *testing.T, path, id string, at time.Time) {
	t.Helper()
	line := fmt.Sprintf(`{"boot_id":%q,"booted_at":%d,"host":"west","previous":"planned","stack":"up"}`+"\n", id, at.Unix())
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
}
