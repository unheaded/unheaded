// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Command chronicle reads the repository and writes the record behind the
// dashboard's map page: one JSON file. It only reads the repository, runs
// nothing from it, and opens no network connection.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"unheaded/cmd/chronicle/internal/content"
	"unheaded/cmd/chronicle/internal/record"
	"unheaded/cmd/chronicle/internal/source"
	"unheaded/pkg/cmdline"
	"unheaded/pkg/statefile"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, time.Now())) }

func run(args []string, stdout, stderr io.Writer, now time.Time) int {
	fs := flag.NewFlagSet("chronicle", flag.ContinueOnError)
	repo := fs.String("repo", ".", "the repository `DIR` to read")
	ref := fs.String("ref", "HEAD", "the commit or branch to read")
	words := fs.String("content", "", "the hand-written `FILE`: milestones, places, words (required)")
	evidence := fs.String("evidence", "", "the compliance evidence `FILE`; without it the record says that it was not read")
	out := fs.String("out", "", "write the record to `FILE`")
	check := fs.Bool("check", false, "write nothing; list where the record disagrees with itself, and exit 1 if it does")
	spec := cmdline.Spec{
		Name:    "chronicle",
		Purpose: "Write the record behind the dashboard's map page from the repository's last commit.",
		Examples: []string{
			"chronicle -repo . -ref develop -content ~/.config/unheaded/chronicle.json -out var/map/record.json",
			"chronicle -repo . -content ~/.config/unheaded/chronicle.json -check",
		},
	}
	if code, done := cmdline.ParseSet(fs, spec, args, stdout, stderr); done {
		return code
	}
	fail := func(err error) int { fmt.Fprintln(stderr, "chronicle:", err); return 2 }
	if *words == "" || (*out == "") == !*check {
		return fail(errors.New("give -content, and either -out or -check"))
	}
	raw, err := source.ReadAll(*words)
	if err != nil {
		return fail(err)
	}
	c, err := content.Load(raw)
	if err != nil {
		return fail(err)
	}
	var ev *source.Evidence
	var evErr error
	if *evidence != "" {
		ev, evErr = source.ReadEvidence(*evidence)
	}
	r, err := record.Build(source.Git{Dir: *repo}, *ref, c, ev, now)
	if err != nil {
		return fail(err)
	}
	if evErr != nil {
		r.Problems = append(r.Problems, "evidence: "+evErr.Error())
	}
	if *check {
		for _, m := range r.Mirror {
			fmt.Fprintf(stdout, "%s\n  declared: %s\n  found:    %s\n", m.Subject, m.Declared, m.Found)
		}
		for _, p := range r.Problems {
			fmt.Fprintln(stdout, "not verified:", p)
		}
		fmt.Fprintf(stdout, "%d disagreements, %d not verified, at %.9s\n", len(r.Mirror), len(r.Problems), r.Commit)
		if len(r.Mirror)+len(r.Problems) > 0 {
			return 1
		}
		return 0
	}
	for _, p := range r.Problems {
		fmt.Fprintln(stderr, "not verified:", p)
	}
	b, err := json.Marshal(r)
	if err == nil {
		err = statefile.WriteFile(*out, append(b, '\n'), 0o644) // the dashboard reads it under its own account
	}
	if err != nil {
		return fail(err)
	}
	fmt.Fprintf(stdout, "%s: %.9s, %d plans, %d findings not resolved, %d disagreements\n", *out, r.Commit, len(r.AllPlans), len(r.Register), len(r.Mirror))
	return 0
}
