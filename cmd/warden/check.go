// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"text/tabwriter"
	"time"

	"unheaded/pkg/cmdline"
	"unheaded/pkg/expectations"
)

func runCheck(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("warden check", flag.ContinueOnError)
	root := fs.String("root", ".", "the repository, for the runbook links and the include; empty: an installed copy, where neither is there")
	registry := fs.String("registry", os.Getenv("WARDEN_REGISTRY"), "the registry (env WARDEN_REGISTRY; default config/monitoring/expectations.yaml under --root)")
	sources := fs.String("log-sources", os.Getenv("WARDEN_LOG_SOURCES"), "the log sources, in place of the registry's include (env WARDEN_LOG_SOURCES)")
	host := fs.String("host", "", "count this host's rows only")
	artifacts := fs.Bool("artifacts", false, "print the artifact rows a line each for scripts/check-artifact-freshness.sh, and count nothing")
	s := cmdline.Spec{Name: "warden check", Purpose: "Read the registry of expected signals and count its rows by host and kind."}
	if code, exit := cmdline.ParseSet(fs, s, args, stdout, stderr); exit {
		return code
	}
	if *registry == "" {
		*registry = filepath.Join(*root, "config", "monitoring", "expectations.yaml")
	}
	f, err := expectations.Load(*registry, expectations.Options{Root: *root, LogSources: *sources})
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "warden:", err)
		if *artifacts {
			return exitNoRegistry // the gate tells "could not be read" from "does not hold"
		}
		return 1
	}
	if _, ok := f.Hosts[*host]; !ok && *host != "" {
		return cmdline.ReportUsageError(stderr, s, "host %q is not in the registry", *host)
	}
	if *artifacts {
		if *host != "" {
			return cmdline.ReportUsageError(stderr, s, "--artifacts takes no --host: the documents are the repository's")
		}
		return printArtifacts(stdout, stderr, f, *root)
	}
	printCounts(stdout, f, *host, time.Now())
	return 0
}

// printCounts writes one line a host and kind, one a host, and one for all.
func printCounts(w io.Writer, f *expectations.File, only string, now time.Time) {
	counts := f.Counts()
	hosts := make([]string, 0, len(counts))
	for h := range counts {
		if only == "" || h == only {
			hosts = append(hosts, h)
		}
	}
	sort.Strings(hosts)
	t := tabwriter.NewWriter(w, 0, 8, 2, ' ', 0)
	line := func(host, kind string, c expectations.Count) {
		_, _ = fmt.Fprintf(t, "%s\t%s\t%d\t%d\t%d\t%d\t%d\t%d\n", host, kind, c.Total(), c.Covered, c.Unwatched, c.Planned, c.Waived, c.Gap)
	}
	_, _ = fmt.Fprintln(t, "HOST\tKIND\tROWS\tCOVERED\tUNWATCHED\tPLANNED\tWAIVED\tGAP")
	var all expectations.Count
	for _, h := range hosts {
		var sum expectations.Count
		for _, k := range expectations.Kinds {
			if c, ok := counts[h][k]; ok {
				line(h, k, c)
				sum = sum.Add(c)
			}
		}
		line(h, "all", sum)
		all = all.Add(sum)
	}
	if only == "" {
		line("all", "all", all)
	}
	_ = t.Flush()
	_, _ = fmt.Fprintln(w, "Covered: something evaluates it today. Unwatched: expected, and nothing does yet. Planned, waived: the row's own status.")
	count := func(rows []expectations.Row) (n int) {
		for _, r := range rows {
			if only == "" || r.Host == only {
				n++
			}
		}
		return n
	}
	_, _ = fmt.Fprintf(w, "Started by hand, so named and not missing while stopped: %d\n", count(f.ByHand()))
	_, _ = fmt.Fprintf(w, "Expected, with the rule held back until what it reads is on the host: %d\n", count(f.RuleHeld()))
	_, _ = fmt.Fprintf(w, "Log sources known not to arrive for longer than %s: %d\n", f.Defaults.GapMaxAge, count(f.OldGaps(now)))
	_, _ = fmt.Fprintf(w, "Planned, waived or held back for longer than %s, to be looked at again: %d\n", f.Defaults.ReviewAfter, count(f.ToReview(now)))
	// Named, not only counted: nobody can look again at a number.
	for _, r := range f.ToReview(now) {
		if only != "" && r.Host != only {
			continue
		}
		what, day, why := r.State(), r.Since, r.Reason()
		if r.RuleHeld != "" {
			what, day, why = "rule held back", r.RuleHeldSince, r.RuleHeld
		}
		_, _ = fmt.Fprintf(w, "  %s  %s since %s: %s\n", r.Signal, what, day, why)
	}
}
