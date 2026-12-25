// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/expectations"
)

const repo = "../.."

func call(args ...string) (code int, stdout, stderr string) {
	var o, e bytes.Buffer
	code = run(args, &o, &e)
	return code, o.String(), e.String()
}

func TestCommandLine(t *testing.T) {
	for _, c := range []struct {
		args        []string
		code        int
		out, errout string
	}{
		{[]string{"--version"}, 0, "warden (unheaded)", ""},
		{[]string{"--help"}, 0, "check", ""},
		{[]string{"--man"}, 0, ".TH", ""},
		{nil, 2, "", "Try 'warden --help'"},
		{[]string{"chek"}, 2, "", "chek"},
		{[]string{"check", "--help"}, 0, "--host", ""},
		{[]string{"check", "--hosts", "x"}, 2, "", "hosts"},
		{[]string{"check", "extra"}, 2, "", "extra"},
	} {
		code, out, errout := call(c.args...)
		if code != c.code || !strings.Contains(out, c.out) || !strings.Contains(errout, c.errout) {
			t.Errorf("warden %v: exit %d, want %d\nstdout: %s\nstderr: %s", c.args, code, c.code, out, errout)
		}
	}
}

func TestCheckCountsTheRepositorysRegistry(t *testing.T) {
	code, out, errout := call("check", "--root", repo)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errout)
	}
	for _, w := range []string{`(?m)^west\s+timer\s`, `(?m)^east\s+unit\s`, `(?m)^all\s+all\s`} {
		if !regexp.MustCompile(w).MatchString(out) {
			t.Errorf("no line %s in:\n%s", w, out)
		}
	}
	_, east, _ := call("check", "--root", repo, "--host", "east")
	if strings.Contains(east, "west") || !strings.Contains(east, "east") {
		t.Errorf("--host east printed:\n%s", east)
	}
	if code, _, errout := call("check", "--root", repo, "--host", "north"); code != 2 || !strings.Contains(errout, "north") {
		t.Errorf("an unknown host: exit %d, %s", code, errout)
	}
}

func TestCheckRefusesABadRegistry(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "e.yaml")
	if err := os.WriteFile(bad, []byte("schema: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, errout := call("check", "--root", repo, "--registry", bad); code != 1 || out != "" || !strings.Contains(errout, "schema") {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out, errout)
	}
	if code, _, _ := call("check", "--root", repo, "--registry", bad+".gone"); code != 1 {
		t.Errorf("a missing registry: exit %d", code)
	}
}

// The columns are the figures the registry exists to give: each count stands
// under its own heading.
func TestCountsStandUnderTheirHeading(t *testing.T) {
	f := &expectations.File{Hosts: map[string]expectations.Host{"west": {Warden: "planned"}}}
	add := func(n int, r expectations.Row) {
		for range n {
			r.Host = "west"
			f.Rows = append(f.Rows, r)
		}
	}
	f.Defaults.GapMaxAge, f.Defaults.ReviewAfter = "30d", "90d"
	add(1, expectations.Row{Kind: "heartbeat", Status: "expected"}) // HeartbeatMissing judges it
	add(2, expectations.Row{Signal: "west/unit/hand", Kind: "unit", Status: "expected", Boot: "manual"})
	add(3, expectations.Row{Kind: "unit", Status: "planned: some day", Since: "2026-09-01"})
	add(4, expectations.Row{Kind: "unit", Status: "waived: a demo", Since: "2026-12-20"})
	add(5, expectations.Row{Kind: "log-source", Status: "gap: gap", Since: "2026-11-01"})
	var b bytes.Buffer
	printCounts(&b, f, "", time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC))
	lines := strings.Split(b.String(), "\n")
	head, all := strings.Fields(lines[0]), []string(nil)
	for _, l := range lines {
		if strings.HasPrefix(l, "all ") {
			all = strings.Fields(l)
		}
	}
	got := map[string]string{}
	for i, h := range head {
		if i < len(all) {
			got[h] = all[i]
		}
	}
	for h, want := range map[string]string{"ROWS": "15", "COVERED": "1", "UNWATCHED": "2", "PLANNED": "3", "WAIVED": "4", "GAP": "5"} {
		if got[h] != want {
			t.Errorf("%s = %q, want %s in:\n%s", h, got[h], want, b.String())
		}
	}
	for _, l := range []string{"while stopped: 2\n", "longer than 30d: 5\n", "looked at again: 3\n"} {
		if !strings.Contains(b.String(), l) {
			t.Errorf("no line ends in %q:\n%s", l, b.String())
		}
	}
}

// A rule held back, a row planned or waived: once that is older than
// review_after it is named, with its day and its reason, not only counted. A
// count says that something waits; nobody can look again at a number.
func TestWhatWaitsTooLongIsNamed(t *testing.T) {
	f := &expectations.File{Hosts: map[string]expectations.Host{"west": {Warden: "planned"}, "east": {Warden: "planned"}}}
	f.Defaults.GapMaxAge, f.Defaults.ReviewAfter = "30d", "90d"
	f.Rows = []expectations.Row{
		{Signal: "west/series/old", Host: "west", Kind: "series", Status: "expected", RuleHeld: "its series is not on the host yet", RuleHeldSince: "2026-06-01"},
		{Signal: "west/series/new", Host: "west", Kind: "series", Status: "expected", RuleHeld: "its image has no gauge yet", RuleHeldSince: "2026-12-20"},
		{Signal: "east/unit/some-day", Host: "east", Kind: "unit", Status: "planned: installed some day", Since: "2026-07-01"},
		{Signal: "west/unit/demo", Host: "west", Kind: "unit", Status: "waived: a demo", Since: "2026-12-01"},
	}
	var b bytes.Buffer
	printCounts(&b, f, "", time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC))
	out := b.String()
	for _, want := range []string{
		"on the host: 2\n",
		"looked at again: 2\n",
		"  west/series/old  rule held back since 2026-06-01: its series is not on the host yet\n",
		"  east/unit/some-day  planned since 2026-07-01: installed some day\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	for _, not := range []string{"west/series/new", "west/unit/demo"} {
		if strings.Contains(out, not) {
			t.Errorf("%s is inside review_after and is named:\n%s", not, out)
		}
	}
	// One host's rows only.
	b.Reset()
	printCounts(&b, f, "west", time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC))
	if out := b.String(); !strings.Contains(out, "looked at again: 1\n") || strings.Contains(out, "east/unit/some-day") || !strings.Contains(out, "west/series/old") {
		t.Errorf("--host west:\n%s", out)
	}
}
