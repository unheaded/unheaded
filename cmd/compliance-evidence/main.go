// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// compliance-evidence collects evidence for every source the compliance
// catalog references (GitHub Actions job conclusions, commit signatures,
// gate scripts), merges it into the evidence file, and prints each
// framework's figures with their denominators (ADR-097).
//
//	go run ./cmd/compliance-evidence                # from the repo root
//	go run ./cmd/compliance-evidence -skip-gates    # GitHub + git only
//	go run ./cmd/compliance-evidence findings       # the findings register (ADR-098)
//	go run ./cmd/compliance-evidence findings -out var/compliance/findings.md
//	go run ./cmd/compliance-evidence findings -enforce-ready east  # could east be flipped to enforcing? (ADR-098 condition 3)
//	go run ./cmd/compliance-evidence baseline       # regenerate compliance/baseline/baseline.yaml
//	go run ./cmd/compliance-evidence ssp -out var/compliance/SSP.md  # system security plan (M-104), host only
//	go run ./cmd/compliance-evidence well sync -dry-run  # mirror/seed The Well (ADR-099 amended)
//	go run ./cmd/compliance-evidence profile set -host east -profile lab -reason "..." [-yes]
//	go run ./cmd/compliance-evidence profile export     # The Well -> YAML fallback
//	go run ./cmd/compliance-evidence ansible            # render deploy/ansible/compliance/
//	go run ./cmd/compliance-evidence snapshot -host east -key SEED -out east.snapshot.json
//	go run ./cmd/compliance-evidence wire --serve     # wire compliance plane, off by default (ADR-127)
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"unheaded/pkg/cmdline"
	"unheaded/pkg/compliance/crosswalk"
	"unheaded/pkg/compliance/crosswalk/collect"
	"unheaded/pkg/logger"
	"unheaded/pkg/statefile"
)

func main() {
	logger.MustStart("compliance-evidence")
	if len(os.Args) > 1 && os.Args[1] == "wire" {
		os.Exit(runWire(os.Args[2:], os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "findings" {
		if err := runFindings(os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "compliance-evidence findings:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "ssp" {
		if err := runSSP(os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "compliance-evidence ssp:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "snapshot" {
		if err := runSnapshot(os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "compliance-evidence snapshot:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "ansible" {
		if err := runAnsible(os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "compliance-evidence ansible:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "profile" {
		if err := runProfile(os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "compliance-evidence profile:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "well" {
		if err := runWell(os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "compliance-evidence well:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "baseline" {
		if err := runBaseline(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "compliance-evidence baseline:", err)
			os.Exit(1)
		}
		return
	}
	repoDir := flag.String("repo-dir", ".", "repository root (catalog, git, scripts/)")
	out := flag.String("out", "var/compliance/evidence.json", "evidence file to merge into")
	ghRepo := flag.String("github-repo", "unheaded/unheaded", "owner/name for GitHub Actions evidence")
	branch := flag.String("branch", "develop", "branch whose CI runs are evidence")
	keep := flag.Int("keep", 50, "records kept per source")
	skipGates := flag.Bool("skip-gates", false, "do not run gate scripts")
	cmdline.Parse(cmdline.Spec{
		Name:    "compliance-evidence",
		Purpose: "Collect compliance evidence (gates, CI runs, host facts) into the evidence file; subcommands render findings, SSPs, snapshots and Ansible.",
		Commands: []cmdline.Command{
			{Name: "findings", Purpose: "findings register from the catalog"},
			{Name: "ssp", Purpose: "system security plan"},
			{Name: "snapshot", Purpose: "sealed baseline snapshot"},
			{Name: "ansible", Purpose: "render Ansible from the catalog"},
			{Name: "profile", Purpose: "control profiles in the Well"},
			{Name: "well", Purpose: "sync the catalog into the Well; carry findings triage to it"},
			{Name: "baseline", Purpose: "host baseline"},
			{Name: "wire", Purpose: "wire compliance plane, off unless --serve (ADR-127)"},
		},
		Operands: "[COMMAND]",
		MaxArgs:  1,
	})
	if flag.NArg() > 0 {
		cmdline.UnknownCommand(cmdline.Spec{Name: "compliance-evidence"}, flag.Arg(0))
	}

	if err := run(*repoDir, *out, *ghRepo, *branch, *keep, *skipGates); err != nil {
		fmt.Fprintln(os.Stderr, "compliance-evidence:", err)
		os.Exit(1)
	}
}

func run(repoDir, out, ghRepo, branch string, keep int, skipGates bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	cat, err := crosswalk.LoadFS(os.DirFS(repoDir), "compliance/catalog/frameworks", "compliance/catalog/controls.yaml")
	if err != nil {
		return err
	}
	var sources []crosswalk.Source
	seen := map[string]bool{}
	for _, c := range cat.Controls {
		for _, s := range c.Evidence {
			if !seen[s.Key()] {
				seen[s.Key()] = true
				sources = append(sources, s.Source)
			}
		}
	}

	var fresh []crosswalk.Record
	gh := &collect.GitHubJobs{Repo: ghRepo, Branch: branch, Token: os.Getenv("GITHUB_TOKEN")}
	recs, err := gh.Collect(ctx, sources)
	if err != nil {
		fmt.Fprintln(os.Stderr, "github evidence unavailable:", err) // the controls stay NOT_ASSESSED
	}
	fresh = append(fresh, recs...)

	sig := &collect.GitSignatures{RepoDir: repoDir, Depth: 50}
	if recs, err = sig.Collect(ctx, sources); err != nil {
		return err
	}
	fresh = append(fresh, recs...)

	att := &collect.Attestations{RepoDir: repoDir}
	if recs, err = att.Collect(ctx, sources); err != nil {
		return err
	}
	fresh = append(fresh, recs...)

	// SLO error budgets from VictoriaMetrics ($VICTORIA_URL, default
	// localhost:8428). Down or unreachable: UH-SLO-01 stays NOT_ASSESSED.
	slo := &collect.SLO{}
	if recs, err = slo.Collect(ctx, sources); err != nil {
		fmt.Fprintln(os.Stderr, "slo evidence unavailable:", err)
	}
	fresh = append(fresh, recs...)

	sshd := &collect.HostSSHD{}
	if recs, err = sshd.Collect(ctx, sources); err != nil {
		return err
	}
	fresh = append(fresh, recs...)

	// planned_stop.probe_max from the alerting policy: how short a
	// planned-stop mark must be for alert-route to pass a link it covers.
	// Unreadable or out of bounds: no mark counts.
	probes := &collect.HostProbes{}
	if pol, err := fs.ReadFile(os.DirFS(repoDir), "observability/alerting/policy.yaml"); err != nil {
		fmt.Fprintln(os.Stderr, "planned-stop window unavailable, no mark counts:", err)
	} else if probes.Env.PlannedStopMax, err = collect.PlannedStopMax(pol); err != nil {
		fmt.Fprintln(os.Stderr, "planned-stop window unavailable, no mark counts:", err)
	}
	// The registry of expected signals, for expectations-present (ADR-116
	// R9); what that probe read is also recorded in The Well when a writer
	// is named (expectations.go).
	probes.Env.Expected = expectedSignals(repoDir, sources, os.Getenv, os.Stderr)
	if recs, err = probes.Collect(ctx, sources); err != nil {
		return err
	}
	fresh = append(fresh, recs...)
	recordExpectations(ctx, probes, os.Getenv, os.Stderr, openRecorder)

	// What runs, per first-party service (FND-037): state, auth setting and
	// an unauthenticated request. A host that cannot be read gives no
	// record, so its sources stay NOT_ASSESSED.
	services := &collect.HostServices{}
	if recs, err = services.Collect(ctx, sources); err != nil {
		return err
	}
	fresh = append(fresh, recs...)

	host := &collect.HostSysctl{}
	if recs, err = host.Collect(ctx, sources); err != nil {
		return err
	}
	fresh = append(fresh, recs...)

	if recs, err = collectJournals(ctx, repoDir, sources); err != nil {
		return err
	}
	fresh = append(fresh, recs...)

	// Last among the host collectors: it checks the agent against them.
	baseline, err := os.ReadFile(filepath.Join(repoDir, "compliance", "baseline", "baseline.yaml")) // #nosec G304 -- fixed path under the operator's repo dir
	if err != nil {
		return err
	}
	sum := sha256.Sum256(baseline)
	agent := &collect.HostAgent{Central: fresh, BaselineSHA256: hex.EncodeToString(sum[:])}
	if recs, err = agent.Collect(ctx, sources); err != nil {
		return err
	}
	fresh = append(fresh, recs...)

	if !skipGates {
		gates := &collect.GateScripts{RepoDir: repoDir, Timeout: 10 * time.Minute}
		if recs, err = gates.Collect(ctx, sources); err != nil {
			return err
		}
		fresh = append(fresh, recs...)
	}

	path := out
	if !filepath.IsAbs(path) {
		path = filepath.Join(repoDir, path)
	}
	var old []crosswalk.Record
	if f, err := os.Open(path); err == nil { // #nosec G304 -- operator-chosen evidence file from a flag of this local CLI
		old, err = crosswalk.ReadEvidence(f)
		err = errors.Join(err, f.Close())
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	merged := crosswalk.MergeRecords(old, fresh, keep)
	if err := writeAtomic(path, merged); err != nil {
		return err
	}
	fmt.Printf("%d new records, %d kept, written to %s\n\n", len(fresh), len(merged), path)

	s := crosswalk.Summarize(cat, merged, time.Now())
	for _, c := range cat.Controls {
		fmt.Printf("  %-12s %-13s %s\n", c.ID, s.Controls[c.ID], c.Title)
	}
	fmt.Println()
	for _, fw := range s.Frameworks {
		fmt.Printf("  %-18s %4d evidenced  %3d declared  %3d failing  %3d incomplete  %4d unmapped  of %4d\n", fw.ID,
			fw.Counts[crosswalk.ReqEvidenced], fw.Counts[crosswalk.ReqDeclared], fw.Counts[crosswalk.ReqFailing],
			fw.Counts[crosswalk.ReqIncomplete], fw.Counts[crosswalk.ReqUnmapped], fw.Total)
	}
	return nil
}

func writeAtomic(path string, recs []crosswalk.Record) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { // #nosec G301 -- evidence is not secret; the dashboard reads it
		return err
	}
	var b bytes.Buffer
	if err := crosswalk.WriteEvidence(&b, recs); err != nil {
		return err
	}
	return statefile.WriteFile(path, b.Bytes(), 0o644)
}

// runBaseline writes compliance/baseline/baseline.yaml from the catalog: the
// host-configuration checks the host agent runs (ADR-098).
func runBaseline(args []string) error {
	fl := flag.NewFlagSet("baseline", flag.ContinueOnError)
	repoDir := fl.String("repo-dir", ".", "repository root")
	if err := fl.Parse(args); err != nil {
		return err
	}
	cat, err := crosswalk.LoadFS(os.DirFS(*repoDir), "compliance/catalog/frameworks", "compliance/catalog/controls.yaml")
	if err != nil {
		return err
	}
	path := filepath.Join(*repoDir, "compliance", "baseline", "baseline.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { // #nosec G301 -- repo directory
		return err
	}
	b := collect.BaselineFromCatalog(cat)
	if err := os.WriteFile(path, b.Marshal(), 0o644); err != nil { // #nosec G306 -- repo file, shipped world-readable
		return err
	}
	fmt.Printf("%d host checks written to %s\n", len(b.Sources), path)
	return nil
}
