// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/crypto/mlsig"
)

// reportHost is one host that signs reports, with a clock of its own.
type reportHost struct {
	t                     *testing.T
	dir                   string
	status, key, pub, out string
	now                   time.Time
	slept                 time.Duration
	args                  []string // what every report of this host is given besides its files
	onSleep               func()
}

func newReportHost(t *testing.T) *reportHost {
	t.Helper()
	d := t.TempDir()
	h := &reportHost{
		t: t, dir: d, now: time.Date(2026, 12, 25, 7, 20, 0, 0, time.UTC),
		status: filepath.Join(d, "status.json"), out: filepath.Join(d, "report.txt"),
		args: []string{"--counts"},
	}
	h.key, h.pub = h.newKey("report", mlsig.MLDSA87)
	h.writeStatus(h.now.Add(-time.Minute), map[string]int{"present": 4, "missing": 1, "unknown": 2, "manual": 1, "planned": 3})
	return h
}

func (h *reportHost) newKey(name string, set mlsig.ParamSet) (key, pub string) {
	h.t.Helper()
	k, err := mlsig.GenerateKey(set)
	if err != nil {
		h.t.Fatal(err)
	}
	pem, err := mlsig.MarshalPrivateKeyPEM(k)
	if err != nil {
		h.t.Fatal(err)
	}
	key, pub = filepath.Join(h.dir, name+".key"), filepath.Join(h.dir, name+".pub")
	h.put(key, pem)
	h.put(pub, k.Public().Bytes())
	return key, pub
}

func (h *reportHost) put(path string, b []byte) {
	h.t.Helper()
	if err := os.WriteFile(path, b, 0o600); err != nil {
		h.t.Fatal(err)
	}
}

func (h *reportHost) read(path string) []byte {
	h.t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		h.t.Fatal(err)
	}
	return b
}

// statusDoc is a status file as the warden's own snapshot writes it, full of
// the words that must never leave the house.
func statusDoc(ended time.Time, counts map[string]int) snapshot {
	s := snapshot{Host: "west", BootID: "7d2f0c1e-secret-boot", Started: ended.Unix() - 1, Ended: ended.Unix(), Counts: map[string]int{}}
	for _, st := range states {
		s.Counts[st] = counts[st]
		for i := range counts[st] {
			s.Rows = append(s.Rows, outcome{Signal: fmt.Sprintf("west/unit/secret-%s-%d", st, i), Kind: "unit", State: st, Reason: "refused at 192.0.2.77"})
		}
	}
	return s
}

func (h *reportHost) writeStatus(ended time.Time, counts map[string]int) {
	h.t.Helper()
	raw, err := json.Marshal(statusDoc(ended, counts))
	if err != nil {
		h.t.Fatal(err)
	}
	h.put(h.status, raw)
}

func (h *reportHost) clock() reportClock {
	return reportClock{now: func() time.Time { return h.now }, sleep: func(d time.Duration) {
		h.slept += d
		h.now = h.now.Add(d)
		if h.onSleep != nil {
			h.onSleep()
		}
	}}
}

func (h *reportHost) report(more ...string) (code int, stdout, stderr string) {
	h.t.Helper()
	var o, e strings.Builder
	args := append([]string{"--status", h.status, "--key", h.key, "--out", h.out}, h.args...)
	code = makeReport(append(args, more...), &o, &e, h.clock())
	return code, o.String(), e.String()
}

// verify asks the verifier about a file; the last argument may be another
// file than the host's own.
func (h *reportHost) verify(args ...string) (code int, stdout, stderr string) {
	h.t.Helper()
	var o, e strings.Builder
	code = verifyReport(args, &o, &e, h.clock())
	return code, o.String(), e.String()
}

func (h *reportHost) mustReport(want string) {
	h.t.Helper()
	if code, _, e := h.report(); code != 0 {
		h.t.Fatalf("report: exit %d: %s", code, e)
	}
	if line, _, _ := strings.Cut(string(h.read(h.out)), "\n"); line != want {
		h.t.Fatalf("the report says %s, want %s", line, want)
	}
}

func (h *reportHost) refused(why string, args ...string) {
	h.t.Helper()
	code, o, e := h.verify(args...)
	if code != 1 || !strings.Contains(e, why) || o != "" {
		h.t.Errorf("verify-report %v: exit %d, %q %q; want 1 and %q", args, code, o, e, why)
	}
}

// signed is a file as a holder of the true key could make it from any text.
func (h *reportHost) signed(text, ctx string) []byte {
	h.t.Helper()
	k, err := mlsig.LoadPrivateKeyFile(h.key)
	if err != nil {
		h.t.Fatal(err)
	}
	sig, err := mlsig.Sign(k, mlsig.PurposeOther, []byte(text), ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	return []byte(text + "\n" + base64.StdEncoding.EncodeToString(sig) + "\n")
}

// D12: what leaves the house is a
// version, a day and a signature; two counts and what waits only where they
// were asked for. These are the tests that fail when anything else can.
var (
	bareReport    = regexp.MustCompile(`\A\{"v":1,"day":"20[0-9]{2}-[01][0-9]-[0-3][0-9]"\}\n([A-Za-z0-9+/]+={0,2})\n\z`)
	countedReport = regexp.MustCompile(`\A\{"v":1,"day":"20[0-9]{2}-[01][0-9]-[0-3][0-9]","checked":[0-9]{1,6},"waiting":[0-9]{1,6},"missing":[0-9]{1,6}\}\n([A-Za-z0-9+/]+={0,2})\n\z`)
)

// By default nothing is said of the host but that it was there: the status
// file is not opened, whatever is in it, and nobody waits for it.
func TestReportSaysADayByDefault(t *testing.T) {
	h := newReportHost(t)
	h.args = nil
	for _, do := range []func(){
		func() {},
		func() { h.writeStatus(h.now.Add(-9*time.Hour), map[string]int{"missing": 7}) },
		func() { _ = os.Remove(h.status) },
	} {
		do()
		_ = os.Remove(h.out)
		code, o, e := h.report("--wait", "5m")
		if code != 0 || o != "report of 2026-12-25 signed: no counts\n" || e != "" || h.slept != 0 {
			t.Fatalf("exit %d after %s, %q %q", code, h.slept, o, e)
		}
		if raw := h.read(h.out); !bareReport.Match(raw) {
			t.Fatalf("the file is not a version, a day and a signature:\n%s", raw)
		}
		if code, o, e := h.verify("--pub", h.pub, h.out); code != 0 || o != "report of 2026-12-25 holds: no counts\n" {
			t.Fatalf("the verifier: exit %d, %q %q", code, o, e)
		}
	}
}

func TestReportHoldsNoOtherString(t *testing.T) {
	h := newReportHost(t)
	h.mustReport(`{"v":1,"day":"2026-12-25","checked":8,"waiting":1,"missing":3}`)
	raw := h.read(h.out)
	m := countedReport.FindSubmatch(raw)
	if m == nil {
		t.Fatalf("the file is not a version, a day, the counts and a signature:\n%s", raw)
	}
	if sig, err := base64.StdEncoding.DecodeString(string(m[1])); err != nil || len(sig) != mlsig.MLDSA87.SignatureSize() {
		t.Errorf("the second line is %d bytes (%v), not one ML-DSA-87 signature", len(sig), err)
	}
	// And at the source: a report has no field a word could travel in.
	for f := range reflect.TypeFor[report]().Fields() {
		if f.Type.Kind() != reflect.Int && f.Type.Kind() != reflect.Bool && f.Type != reflect.TypeFor[time.Time]() {
			t.Errorf("report.%s is a %s: only a number, a yes or no, and the day may be in a report", f.Name, f.Type)
		}
	}
	// Whatever is in the status file: no word of it is in the report.
	for _, w := range []string{"west", "secret", "192.0.2", "unit", "boot"} {
		if strings.Contains(strings.SplitN(string(raw), "\n", 2)[0], w) {
			t.Errorf("the report holds %q", w)
		}
	}
	if info, err := os.Stat(h.out); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the report's mode is %v (%v), want 0600 until it is pushed", info.Mode(), err)
	}
}

// The day is UTC's, whatever the host's own zone is.
func TestReportDayIsUTC(t *testing.T) {
	h := newReportHost(t)
	h.now = time.Date(2026, 12, 25, 23, 30, 0, 0, time.FixedZone("CST", -6*3600)) // 05:30 the next day
	h.writeStatus(h.now, map[string]int{"present": 2})
	h.mustReport(`{"v":1,"day":"2026-12-26","checked":2,"waiting":0,"missing":0}`)
}

// A row that could not be read is counted with the missing: "0 missing" must
// not stand for "I could not look".
func TestReportUnknownIsNotPresent(t *testing.T) {
	h := newReportHost(t)
	h.writeStatus(h.now, map[string]int{"present": 1, "unknown": 5})
	h.mustReport(`{"v":1,"day":"2026-12-25","checked":6,"waiting":0,"missing":5}`)
}

// What waits for a manual start is not running, and somebody knows: it is said
// apart, not as seen present (review F3).
func TestReportWaitingIsNotPresent(t *testing.T) {
	h := newReportHost(t)
	h.writeStatus(h.now, map[string]int{"present": 1, "manual": 117})
	h.mustReport(`{"v":1,"day":"2026-12-25","checked":118,"waiting":117,"missing":0}`)
	want := "118 signals checked: 1 seen present, 117 waiting for a manual start, 0 missing or unreadable\n"
	if code, o, e := h.verify("--pub", h.pub, h.out); code != 0 || !strings.HasSuffix(o, want) {
		t.Errorf("exit %d, %q %q", code, o, e)
	}
}

const nothingKnown = `{"v":1,"day":"2026-12-25","checked":0,"waiting":0,"missing":0}`

// Nothing known is said as nothing checked, never as "nothing missing", and the
// report still goes out: it proves that the host is alive.
func TestReportStatusThatSaysNothing(t *testing.T) {
	good := func(h *reportHost) snapshot { return statusDoc(h.now, map[string]int{"present": 3}) }
	put := func(h *reportHost, v any) {
		raw, err := json.Marshal(v)
		if err != nil {
			h.t.Fatal(err)
		}
		h.put(h.status, raw)
	}
	for name, c := range map[string]struct {
		do  func(h *reportHost)
		why string
	}{
		"stale":              {func(h *reportHost) { h.writeStatus(h.now.Add(-4*time.Minute), map[string]int{"present": 3}) }, "old"},
		"from time to come":  {func(h *reportHost) { h.writeStatus(h.now.Add(time.Hour), map[string]int{"present": 3}) }, "time to come"},
		"no time":            {func(h *reportHost) { s := good(h); s.Ended = 0; put(h, s) }, "does not say when"},
		"not there":          {func(h *reportHost) { _ = os.Remove(h.status) }, "cannot be read"},
		"torn":               {func(h *reportHost) { h.put(h.status, h.read(h.status)[:200]) }, "not whole"},
		"empty":              {func(h *reportHost) { h.put(h.status, nil) }, "not whole"},
		"two documents":      {func(h *reportHost) { h.put(h.status, append(h.read(h.status), "{}"...)) }, "not whole"},
		"nothing checked":    {func(h *reportHost) { h.writeStatus(h.now, map[string]int{"planned": 9}) }, "checked nothing"},
		"counts gone":        {func(h *reportHost) { s := good(h); s.Counts = nil; put(h, s) }, "do not agree"},
		"counts and rows":    {func(h *reportHost) { s := good(h); s.Counts[statePresent] = 300; put(h, s) }, "do not agree"},
		"rows gone":          {func(h *reportHost) { s := good(h); s.Rows = nil; put(h, s) }, "do not agree"},
		"a state of no kind": {func(h *reportHost) { s := good(h); s.Rows = append(s.Rows, outcome{State: "fine"}); put(h, s) }, "none of the warden's"},
		"a link":             {func(h *reportHost) { _ = os.Rename(h.status, h.status+"2"); _ = os.Symlink("status.json2", h.status) }, "cannot be read"},
		"too large":          {func(h *reportHost) { h.put(h.status, make([]byte, maxStatus+1)) }, "cannot be read"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newReportHost(t)
			c.do(h)
			code, o, e := h.report()
			if code != 0 || !strings.Contains(e, c.why) {
				t.Fatalf("exit %d, %q %q; want 0 and %q", code, o, e, c.why)
			}
			if line, _, _ := strings.Cut(string(h.read(h.out)), "\n"); line != nothingKnown {
				t.Errorf("the report says %s, want %s", line, nothingKnown)
			}
			if code, o, e := h.verify("--pub", h.pub, h.out); code != 0 || !strings.Contains(o, "nothing is known") {
				t.Errorf("the verifier: exit %d, %q %q", code, o, e)
			}
		})
	}
}

// Another lane adds fields to the status file: the ones this reads still count.
func TestReportStatusMayHaveMoreFields(t *testing.T) {
	h := newReportHost(t)
	raw := strings.Replace(string(h.read(h.status)), `"kind":`, `"module":"zhen","left_out":"why","kind":`, 1)
	h.put(h.status, []byte(strings.Replace(raw, "{", `{"schema":2,"new":{"a":[1]},`, 1)))
	h.mustReport(`{"v":1,"day":"2026-12-25","checked":8,"waiting":1,"missing":3}`)
}

// Right after a boot the last status is from before it: the report waits for
// a cycle, and says what it has when none comes.
func TestReportWaitsForACycle(t *testing.T) {
	h := newReportHost(t)
	h.writeStatus(h.now.Add(-9*time.Hour), map[string]int{"present": 1})
	h.onSleep = func() {
		if h.slept >= 40*time.Second {
			h.writeStatus(h.now, map[string]int{"present": 5})
		}
	}
	if code, _, e := h.report("--wait", "5m"); code != 0 {
		t.Fatal(code, e)
	}
	if got := string(h.read(h.out)); !strings.Contains(got, `"checked":5,"waiting":0,"missing":0}`) {
		t.Errorf("it did not wait for the cycle: %.90s", got)
	}

	// The day is the one the wait ended in: a report of the day before would be
	// a day old when it is signed.
	h = newReportHost(t)
	h.now = time.Date(2026, 12, 25, 23, 59, 30, 0, time.UTC)
	h.writeStatus(h.now.Add(-9*time.Hour), map[string]int{"present": 1})
	h.onSleep = func() {
		if h.slept >= 40*time.Second {
			h.writeStatus(h.now, map[string]int{"present": 5})
		}
	}
	if code, _, e := h.report("--wait", "5m"); code != 0 || !strings.Contains(string(h.read(h.out)), `"day":"2026-12-26"`) {
		t.Errorf("a wait over midnight: exit %d, %s, %.60s", code, e, h.read(h.out))
	}

	h = newReportHost(t)
	_ = os.Remove(h.status)
	if code, _, e := h.report("--wait", "2m"); code != 0 || h.slept < 2*time.Minute || h.slept > 3*time.Minute {
		t.Errorf("exit %d after %s: %s", code, h.slept, e)
	}
}

// One report a day: a second run leaves the first one's bytes alone, so the
// day never has two that differ.
func TestReportOneADay(t *testing.T) {
	h := newReportHost(t)
	h.mustReport(`{"v":1,"day":"2026-12-25","checked":8,"waiting":1,"missing":3}`)
	first := h.read(h.out)
	h.now = h.now.Add(10 * time.Hour)
	h.writeStatus(h.now, map[string]int{"present": 9})
	if code, o, e := h.report(); code != 0 || !strings.Contains(o, "already") {
		t.Fatalf("exit %d, %q %q", code, o, e)
	}
	if !slices.Equal(first, h.read(h.out)) {
		t.Error("a second report was signed for one day")
	}
	h.now = h.now.Add(24 * time.Hour)
	h.writeStatus(h.now, map[string]int{"present": 9})
	h.mustReport(`{"v":1,"day":"2026-12-26","checked":9,"waiting":0,"missing":0}`)

	// A report of a day to come: this clock is behind now, or it was ahead when
	// that was signed, and then whoever holds the push key could use it on that
	// day. The clock first: a new key for a clock that is behind mends nothing
	// (review F7). Said, not signed over.
	h.now = h.now.Add(-24 * time.Hour)
	code, _, e := h.report()
	behind, ahead := strings.Index(e, "is behind now"), strings.Index(e, "was ahead when")
	if code != 1 || !strings.Contains(e, "2026-12-26") || behind < 0 || ahead < behind {
		t.Errorf("exit %d, %q", code, e)
	}

	// Something that is no report of this key does not stand in the way.
	h.writeStatus(h.now, map[string]int{"present": 7})
	for _, old := range [][]byte{[]byte("half a rep"), make([]byte, maxReportFile+1)} {
		h.put(h.out, old)
		h.mustReport(`{"v":1,"day":"2026-12-25","checked":7,"waiting":0,"missing":0}`)
	}
}

func TestReportKey(t *testing.T) {
	h := newReportHost(t)
	old, _ := h.newKey("old", mlsig.MLDSA65)
	for name, args := range map[string][]string{
		"missing key":    {"--key", filepath.Join(h.dir, "none")},
		"ML-DSA-65":      {"--key", old},
		"a public key":   {"--key", h.pub},
		"no way to save": {"--out", filepath.Join(h.dir, "none", "report")},
	} {
		if code, _, e := h.report(args...); code != 1 || e == "" {
			t.Errorf("%s: exit %d, %q", name, code, e)
		}
	}
	if _, err := os.Stat(h.out); err == nil {
		t.Error("a report was written without its key")
	}
	for name, args := range map[string][]string{
		"no key":     {"--key", ""},
		"no out":     {"--out", ""},
		"zero age":   {"--max-status-age", "0s"},
		"wait below": {"--wait", "-1s"},
		"skew below": {"--clock-skew", "-1s"},
		"an operand": {"more"},
	} {
		if code, _, _ := h.report(args...); code != 2 {
			t.Errorf("%s: exit %d, want 2", name, code)
		}
	}
}

func TestVerifyTakesATrueReport(t *testing.T) {
	h := newReportHost(t)
	h.mustReport(`{"v":1,"day":"2026-12-25","checked":8,"waiting":1,"missing":3}`)
	code, o, e := h.verify("--pub", h.pub, h.out)
	if code != 0 || o != "report of 2026-12-25 holds: 8 signals checked: 4 seen present, 1 waiting for a manual start, 3 missing or unreadable\n" || e != "" {
		t.Errorf("exit %d, %q %q", code, o, e)
	}
}

// The age counts from the start of the report's day, in UTC. Counted from its
// end, yesterday's report would pass all of today.
func TestVerifyAge(t *testing.T) {
	h := newReportHost(t)
	h.mustReport(`{"v":1,"day":"2026-12-25","checked":8,"waiting":1,"missing":3}`)
	day := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		at  time.Duration
		why string
	}{
		{0, ""}, {13 * time.Hour, ""}, {26 * time.Hour, ""},
		{26*time.Hour + time.Second, "26h0m1s old"},
		{37 * time.Hour, "old"},
		{365 * 24 * time.Hour, "old"},
		{-5 * time.Minute, ""}, // the skew of two clocks
		{-5*time.Minute - time.Second, "has not come yet"},
		{-23 * time.Hour, "has not come yet"},
		{-48 * time.Hour, "has not come yet"},
	} {
		h.now = day.Add(c.at)
		if c.why != "" {
			h.refused(c.why, "--pub", h.pub, h.out)
		} else if code, _, e := h.verify("--pub", h.pub, h.out); code != 0 {
			t.Errorf("%s after the day began: exit %d, %s", c.at, code, e)
		}
	}
	h.now = day.Add(30 * time.Hour)
	if code, _, e := h.verify("--pub", h.pub, "--max-age", "31h", h.out); code != 0 {
		t.Errorf("--max-age 31h: exit %d, %s", code, e)
	}
}

// Every change of the file is refused, and a day is part of what is signed.
func TestVerifyRefusesWhatWasNotSigned(t *testing.T) {
	h := newReportHost(t)
	h.mustReport(`{"v":1,"day":"2026-12-25","checked":8,"waiting":1,"missing":3}`)
	raw := string(h.read(h.out))
	line, sig, _ := strings.Cut(raw, "\n")
	bad := filepath.Join(h.dir, "bad")
	for name, c := range map[string]struct{ text, why string }{
		"unsigned":                {line + "\n", "two lines"},
		"unsigned, no newline":    {line, "two lines"},
		"an empty signature":      {line + "\n\n", "signature"},
		"empty":                   {"", "two lines"},
		"replayed under a day":    {strings.Replace(raw, "12-25", "12-26", 1), "does not verify"},
		"a count changed":         {strings.Replace(raw, `"missing":3`, `"missing":0`, 1), "does not verify"},
		"a space":                 {strings.Replace(raw, `,"day"`, `, "day"`, 1), "does not verify"},
		"a byte of the signature": {line + "\n" + flip(sig), "does not verify"},
		"half the signature":      {line + "\n" + sig[:3000] + "\n", "signature"},
		"not base64":              {line + "\n" + strings.Repeat("!", 6172) + "\n", "signature"},
		"a break in the base64":   {line + "\n" + sig[:100] + "\r" + sig[100:], "signature"},
		"a second report after":   {raw + raw, "larger"},
		"a third line":            {raw + "west\n", "two lines"},
		"no last newline":         {strings.TrimSuffix(raw, "\n"), "two lines"},
		"over the size":           {raw + strings.Repeat("a", maxReportFile), "larger"},
	} {
		h.put(bad, []byte(c.text))
		t.Run(name, func(t *testing.T) { h.t = t; h.refused(c.why, "--pub", h.pub, bad) })
	}
	h.t = t
	// The size is looked at before anything else, by whoever opens a report.
	if _, err := openReport(make([]byte, maxReportFile+1), nil, h.now); err == nil || !strings.Contains(err.Error(), "larger") {
		t.Errorf("a file over the size: %v", err)
	}
	h.now = h.now.Add(24 * time.Hour)
	h.put(bad, []byte(strings.Replace(raw, "12-25", "12-26", 1)))
	h.refused("does not verify", "--pub", h.pub, bad)
}

func flip(sig string) string {
	b := []byte(sig)
	if b[500] == 'A' {
		b[500] = 'B'
	} else {
		b[500] = 'A'
	}
	return string(b)
}

// Signed by the true key, and still not a report: the parse is as strict as
// if there were no signature.
func TestVerifyParsesStrictly(t *testing.T) {
	h := newReportHost(t)
	bad := filepath.Join(h.dir, "bad")
	for name, c := range map[string]struct{ text, why string }{
		"an extra field":       {`{"v":1,"day":"2026-12-25","host":"west"}`, "not a report"},
		"a field after counts": {`{"v":1,"day":"2026-12-25","checked":8,"waiting":1,"missing":3,"hosts":1}`, "not a report"},
		"a count alone":        {`{"v":1,"day":"2026-12-25","checked":8}`, "not a report"},
		"no waiting":           {`{"v":1,"day":"2026-12-25","checked":8,"missing":3}`, "not a report"},
		"a field twice":        {`{"v":1,"day":"2026-12-25","day":"2026-12-25"}`, "not a report"},
		"another order":        {`{"day":"2026-12-25","v":1}`, "not a report"},
		"version 2":            {`{"v":2,"day":"2026-12-25"}`, "version 2"},
		"version 2, new shape": {`{"v":2,"x":1}`, "version 2"},
		"version 0":            {`{"v":0,"day":"2026-12-25"}`, "version 0"},
		"no such day":          {`{"v":1,"day":"2026-02-30"}`, "no day"},
		"a zero in front":      {`{"v":1,"day":"2026-12-25","checked":08,"waiting":1,"missing":3}`, "as the warden writes it"},
		"below zero":           {`{"v":1,"day":"2026-12-25","checked":8,"waiting":1,"missing":-3}`, "not a report"},
		"more than checked":    {`{"v":1,"day":"2026-12-25","checked":8,"waiting":0,"missing":9}`, "add up"},
		"together more":        {`{"v":1,"day":"2026-12-25","checked":8,"waiting":5,"missing":4}`, "add up"},
		"a list":               {`[]`, "not a report"},
	} {
		h.put(bad, h.signed(c.text, reportContext))
		t.Run(name, func(t *testing.T) { h.t = t; h.refused(c.why, "--pub", h.pub, bad) })
	}
	h.t = t
	good := `{"v":1,"day":"2026-12-25","checked":8,"waiting":1,"missing":3}`
	h.put(bad, h.signed(good, reportContext))
	if code, _, e := h.verify("--pub", h.pub, bad); code != 0 {
		t.Errorf("the helper's own signature: exit %d, %s", code, e)
	}
	// What the key signs for another purpose is no report.
	h.put(bad, h.signed(good, "unheaded/gungnir/seal/v2"))
	h.refused("does not verify", "--pub", h.pub, bad)
}

// No key is never "nothing to check".
func TestVerifyKey(t *testing.T) {
	h := newReportHost(t)
	h.mustReport(`{"v":1,"day":"2026-12-25","checked":8,"waiting":1,"missing":3}`)
	_, other := h.newKey("other", mlsig.MLDSA87)
	h.refused("does not verify", "--pub", other, h.out)
	h.refused("public key", "--pub", filepath.Join(h.dir, "none.pub"), h.out)
	empty := filepath.Join(h.dir, "empty.pub")
	h.put(empty, nil)
	h.refused("public key", "--pub", empty, h.out)

	// ML-DSA-65 verifies elsewhere until the policy's day; this key is new.
	k, pub := h.newKey("old", mlsig.MLDSA65)
	h.key = k
	h.put(h.out, h.signed(`{"v":1,"day":"2026-12-25","checked":8,"waiting":1,"missing":3}`, reportContext))
	h.refused("ML-DSA-87", "--pub", pub, h.out)

	for name, args := range map[string][]string{
		"no --pub":     {h.out},
		"no file":      {"--pub", h.pub},
		"two files":    {"--pub", h.pub, h.out, h.out},
		"no age":       {"--pub", h.pub, "--max-age", "0s", h.out},
		"ahead, below": {"--pub", h.pub, "--max-ahead", "-1s", h.out},
		"a day ahead":  {"--pub", h.pub, "--max-ahead", "25h", h.out},
	} {
		if code, o, _ := h.verify(args...); code != 2 || o != "" {
			t.Errorf("%s: exit %d, %q; want 2", name, code, o)
		}
	}
}

func TestVerifyFileIsAFile(t *testing.T) {
	h := newReportHost(t)
	h.mustReport(`{"v":1,"day":"2026-12-25","checked":8,"waiting":1,"missing":3}`)
	link := filepath.Join(h.dir, "link")
	if err := os.Symlink("report.txt", link); err != nil {
		t.Fatal(err)
	}
	h.refused("not a regular file", "--pub", h.pub, link)
	h.refused("cannot be read", "--pub", h.pub, filepath.Join(h.dir, "none"))
	h.refused("not a regular file", "--pub", h.pub, h.dir)
}

// With the last report it took beside it, the verifier sees a second one for
// a day, and an older one put back.
func TestVerifySeen(t *testing.T) {
	h := newReportHost(t)
	seen, bad := filepath.Join(h.dir, "seen"), filepath.Join(h.dir, "bad")
	h.mustReport(`{"v":1,"day":"2026-12-25","checked":8,"waiting":1,"missing":3}`)
	h.put(seen, h.read(h.out))
	if code, _, e := h.verify("--pub", h.pub, "--seen", seen, h.out); code != 0 {
		t.Errorf("the same report again: exit %d, %s", code, e)
	}
	h.put(bad, h.signed(`{"v":1,"day":"2026-12-25","checked":8,"waiting":0,"missing":0}`, reportContext))
	h.refused("second report for 2026-12-25", "--pub", h.pub, "--seen", seen, bad)

	h.now = h.now.Add(17 * time.Hour) // 00:20 the next day: yesterday's still has its age
	h.put(seen, h.signed(`{"v":1,"day":"2026-12-26","checked":8,"waiting":0,"missing":0}`, reportContext))
	h.refused("older than the one of 2026-12-26", "--pub", h.pub, "--seen", seen, h.out)

	h.put(seen, []byte("nothing"))
	h.refused("seen", "--pub", h.pub, "--seen", seen, h.out)
	h.refused("seen", "--pub", h.pub, "--seen", filepath.Join(h.dir, "none"), h.out)
}

// own-report says whether a file is one this key signed, of whatever day: what
// the script asks before it replaces a branch it does not remember making.
func TestOwnReport(t *testing.T) {
	h := newReportHost(t)
	other, _ := h.newKey("other", mlsig.MLDSA87)
	h.mustReport(`{"v":1,"day":"2026-12-25","checked":8,"waiting":1,"missing":3}`)
	h.now = h.now.Add(400 * 24 * time.Hour)
	ask := func(key, file string) (int, string) {
		var o, e strings.Builder
		return ownReport([]string{"--key", key, file}, &o, &e, h.clock()), o.String() + e.String()
	}
	if code, o := ask(h.key, h.out); code != 0 || !strings.Contains(o, "2026-12-25") {
		t.Errorf("its own, 400 days old: exit %d, %s", code, o)
	}
	if code, o := ask(other, h.out); code != 1 || !strings.Contains(o, "does not verify") {
		t.Errorf("another key's: exit %d, %s", code, o)
	}
	foreign := filepath.Join(h.dir, "foreign")
	h.put(foreign, []byte("# a project\n"))
	for _, c := range []struct{ key, file string }{{h.key, foreign}, {h.key, filepath.Join(h.dir, "none")}, {filepath.Join(h.dir, "none"), h.out}} {
		if code, o := ask(c.key, c.file); code != 1 || o == "" {
			t.Errorf("%s: exit %d, %q", c.file, code, o)
		}
	}
	if code, _ := ask("", h.out); code != 2 {
		t.Errorf("no key: exit %d, want 2", code)
	}
}

// The two commands are in the table, with the real clock.
func TestReportCommands(t *testing.T) {
	h := newReportHost(t)
	h.writeStatus(time.Now(), map[string]int{"present": 2})
	var o, e strings.Builder
	if code := run([]string{"report", "--status", h.status, "--key", h.key, "--out", h.out}, &o, &e); code != 0 {
		t.Fatal(code, e.String())
	}
	if code := run([]string{"verify-report", "--pub", h.pub, h.out}, &o, &e); code != 0 || !strings.Contains(o.String(), "holds: no counts") {
		t.Fatal(code, o.String(), e.String())
	}
}

// The settings of both commands stand in the wiki with their defaults.
func TestReportSettingsAreInTheWiki(t *testing.T) {
	page := string(newReportHost(t).read("../../wiki/Service-Warden.md"))
	for _, l := range []string{
		"| `--status` | `" + defaultStatus + "` |", "| `--max-status-age` | `3m` |", "| `--wait` | `0s` |", "| `--counts` | off |", "| `--clock-skew` | `5m` |",
		"| `--max-age` | `26h` |", "| `--max-ahead` | `5m` |", "| `--seen` | none |", "| `--pub` | none |",
	} {
		if !strings.Contains(page, l) {
			t.Errorf("wiki/Service-Warden.md has no line %s", l)
		}
	}
	if defaultStatusAge != 3*time.Minute || defaultReportSkew != 5*time.Minute || defaultReportAge != 26*time.Hour || defaultReportAhead != 5*time.Minute {
		t.Error("a default is not the one the page gives")
	}
}

// Whatever bytes come, the verifier takes only a line that was signed, and a
// line the parser takes is one it would write itself.
func FuzzVerifyReport(f *testing.F) {
	k, err := mlsig.NewPrivateKey(mlsig.MLDSA87, []byte(strings.Repeat("k", mlsig.SeedSize)))
	if err != nil {
		f.Fatal(err)
	}
	r := report{V: reportVersion, Day: time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC), Counted: true, Checked: 8, Waiting: 1, Missing: 3}
	raw, err := sealReport(r, k)
	if err != nil {
		f.Fatal(err)
	}
	f.Add(raw)
	f.Add(raw[:len(raw)-1])
	f.Add([]byte(`{"v":1,"day":"2026-12-25"}` + "\nAAAA\n"))
	f.Add([]byte(r.line() + "\nAAAA\n"))
	f.Add([]byte(`{"v":1,"day":"2026-12-25","checked":08,"waiting":0,"missing":3}`))
	f.Add([]byte("\n\n"))
	pub := k.Public()
	f.Fuzz(func(t *testing.T, b []byte) {
		if got, err := openReport(b, pub, r.Day); err == nil && got != r {
			t.Fatalf("a report nobody signed was taken: %+v", got)
		}
		line, _, _ := strings.Cut(string(b), "\n")
		if got, err := parseReport(line); err == nil && got.line() != line {
			t.Fatalf("%q was read as %q", line, got.line())
		}
	})
}
