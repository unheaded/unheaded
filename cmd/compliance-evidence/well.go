// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"unheaded/pkg/compliance/well"
	"unheaded/pkg/database"
)

// `compliance-evidence well sync [-dry-run]` (ADR-099 amended, COMPLIANCE-
// WELL step 46): mirror the repo's fixes, controls and frameworks into The
// Well and seed profiles, bindings and findings it does not have yet. It
// writes, so it needs The Well and fails loudly without it (no fallback):
//
//	WELL_CONFIG_USER=config_admin WELL_CONFIG_PASSWORD=... \
//	WELL_OPS_USER=ops_writer WELL_OPS_PASSWORD=... \
//	go run ./cmd/compliance-evidence well sync -dry-run

const wellUsage = "usage: compliance-evidence well sync [-dry-run] [-repo-dir .]\n" +
	"       compliance-evidence well findings -reason TEXT [-dry-run] [-key KEY]... [-repo-dir .]"

func runWell(args []string, stdout io.Writer) error {
	if len(args) > 0 && args[0] == "findings" {
		return runWellFindings(args[1:], stdout)
	}
	if len(args) == 0 || args[0] != "sync" {
		return errors.New(wellUsage)
	}
	fl := flag.NewFlagSet("well sync", flag.ContinueOnError)
	repoDir := fl.String("repo-dir", ".", "repository root")
	dry := fl.Bool("dry-run", false, "report what would change; write nothing")
	if err := fl.Parse(args[1:]); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cfg, err := database.Connect(ctx, jobLimit(well.ConfigFromEnv()))
	if err != nil {
		return fmt.Errorf("unheaded_config (needs WELL_CONFIG_USER=config_admin and WELL_CONFIG_PASSWORD): %w", err)
	}
	defer cfg.Close()
	ops, err := database.Connect(ctx, jobLimit(well.OpsConfigFromEnv()))
	if err != nil {
		return fmt.Errorf("unheaded_ops (needs WELL_OPS_USER=ops_writer and WELL_OPS_PASSWORD): %w", err)
	}
	defer ops.Close()
	rep, err := well.Sync(ctx, *repoDir, cfg, ops, operator(), *dry)
	if err != nil {
		return err
	}
	_, err = io.WriteString(stdout, renderSync(rep, *dry))
	return err
}

// operator is who runs the command: the sudo caller if any, else the user.
func operator() string {
	for _, k := range []string{"SUDO_USER", "USER"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return "unknown"
}

func renderSync(r *well.SyncReport, dry bool) string {
	var b strings.Builder
	verb := "synced"
	if dry {
		verb = "dry run (nothing written)"
	}
	fmt.Fprintf(&b, "well sync: %s\n", verb)
	tables := map[string]bool{}
	for _, m := range []map[string]int{r.Created, r.Updated, r.Same} {
		for t := range m {
			tables[t] = true
		}
	}
	names := make([]string, 0, len(tables))
	for t := range tables {
		names = append(names, t)
	}
	sort.Strings(names)
	for _, t := range names {
		fmt.Fprintf(&b, "  %-28s %4d new %4d updated %4d no change\n", t, r.Created[t], r.Updated[t], r.Same[t])
	}
	for _, d := range r.Diverged {
		fmt.Fprintf(&b, "  diverged (The Well differs from the YAML; left as is): %s\n", d)
	}
	for _, o := range r.Orphaned {
		fmt.Fprintf(&b, "  orphaned (in The Well, gone from the repo; not deleted): %s\n", o)
	}
	return b.String()
}

// keyList collects a repeated -key flag.
type keyList []string

func (k *keyList) String() string     { return strings.Join(*k, ",") }
func (k *keyList) Set(v string) error { *k = append(*k, v); return nil }

// `compliance-evidence well findings -reason TEXT [-dry-run] [-key KEY]...`:
// carry the repository register's triage to The Well for the entries whose
// row there differs (well.AdoptFindings). `well sync` never overwrites a
// finding; this does, on purpose, with a reason the table's trigger keeps.
// It needs only the unheaded_ops login:
//
//	WELL_OPS_USER=ops_writer WELL_OPS_PASSWORD=... \
//	go run ./cmd/compliance-evidence well findings -dry-run -reason "acceptances renewed 2026-12-22"
func runWellFindings(args []string, stdout io.Writer) error {
	fl := flag.NewFlagSet("well findings", flag.ContinueOnError)
	repoDir := fl.String("repo-dir", ".", "repository root")
	dry := fl.Bool("dry-run", false, "report what would change; write nothing")
	reason := fl.String("reason", "", "why the register's triage replaces The Well's (kept with each changed row)")
	var keys keyList
	fl.Var(&keys, "key", "only this finding (a source or FND-NNN); repeat for more; default every entry that differs")
	if err := fl.Parse(args); err != nil {
		return err
	}
	if fl.NArg() > 0 {
		return errors.New(wellUsage)
	}
	if strings.TrimSpace(*reason) == "" {
		return errors.New("well findings: -reason is required: it is kept with every row it changes")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	ops, err := database.Connect(ctx, jobLimit(well.OpsConfigFromEnv()))
	if err != nil {
		return fmt.Errorf("unheaded_ops (needs WELL_OPS_USER=ops_writer and WELL_OPS_PASSWORD): %w", err)
	}
	defer ops.Close()
	rep, err := well.AdoptFindings(ctx, *repoDir, ops, operator(), *reason, keys, *dry)
	if rep != nil {
		if _, werr := io.WriteString(stdout, renderAdopt(rep, *dry, err != nil)); werr != nil && err == nil {
			err = werr
		}
	}
	return err
}

// renderAdopt prints a report. stopped says the run ended at an error: the
// counts then cover only the entries reached before it.
func renderAdopt(r *well.AdoptReport, dry, stopped bool) string {
	var b strings.Builder
	verb := "written"
	switch {
	case dry && stopped:
		verb = "dry run (nothing written), stopped at an error: the entries below are the ones reached before it"
	case dry:
		verb = "dry run (nothing written)"
	case stopped:
		verb = "stopped at an error: the rows below were written before it, the rest were not"
	}
	fmt.Fprintf(&b, "well findings: %s\n  %d differ, %d the same, %d not in The Well (well sync seeds those)\n", verb, len(r.Changed), r.Same, len(r.Absent))
	for _, c := range r.Changed {
		fmt.Fprintf(&b, "  changed: %s (%s)\n", c.Key, strings.Join(c.Fields, ", "))
	}
	for _, k := range r.Absent {
		fmt.Fprintf(&b, "  absent: %s\n", k)
	}
	return b.String()
}

// jobLimit is a Config for this command, whose syncs may take two minutes: a
// server that goes silent is given up after three.
func jobLimit(c database.Config) database.Config {
	c.IOTimeout = 3 * time.Minute
	return c
}
