// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Command osv-poller keeps a local copy of OSV's advisories for the Kingdom's
// ecosystems (pkg/threatfeed/osvfeed): one conditional GET of each
// ecosystem's dump per run, every record validated, the set swapped in
// whole. A systemd timer runs it (unheaded-osv-poller.timer). It leaves the
// schedule series every timed job leaves, and the record counts, in the
// textfile directory Huginn forwards. Tyrin and vulnmatch read the copy;
// nothing about the Kingdom's dependencies is sent anywhere (Stevie,
// 2026-12-07, ask 31).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"unheaded/pkg/boundedfile"
	"unheaded/pkg/cmdline"
	"unheaded/pkg/threatfeed/feedhttp"
	"unheaded/pkg/threatfeed/osvfeed"
	_ "unheaded/pkg/tls/aes256" // AES-256 first on TLS 1.3 (ADR-159)
)

const schedule = "osv-poller"

var spec = cmdline.Spec{
	Name:    "osv-poller",
	Purpose: "Pull OSV's advisory dumps for the Kingdom's ecosystems into a local copy.",
	Examples: []string{
		"osv-poller --state-dir /var/lib/unheaded/threat-feeds/osv --textfile-dir /var/lib/unheaded/textfile",
		"osv-poller --ecosystems Go --state-dir /tmp/osv",
	},
	Details: "Environment: OSV_BASE_URL, OSV_ECOSYSTEMS, OSV_STATE_DIR, OSV_TEXTFILE_DIR, OSV_MAX_SHRINK_PERCENT stand for the flags.\n" +
		"A dump with far fewer records than are held is refused; when it is right, take it with one run at --max-shrink-percent 100.\n" +
		"Exit: 0 every ecosystem current, 1 one or more failed (the copy in place stays), 2 usage.",
}

type config struct {
	baseURL    string
	ecosystems []string
	stateDir   string
	textfile   string
	timeout    time.Duration
	maxShrink  int // percent; 0 is the package's default
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func parseFlags(args []string, stdout, stderr io.Writer) (config, error) {
	var c config
	fs := flag.NewFlagSet(spec.Name, flag.ContinueOnError)
	fs.StringVar(&c.baseURL, "base-url", envOr("OSV_BASE_URL", osvfeed.DefaultBaseURL), "OSV's bucket (https only)")
	ecos := fs.String("ecosystems", envOr("OSV_ECOSYSTEMS", strings.Join(osvfeed.DefaultEcosystems, ",")), "comma-separated OSV ecosystem names")
	fs.StringVar(&c.stateDir, "state-dir", envOr("OSV_STATE_DIR", "/var/lib/unheaded/threat-feeds/osv"), "where each ecosystem's records and state live")
	fs.StringVar(&c.textfile, "textfile-dir", os.Getenv("OSV_TEXTFILE_DIR"), "write osv_poller.prom here; empty writes none")
	fs.DurationVar(&c.timeout, "timeout", 10*time.Minute, "HTTP timeout per ecosystem")
	shrink := fs.String("max-shrink-percent", envOr("OSV_MAX_SHRINK_PERCENT", strconv.Itoa(osvfeed.DefaultMaxShrinkPercent)), "refuse a dump with more than this many percent fewer records than are held, 1..100; 100 takes any")
	if err := cmdline.ParseFlags(fs, spec, args, stdout, stderr); err != nil {
		return c, err
	}
	for _, e := range strings.Split(*ecos, ",") {
		if e = strings.TrimSpace(e); e != "" {
			c.ecosystems = append(c.ecosystems, e)
		}
	}
	if len(c.ecosystems) == 0 {
		return c, errors.New("--ecosystems: none named")
	}
	if c.timeout < time.Minute || c.timeout > time.Hour {
		return c, fmt.Errorf("--timeout %s outside 1m..1h", c.timeout)
	}
	n, err := strconv.Atoi(*shrink)
	if err != nil || n < 1 || n > 100 {
		return c, fmt.Errorf("--max-shrink-percent %q: not a whole number from 1 to 100", *shrink)
	}
	c.maxShrink = n
	if c.stateDir == "" {
		return c, errors.New("--state-dir is empty")
	}
	return c, nil
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, time.Now)) }

func run(args []string, stdout, stderr io.Writer, now func() time.Time) int {
	if len(args) == 1 && cmdline.IsVersionArg(args[0]) {
		cmdline.PrintVersion(stdout, spec)
		return 0
	}
	cfg, err := parseFlags(args, stdout, stderr)
	if err != nil {
		var ex *cmdline.ExitError
		if errors.As(err, &ex) {
			return ex.Code
		}
		return cmdline.ReportUsageError(stderr, spec, "%s", err)
	}
	return pullAll(cfg, stdout, stderr, now, false)
}

func pullAll(cfg config, stdout, stderr io.Writer, now func() time.Time, allowHTTP bool) int {
	_, client, err := feedhttp.NewClient(cfg.baseURL, cfg.timeout, allowHTTP)
	if err != nil {
		return cmdline.ReportUsageError(stderr, spec, "%s", err)
	}
	start := now()
	var results []ecoResult
	failed := false
	for _, eco := range cfg.ecosystems {
		ctx, cancel := context.WithTimeout(context.Background(), cfg.timeout)
		res, err := osvfeed.Pull(ctx, cfg.stateDir, eco, osvfeed.Options{BaseURL: cfg.baseURL, Client: client, Now: now, MaxShrinkPercent: cfg.maxShrink})
		cancel()
		r := ecoResult{eco: eco, ok: err == nil, shrunk: errors.Is(err, osvfeed.ErrShrunk)}
		if err != nil {
			failed = true
			fmt.Fprintf(stderr, "osv-poller: %s: %v\n", eco, err)
			if st, serr := osvfeed.ReadState(cfg.stateDir, eco); serr == nil {
				r.state = st
			}
		} else {
			r.state = res.State
			verb := "unchanged"
			if res.Changed {
				verb = "updated"
			}
			fmt.Fprintf(stdout, "osv-poller: %s %s: %d records (%d rejected)\n", eco, verb, res.State.Records, res.State.Rejected)
		}
		results = append(results, r)
	}
	code := 0
	if failed {
		code = 1
	}
	if cfg.textfile != "" {
		if err := writeTextfile(cfg.textfile, metricsText(start, code, results)); err != nil {
			fmt.Fprintf(stderr, "osv-poller: textfile: %v\n", err)
			code = 1
		}
	}
	return code
}

type ecoResult struct {
	eco    string
	ok     bool
	shrunk bool // refused for having far fewer records than are held
	state  osvfeed.State
}

var successLine = regexp.MustCompile(`^unheaded_schedule_last_success_timestamp_seconds\{schedule="osv-poller"\} (\d+)$`)

// metricsText is the three schedule series every timed job leaves (as
// scripts/monitoring/platform-schedule.sh writes them) and, per ecosystem,
// the records held and when they were last fetched.
func metricsText(at time.Time, code int, rs []ecoResult) string {
	var b strings.Builder
	sched := fmt.Sprintf("{schedule=%q}", schedule)
	fmt.Fprintln(&b, "# HELP unheaded_schedule_last_run_timestamp_seconds When the scheduled job last ran.")
	fmt.Fprintln(&b, "# TYPE unheaded_schedule_last_run_timestamp_seconds gauge")
	fmt.Fprintf(&b, "unheaded_schedule_last_run_timestamp_seconds%s %d\n", sched, at.Unix())
	fmt.Fprintln(&b, "# HELP unheaded_schedule_last_exit_code The scheduled job's last exit code.")
	fmt.Fprintln(&b, "# TYPE unheaded_schedule_last_exit_code gauge")
	fmt.Fprintf(&b, "unheaded_schedule_last_exit_code%s %d\n", sched, code)
	fmt.Fprintln(&b, "# HELP unheaded_schedule_last_success_timestamp_seconds When the scheduled job last succeeded.")
	fmt.Fprintln(&b, "# TYPE unheaded_schedule_last_success_timestamp_seconds gauge")
	fmt.Fprintf(&b, "unheaded_schedule_last_success_timestamp_seconds%s %d\n", sched, at.Unix())
	fmt.Fprintln(&b, "# HELP unheaded_osv_records OSV records held for the ecosystem.")
	fmt.Fprintln(&b, "# TYPE unheaded_osv_records gauge")
	for _, r := range rs {
		fmt.Fprintf(&b, "unheaded_osv_records{ecosystem=%q} %d\n", r.eco, r.state.Records)
	}
	fmt.Fprintln(&b, "# HELP unheaded_osv_fetched_timestamp_seconds When the ecosystem's dump in use was fetched.")
	fmt.Fprintln(&b, "# TYPE unheaded_osv_fetched_timestamp_seconds gauge")
	for _, r := range rs {
		if !r.state.FetchedAt.IsZero() {
			fmt.Fprintf(&b, "unheaded_osv_fetched_timestamp_seconds{ecosystem=%q} %d\n", r.eco, r.state.FetchedAt.Unix())
		}
	}
	fmt.Fprintln(&b, "# HELP unheaded_osv_pull_ok 1 when the ecosystem's last pull succeeded.")
	fmt.Fprintln(&b, "# TYPE unheaded_osv_pull_ok gauge")
	for _, r := range rs {
		ok := 0
		if r.ok {
			ok = 1
		}
		fmt.Fprintf(&b, "unheaded_osv_pull_ok{ecosystem=%q} %d\n", r.eco, ok)
	}
	fmt.Fprintln(&b, "# HELP unheaded_osv_shrunk_refused 1 when the ecosystem's last pull was refused for having far fewer records than are held.")
	fmt.Fprintln(&b, "# TYPE unheaded_osv_shrunk_refused gauge")
	for _, r := range rs {
		shrunk := 0
		if r.shrunk {
			shrunk = 1
		}
		fmt.Fprintf(&b, "unheaded_osv_shrunk_refused{ecosystem=%q} %d\n", r.eco, shrunk)
	}
	return b.String()
}

// writeTextfile replaces dir/osv_poller.prom. On a failed run the success
// time is the previous file's, or this run's when there is none, so a
// "not succeeding" alert counts from the install, not from 1970.
func writeTextfile(dir, text string) error {
	path := filepath.Join(dir, "osv_poller.prom")
	if strings.Contains(text, "unheaded_schedule_last_exit_code{schedule=\"osv-poller\"} 1") {
		// Only this account's own regular file: others write in there too, and
		// a pipe in its place would hold a plain read for ever.
		if old, info, err := boundedfile.Read(path, boundedfile.Options{Max: 1 << 20}); err == nil && boundedfile.Mine(info) {
			for _, l := range strings.Split(string(old), "\n") {
				if m := successLine.FindStringSubmatch(l); m != nil {
					if _, err := strconv.ParseInt(m[1], 10, 64); err == nil {
						text = replaceSuccess(text, m[1])
					}
				}
			}
		}
	}
	tmp, err := os.CreateTemp(dir, ".osv_poller.prom.")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.WriteString(text); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func replaceSuccess(text, ts string) string {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		if successLine.MatchString(l) {
			lines[i] = fmt.Sprintf("unheaded_schedule_last_success_timestamp_seconds{schedule=%q} %s", schedule, ts)
		}
	}
	return strings.Join(lines, "\n")
}
