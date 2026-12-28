// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/expectations"
)

// Whole digests over the repository's own policy and registry, as a person
// gets them: short enough for a phone, and true in what they leave out. With
// MAILER_SAMPLES set to a file they are written there.

// sampleRig is a mailer on west with the repository's policy and registry.
type sampleRig struct {
	*lineRig
	reg *expectations.File
}

func newSampleRig(t *testing.T, hosts ...string) *sampleRig {
	t.Helper()
	const repo = "../../"
	files := registryFiles{repo + "config/monitoring/expectations.yaml", repo + "config/logging/sources.yaml"}
	reg, err := files.load()
	if err != nil {
		t.Fatal(err)
	}
	r := &sampleRig{&lineRig{t: t, mail: &fakeSender{}, c: &clock{time.Date(2026, 12, 29, 8, 5, 0, 0, chicago)}, dir: t.TempDir()}, reg}
	r.boot(lineAlways, hosts...)
	cfg, err := loadSettings(repo + "observability/alerting/policy.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.BootEventsFile, cfg.HostStateFile = filepath.Join(r.dir, "boots.jsonl"), filepath.Join(r.dir, "host_state.prom")
	cfg.HostStateUID = uint32(os.Getuid())
	r.m.cfg, r.m.registry = cfg, files
	if len(hosts) > 1 {
		r.m.st.GapsNamed = "2026-12-28" // yesterday, a Monday
	}
	return r
}

// rows is the ids of the owed rows a host's warden looks at, of some kinds.
func (r *sampleRig) rows(host string, want func(expectations.Row) bool) (out []string) {
	for _, row := range r.reg.WatchedFrom(host) {
		if row.Owed() && r.reg.ForWarden(row) && want(row) {
			out = append(out, row.Signal)
		}
	}
	return out
}

func anyRow(expectations.Row) bool { return true }

// noon runs the day from 08:05 to the digest: a beat of each host every two
// minutes while it is up, the stack's heartbeat, the canary.
func (r *sampleRig) noon(silentFrom map[string]time.Time, canary bool, edit map[string]func(*expectations.Beat)) Message {
	r.t.Helper()
	end := time.Date(2026, 12, 29, 12, 0, 0, 0, chicago)
	for ; !r.c.t.After(end); r.c.t = r.c.t.Add(time.Minute) {
		for _, h := range r.m.beats.cfg.order {
			if from, ok := silentFrom[h]; r.c.t.Minute()%2 == 0 && (!ok || r.c.t.Before(from)) {
				r.beat(h, func(b *expectations.Beat) {
					b.Checked = len(r.rows(h, anyRow))
					if edit[h] != nil {
						edit[h](b)
					}
				})
			}
		}
		if r.c.t.Minute()%5 == 0 {
			if err := r.m.PipelineSeen(); err != nil {
				r.t.Fatal(err)
			}
		}
		if canary && r.c.t.Hour() == 10 && r.c.t.Minute() == 2 {
			if err := r.m.Ticket(Webhook{Alerts: []Alert{{Status: "firing", Fingerprint: "c", StartsAt: r.c.t.Add(-2 * time.Minute), Labels: map[string]string{"alertname": r.m.cfg.Canary}}}}); err != nil {
				r.t.Fatal(err)
			}
		}
		if err := r.m.Tick(); err != nil {
			r.t.Fatal(err)
		}
	}
	if len(r.mail.sent) != 1 {
		r.t.Fatalf("%d mails", len(r.mail.sent))
	}
	return r.mail.sent[0]
}

func TestWholeDigests(t *testing.T) {
	t.Parallel()
	sample := func(name string, m Message, most int, says ...string) string {
		t.Helper()
		if n := strings.Count(m.Body, "\n") + 1; n > most {
			t.Errorf("%s: %d lines, at most %d:\n%s", name, n, most, m.Body)
		}
		for _, s := range says {
			if !strings.Contains(m.Subject+"\n"+m.Body, s) {
				t.Errorf("%s: no %q in:\n%s\n\n%s", name, s, m.Subject, m.Body)
			}
		}
		return fmt.Sprintf("### %s\n\n```\nSubject: %s\n\n%s\n```\n\n", name, m.Subject, m.Body)
	}
	hand := func(r *sampleRig) func(*expectations.Beat) {
		return func(b *expectations.Beat) {
			ids := r.rows("west", func(row expectations.Row) bool { return row.Hand() != "" })
			slices.SortStableFunc(ids, func(x, y string) int {
				return b2i(!strings.Contains(x, "/page/")) - b2i(!strings.Contains(y, "/page/"))
			})
			b.Waiting, b.Manual = len(ids), ids
		}
	}
	var out strings.Builder

	r := newSampleRig(t, "east", "west")
	well := r.noon(nil, true, nil)
	out.WriteString(sample("1. All well", well, 24, "[digest] 0 open, all present\n", " All present.\n"))
	if strings.Contains(well.Subject+well.Body, "anary") {
		t.Errorf("the canary is in the mail of a good day:\n%s", well.Body)
	}

	r = newSampleRig(t, "east", "west")
	three := missing(r.c.t.Add(-time.Hour), "west/unit/unheaded-tyrin", "west/file/well-latest")
	out.WriteString(sample("2. Three missing", r.noon(nil, true, map[string]func(*expectations.Beat){"west": three,
		"east": missing(r.c.t.Add(-49*time.Hour), "east/unit/huginn")}), 34, ", 3 missing", "the verdicts page is empty", "- east/unit/huginn, since Dec 27"))

	r = newSampleRig(t, "east", "west")
	writeBootID(t, r.m.cfg.BootEventsFile, beatBootA, time.Date(2026, 12, 29, 8, 1, 0, 0, chicago))
	out.WriteString(sample("3. West off all night (shut down in order at 23:10, switched on at 08:01)", r.noon(nil, true, map[string]func(*expectations.Beat){"west": hand(r)}), 34,
		"west booted Dec 29 08:01 CST", "previous shutdown: planned", "Waiting for a manual start since west booted Dec 29 08:01 CST: ", "None of them is missing; "))

	r = newSampleRig(t, "east", "west")
	out.WriteString(sample("4. East not heard since 08:12", r.noon(map[string]time.Time{"east": time.Date(2026, 12, 29, 8, 13, 0, 0, chicago)}, true, nil), 34,
		", east silent", ", none missing", "east is silent and not in that count.\n"))

	for _, tc := range []struct {
		name   string
		canary bool
		says   string
	}{
		{"5. The first day after the rollout, west alone", true, "5 could not be read"},
		// The stack's heartbeat came all morning and the canary did not.
		{"6. The same, and the canary did not reach the mailer", false, ", ticket route broken, "},
	} {
		r = newSampleRig(t, "west")
		writeBootID(t, r.m.cfg.BootEventsFile, beatBootA, time.Date(2026, 12, 29, 7, 40, 0, 0, chicago))
		m := r.noon(nil, tc.canary, map[string]func(*expectations.Beat){"west": func(b *expectations.Beat) { hand(r)(b); b.Unknown = 5 }})
		out.WriteString(sample(tc.name, m, 36, tc.says, "judged by nothing yet", ", none missing, 5 not read"))
	}

	if path := os.Getenv("MAILER_SAMPLES"); path != "" {
		if err := os.WriteFile(path, []byte(out.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
