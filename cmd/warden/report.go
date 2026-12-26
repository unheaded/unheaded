// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"time"

	"unheaded/pkg/cmdline"
	"unheaded/pkg/crypto/mlsig"
	"unheaded/pkg/statefile"
)

// The daily report (ADR-116, wiki/Service-Warden.md "The daily report"): one
// small signed file a day that a job outside the house waits for. It is
// public, so it holds a version, a UTC day and a signature, and has no field
// anything else could travel in. The job needs no more. A file is two lines:
//
//	{"v":1,"day":"2026-12-25"}
//	<the ML-DSA-87 signature of the first line's bytes, in base64>
//
// With --counts, which its owner has to ask for, the first line also says how
// many signals were checked, and of those how many wait for a manual start and
// how many are missing or unreadable:
//
//	{"v":1,"day":"2026-12-25","checked":119,"waiting":7,"missing":1}
const (
	reportVersion = 1
	// reportContext keeps this signature apart from every other the project
	// makes: what a key signs for another purpose is no report.
	reportContext = "unheaded/warden/daily-report/v1"
	// maxReportFile bounds the file before anything of it is looked at. The
	// signature alone is 4627 bytes, 6172 in base64.
	maxReportFile = 8 << 10
	maxStatus     = 4 << 20

	defaultStatus      = "/var/lib/unheaded/warden/" + statusName
	defaultStatusAge   = 3 * time.Minute
	defaultReportSkew  = 5 * time.Minute
	defaultReportAge   = 26 * time.Hour
	defaultReportAhead = 5 * time.Minute
	// statusPoll is how often --wait looks again.
	statusPoll = 5 * time.Second
	dayLayout  = "2006-01-02"
)

// counts is what a report may say of a cycle. Checked is every signal that was
// looked at, 0 when nothing is known; Waiting those of them that a person has
// to start and has not; Missing those missing or not readable. Only the rest
// was seen present.
type counts struct{ Checked, Waiting, Missing int }

// report is what the file says. Numbers and a day, by design: a test fails
// when it gets a field that could hold a word (D12).
type report struct {
	V                         int
	Day                       time.Time // the start of a UTC day
	Counted                   bool      // whether it has the counts at all
	Checked, Waiting, Missing int
}

// line is the report as it is signed: one spelling and no other.
func (r report) line() string {
	s := fmt.Sprintf(`{"v":%d,"day":"%s"`, r.V, r.Day.Format(dayLayout))
	if r.Counted {
		s += fmt.Sprintf(`,"checked":%d,"waiting":%d,"missing":%d`, r.Checked, r.Waiting, r.Missing)
	}
	return s + "}"
}

func (r report) String() string {
	switch {
	case !r.Counted:
		return "no counts"
	case r.Checked == 0:
		return "0 signals checked: nothing is known"
	}
	return fmt.Sprintf("%d signals checked: %d seen present, %d waiting for a manual start, %d missing or unreadable",
		r.Checked, r.Checked-r.Waiting-r.Missing, r.Waiting, r.Missing)
}

var (
	reportShape    = regexp.MustCompile(`\A\{"v":([0-9]{1,3}),"day":"([0-9]{4}-[0-9]{2}-[0-9]{2})"(?:,"checked":([0-9]{1,6}),"waiting":([0-9]{1,6}),"missing":([0-9]{1,6}))?\}\z`)
	reportVersions = regexp.MustCompile(`\A\{"v":([0-9]{1,9})[,}]`)
)

// parseReport reads a signed line. It takes only what line() writes: no
// other field, order, spacing or spelling of a number.
func parseReport(line string) (report, error) {
	if m := reportVersions.FindStringSubmatch(line); m != nil && m[1] != strconv.Itoa(reportVersion) {
		return report{}, fmt.Errorf("it is of version %s; this verifier knows %d", m[1], reportVersion)
	}
	m := reportShape.FindStringSubmatch(line)
	if m == nil {
		return report{}, errors.New("what was signed is not a report")
	}
	day, err := time.Parse(dayLayout, m[2])
	if err != nil {
		return report{}, fmt.Errorf("%s is no day", m[2])
	}
	r := report{Day: day, Counted: m[3] != ""}
	for i, dst := range map[int]*int{1: &r.V, 3: &r.Checked, 4: &r.Waiting, 5: &r.Missing} {
		if m[i] == "" {
			continue
		}
		if *dst, err = strconv.Atoi(m[i]); err != nil {
			return report{}, errors.New("what was signed is not a report")
		}
	}
	if r.line() != line {
		return report{}, errors.New("what was signed is not a report as the warden writes it")
	}
	if r.Waiting+r.Missing > r.Checked {
		return report{}, errors.New("its counts do not add up")
	}
	return r, nil
}

// sealReport is the whole file.
func sealReport(r report, key *mlsig.PrivateKey) ([]byte, error) {
	line := r.line()
	sig, err := mlsig.Sign(key, mlsig.PurposeOther, []byte(line), reportContext)
	if err != nil {
		return nil, err
	}
	return []byte(line + "\n" + base64.StdEncoding.EncodeToString(sig) + "\n"), nil
}

// openReport takes a file from anybody: its size first, then the signature
// over the first line's exact bytes, and only then what the line says. It
// does not judge the day.
func openReport(raw []byte, pub *mlsig.PublicKey, now time.Time) (report, error) {
	if len(raw) > maxReportFile {
		return report{}, fmt.Errorf("it is larger than %d bytes", maxReportFile)
	}
	line, rest, _ := bytes.Cut(raw, []byte("\n"))
	text, end, ok := bytes.Cut(rest, []byte("\n"))
	if !ok || len(end) != 0 {
		return report{}, errors.New("it is not two lines, a report and its signature")
	}
	sig, err := base64.StdEncoding.Strict().DecodeString(string(text))
	// The decoder skips a carriage return; the encoder writes none.
	if err != nil || len(sig) == 0 || base64.StdEncoding.EncodeToString(sig) != string(text) {
		return report{}, errors.New("its second line is not a signature in base64")
	}
	if err := mlsig.Verify(pub, mlsig.PurposeOther, line, reportContext, sig, nil, now); err != nil {
		return report{}, err
	}
	return parseReport(string(line))
}

// reportClock is the time as the two commands see it.
type reportClock struct {
	now   func() time.Time
	sleep func(time.Duration)
}

var realClock = reportClock{now: time.Now, sleep: time.Sleep}

func runReport(args []string, stdout, stderr io.Writer) int {
	return makeReport(args, stdout, stderr, realClock)
}

func runOwnReport(args []string, stdout, stderr io.Writer) int {
	return ownReport(args, stdout, stderr, realClock)
}

func runVerifyReport(args []string, stdout, stderr io.Writer) int {
	return verifyReport(args, stdout, stderr, realClock)
}

func makeReport(args []string, stdout, stderr io.Writer, clock reportClock) int {
	flags := flag.NewFlagSet("warden report", flag.ContinueOnError)
	withCounts := flags.Bool("counts", false, "say in public how many signals were checked, how many wait for a manual start and how many are missing or unreadable (wiki/Service-Warden.md: what that tells a stranger)")
	status := flags.String("status", defaultStatus, "the warden's status file; read with --counts only, like the next three")
	keyFile := flags.String("key", "", "the report's own signing key, ML-DSA-87 (unheaded-keygen -algo mldsa87)")
	out := flags.String("out", "", "where the signed report goes. One that is there already for today is left as it is")
	maxAge := flags.Duration("max-status-age", defaultStatusAge, "a status file older than this says nothing about today")
	wait := flags.Duration("wait", 0, "how long to wait for a status file that is young enough (after a boot the warden needs a cycle)")
	skew := flags.Duration("clock-skew", defaultReportSkew, "how far ahead of this host's clock the status file's time may be")
	s := cmdline.Spec{
		Name:     "warden report",
		Purpose:  "Write today's signed report: a version, a UTC day and a signature, and with --counts three numbers. Nothing else, because it is public.",
		Examples: []string{"warden report --key /run/credentials/unheaded-daily-report.service/report-key --out /var/lib/unheaded/daily-report/report.txt"},
		Details:  "With --counts, a status file that is missing, old or not whole gives 0 signals checked and exit code 0: the report still proves that this host is alive.\nExit codes: 0 done, 1 no report could be signed or written, 2 usage.",
	}
	if code, exit := cmdline.ParseSet(flags, s, args, stdout, stderr); exit {
		return code
	}
	switch {
	case *keyFile == "":
		return cmdline.ReportUsageError(stderr, s, "--key is needed")
	case *out == "":
		return cmdline.ReportUsageError(stderr, s, "--out is needed")
	case *maxAge <= 0:
		return cmdline.ReportUsageError(stderr, s, "--max-status-age: %s is not above zero", *maxAge)
	case *wait < 0 || *skew < 0:
		return cmdline.ReportUsageError(stderr, s, "--wait and --clock-skew cannot be below zero")
	}
	fail := func(err error) int {
		_, _ = fmt.Fprintln(stderr, "warden: no report:", err)
		return 1
	}
	key, err := mlsig.LoadPrivateKeyFile(*keyFile)
	if err != nil {
		return fail(err)
	}
	if key.Set() != mlsig.MLDSA87 {
		return fail(errNotMLDSA87)
	}

	have, err := signedBefore(*out, key.Public(), clock.now())
	if err != nil {
		return fail(err)
	}
	if have != nil {
		_, _ = fmt.Fprintf(stdout, "report of %s is signed already and stays: %s\n", have.Day.Format(dayLayout), have)
		return 0
	}

	r := report{V: reportVersion, Counted: *withCounts}
	if r.Counted {
		c, err := readStatus(*status, clock.now(), *maxAge, *skew)
		for end := clock.now().Add(*wait); err != nil && clock.now().Before(end); {
			clock.sleep(statusPoll)
			c, err = readStatus(*status, clock.now(), *maxAge, *skew)
		}
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "warden: the report says 0 signals checked, nothing is known: %s: %v\n", *status, err)
			c = counts{}
		}
		r.Checked, r.Waiting, r.Missing = c.Checked, c.Waiting, c.Missing
	}
	r.Day = utcDay(clock.now()) // after the wait, which may cross midnight
	// What cannot be read back is not sent: a count past the format's bounds
	// would be refused by every verifier.
	if _, err := parseReport(r.line()); err != nil {
		return fail(err)
	}
	raw, err := sealReport(r, key)
	if err != nil {
		return fail(err)
	}
	if err := statefile.WriteFile(*out, raw, 0o600); err != nil {
		return fail(err)
	}
	_, _ = fmt.Fprintf(stdout, "report of %s signed: %s\n", r.Day.Format(dayLayout), r)
	return 0
}

var errNotMLDSA87 = errors.New("the key is not an ML-DSA-87 key, and a report is signed with no other")

func utcDay(t time.Time) time.Time { return t.UTC().Truncate(24 * time.Hour) }

// signedBefore looks at what an earlier run left. Today's report stays the
// day's only one: two that differ would let whoever carries them choose. A
// report of a day to come has two readings: the clock is behind now, or it was
// ahead when that was signed, and then it may be public already and would hold
// on that day. A person has to look, at the clock first. What is no report of
// this key is written over.
func signedBefore(path string, pub *mlsig.PublicKey, now time.Time) (*report, error) {
	raw, _, err := readCapped(filepath.Dir(path), filepath.Base(path), maxReportFile)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errTooLarge) || errors.Is(err, errNotRegular) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r, err := openReport(raw, pub, now)
	if err != nil {
		return nil, nil //nolint:nilerr // torn, or signed by the key before this one: not today's report
	}
	switch today := utcDay(now); {
	case r.Day.After(today):
		return nil, fmt.Errorf("%s holds a report of %s, and this clock says %s. Either the clock is behind now: check it first, and nothing else needs doing. Or it was ahead when that was signed: whoever has that report can show it on its day, so make a new report key, then delete the file", path, r.Day.Format(dayLayout), today.Format(dayLayout))
	case r.Day.Equal(today):
		return &r, nil
	}
	return nil, nil
}

// readStatus is the one reader of the warden's status file here. It takes
// fields it does not know, and is strict about the ones it uses: when the
// cycle ended, the counts, and each row's state, which must agree. An error
// says that nothing is known, never that nothing is missing.
func readStatus(path string, now time.Time, maxAge, skew time.Duration) (c counts, err error) {
	raw, _, err := readCapped(filepath.Dir(path), filepath.Base(path), maxStatus)
	if err != nil {
		return counts{}, fmt.Errorf("it cannot be read: %w", err)
	}
	var s struct {
		Ended  int64          `json:"ended"`
		Counts map[string]int `json:"counts"`
		Rows   []struct {
			State string `json:"state"`
		} `json:"rows"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return counts{}, errors.New("it is not whole, or not the warden's")
	}
	ended := time.Unix(s.Ended, 0)
	switch {
	case s.Ended <= 0:
		return counts{}, errors.New("it does not say when its cycle ended")
	case ended.After(now.Add(skew)):
		return counts{}, errors.New("it is from a time to come")
	case now.Sub(ended) > maxAge:
		return counts{}, fmt.Errorf("it is %s old, more than %s", now.Sub(ended).Truncate(time.Second), maxAge)
	}
	found := map[string]int{}
	for _, r := range s.Rows {
		if !slices.Contains(states, r.State) {
			return counts{}, errors.New("a row has a state that is none of the warden's")
		}
		found[r.State]++
	}
	for _, st := range states {
		if s.Counts[st] != found[st] {
			return counts{}, errors.New("its counts and its rows do not agree")
		}
		if judged(st) {
			c.Checked += found[st]
		}
	}
	if c.Checked == 0 {
		return counts{}, errors.New("its cycle checked nothing")
	}
	c.Waiting, c.Missing = found[stateManual], found[stateMissing]+found[stateUnknown]
	return c, nil
}

// ownReport says whether a file is a report that this key signed, whatever its
// day: what daily-report.sh asks about a branch it does not remember writing,
// before it puts another commit in its place. It judges no day, so it is no
// verifier for anybody else.
func ownReport(args []string, stdout, stderr io.Writer, clock reportClock) int {
	flags := flag.NewFlagSet("warden own-report", flag.ContinueOnError)
	keyFile := flags.String("key", "", "the report's signing key")
	s := cmdline.Spec{
		Name:     "warden own-report",
		Purpose:  "Say whether a file is a daily report that this key signed, of whatever day.",
		Operands: "FILE", MinArgs: 1, MaxArgs: 1,
		Examples: []string{"warden own-report --key /run/credentials/unheaded-daily-report.service/report-key report.txt"},
		Details:  "Exit codes: 0 it is, 1 it is not (the reason is said), 2 usage. verify-report is what judges the day.",
	}
	if code, exit := cmdline.ParseSet(flags, s, args, stdout, stderr); exit {
		return code
	}
	if *keyFile == "" {
		return cmdline.ReportUsageError(stderr, s, "--key is needed")
	}
	key, err := mlsig.LoadPrivateKeyFile(*keyFile)
	if err == nil {
		var raw []byte
		if raw, _, err = readCapped(filepath.Dir(flags.Arg(0)), filepath.Base(flags.Arg(0)), maxReportFile); err == nil {
			var r report
			if r, err = openReport(raw, key.Public(), clock.now()); err == nil {
				_, _ = fmt.Fprintf(stdout, "a report of this key, of %s\n", r.Day.Format(dayLayout))
				return 0
			}
		}
	}
	_, _ = fmt.Fprintln(stderr, "warden: not a report of this key:", err)
	return 1
}

func verifyReport(args []string, stdout, stderr io.Writer, clock reportClock) int {
	flags := flag.NewFlagSet("warden verify-report", flag.ContinueOnError)
	pubFile := flags.String("pub", "", "the public half of the report's key")
	maxAge := flags.Duration("max-age", defaultReportAge, "how long after the start of its UTC day a report still holds")
	maxAhead := flags.Duration("max-ahead", defaultReportAhead, "how long before the start of its day a report is taken, for two clocks that differ; a day at most")
	seen := flags.String("seen", "", "the last report that was taken: another one for its day, or one of a day before it, is refused")
	s := cmdline.Spec{
		Name:     "warden verify-report",
		Purpose:  "Hold a daily report against the key that must have signed it and against the clock.",
		Operands: "FILE", MinArgs: 1, MaxArgs: 1,
		Examples: []string{"warden verify-report --pub daily-report.pub --max-age 26h report.txt"},
		Details:  "Exit codes: 0 the report holds, 1 it does not (the reason is said), 2 usage. No key is never 0.",
	}
	if code, exit := cmdline.ParseSet(flags, s, args, stdout, stderr); exit {
		return code
	}
	switch {
	case *pubFile == "":
		return cmdline.ReportUsageError(stderr, s, "--pub is needed")
	case *maxAge <= 0:
		return cmdline.ReportUsageError(stderr, s, "--max-age: %s is not above zero", *maxAge)
	case *maxAhead < 0 || *maxAhead > 24*time.Hour:
		return cmdline.ReportUsageError(stderr, s, "--max-ahead: %s is not zero to a day", *maxAhead)
	}
	refuse := func(format string, a ...any) int {
		_, _ = fmt.Fprintf(stderr, "warden: refused: "+format+"\n", a...)
		return 1
	}
	pub, err := mlsig.LoadPublicKeyFile(*pubFile)
	if err != nil {
		return refuse("no public key to hold it against: %v", err)
	}
	if pub.Set() != mlsig.MLDSA87 {
		return refuse("%v", errNotMLDSA87)
	}
	now := clock.now()
	open := func(path string) (report, error) {
		raw, _, err := readCapped(filepath.Dir(path), filepath.Base(path), maxReportFile)
		if err != nil {
			return report{}, fmt.Errorf("it cannot be read: %w", err)
		}
		return openReport(raw, pub, now)
	}
	r, err := open(flags.Arg(0))
	if err != nil {
		return refuse("%v", err)
	}
	day := r.Day.Format(dayLayout)
	// The age counts from the start of the day: from its end, yesterday's
	// report would hold for all of today, and a day without one would show a
	// day late.
	if age := now.Sub(r.Day); age > *maxAge {
		return refuse("the report of %s is %s old, more than %s: no newer one has come", day, age.Truncate(time.Second), *maxAge)
	} else if age < -*maxAhead {
		return refuse("the report is of %s, a day that has not come yet", day)
	}
	if *seen != "" {
		last, err := open(*seen)
		switch {
		case err != nil:
			return refuse("the report seen last does not hold itself: %v", err)
		case last.Day.After(r.Day):
			return refuse("the report of %s is older than the one of %s seen before it", day, last.Day.Format(dayLayout))
		case last.Day.Equal(r.Day) && last != r:
			return refuse("this is a second report for %s, and it says something else", day)
		}
	}
	_, _ = fmt.Fprintf(stdout, "report of %s holds: %s\n", day, r)
	return 0
}
