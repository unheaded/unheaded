// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// unheaded-remediate applies fixes from the remediation model (ADR-099). It
// replaced scripts/host/remediate.sh on parity (S-WELL-SPRING Step 270):
// TestExecutorMatchesRetiredScript holds it to what the script wrote.
//
//	unheaded-remediate list
//	unheaded-remediate check <fix>         # is the fix in place? exit 0 yes, 3 no (no root needed for most fixes)
//	unheaded-remediate plan  <fix>         # what would change (no root needed)
//	unheaded-remediate apply <fix>         # as root, after Stevie's yes for this fix on this host
//	unheaded-remediate undo  <backup-dir>  # restore what one apply changed
//	unheaded-remediate -record-existing <fix> [-applied-by "remediate.sh (2026-10-01)"]
//	                                       # journal a fix applied before the journal existed; changes nothing
//	unheaded-remediate -snapshot east.snapshot.json apply <fix>  # only fixes the sealed snapshot carries
//
// The model file is read only if root owns it and it and its directory are
// not group- or world-writable (ssh StrictModes): a fix runs as root, so
// whoever can edit the model must already be root. Every apply, undo and
// recorded fix is journaled in <state>/journal.jsonl.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"unheaded/pkg/cmdline"
	"unheaded/pkg/compliance/executor"
	"unheaded/pkg/compliance/remediation"
	"unheaded/pkg/compliance/snapshot"
	"unheaded/pkg/gungnir"
	_ "unheaded/pkg/tls/aes256" // AES-256 first on TLS 1.3 (ADR-159)
)

const maxModelBytes = 256 << 10

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("unheaded-remediate", flag.ContinueOnError)
	spec := cmdline.Spec{
		Name:     "unheaded-remediate",
		Purpose:  "Remediation as code (ADR-099): list, check, plan, apply and undo fixes from the model or a sealed snapshot.",
		Operands: "list | check <fix> | plan <fix> | apply <fix> | undo <backup-dir>",
		MaxArgs:  cmdline.Unlimited,
	}
	if len(args) == 1 && cmdline.IsVersionArg(args[0]) {
		cmdline.PrintVersion(stdout, spec)
		return 0
	}
	modelPath := fl.String("model", "/usr/share/unheaded/remediation/fixes.yaml", "fix model (root-owned when run as root)")
	host := fl.String("host", "", "host the content is for (default: short hostname)")
	root := fl.String("root", "", "filesystem root (tests)")
	state := fl.String("state", "/var/lib/unheaded/remediate", "backups and journal")
	commit := fl.String("model-commit", "", "git commit of the model, recorded in the journal")
	snapPath := fl.String("snapshot", "", "sealed snapshot to act on instead of -model (only its fixes can be applied)")
	pubPath := fl.String("pubkey", "/etc/unheaded/compliance/snapshot.pub", "ML-DSA-65 public key that must have sealed the snapshot")
	recordExisting := fl.String("record-existing", "", "journal this fix as applied before the journal existed, if check finds it in place; changes nothing on the host")
	appliedBy := fl.String("applied-by", "remediate.sh (2026-10-01)", "with -record-existing: what applied the fix, and when")
	if code, exit := cmdline.ParseSet(fl, spec, args, stdout, stderr); exit {
		return code
	}
	rest := fl.Args()
	usage := func() int {
		fmt.Fprintln(stderr, "usage: unheaded-remediate [flags] list | check <fix> | plan <fix> | apply <fix> | undo <backup-dir> | -record-existing <fix>")
		fmt.Fprintln(stderr, "Try 'unheaded-remediate --help' for more information.")
		return 2
	}
	if *recordExisting != "" {
		if len(rest) != 0 {
			return usage()
		}
		rest = []string{"record-existing", *recordExisting}
	}
	if len(rest) == 0 {
		return usage()
	}
	fail := func(err error) int {
		fmt.Fprintln(stderr, "unheaded-remediate:", err)
		return 1
	}
	allowNonRoot := os.Getenv("UNHEADED_REMEDIATE_ALLOW_NONROOT") == "1"

	trustedUID := 0
	if allowNonRoot {
		trustedUID = os.Geteuid()
	}
	writes := rest[0] == "apply" || rest[0] == "undo" || rest[0] == "record-existing"
	h := *host
	if h == "" {
		hn, err := os.Hostname()
		if err != nil {
			return fail(err)
		}
		h, _, _ = strings.Cut(hn, ".")
	}
	var m *remediation.Model
	var err error
	if *snapPath != "" {
		// A sealed snapshot: only the fixes it carries exist for this run.
		for _, p := range []string{*snapPath, *pubPath} {
			if writes || os.Geteuid() == 0 {
				if err := checkTrust(p, trustedUID); err != nil {
					return fail(fmt.Errorf("refusing %s: %w", p, err))
				}
			}
		}
		m, err = loadSnapshot(*snapPath, *pubPath, h)
		if err != nil {
			return fail(err)
		}
	} else {
		if writes || os.Geteuid() == 0 {
			if err := checkTrust(*modelPath, trustedUID); err != nil {
				return fail(fmt.Errorf("refusing the model: %w", err))
			}
		}
		if m, err = loadModel(*modelPath); err != nil {
			return fail(err)
		}
	}
	if rest[0] == "list" {
		for _, f := range m.Fixes {
			fmt.Fprintf(stdout, "%-16s %-6s %s\n", f.ID, f.Risk, f.Title)
		}
		return 0
	}
	if len(rest) != 2 {
		return usage()
	}
	x, err := executor.New(ctx, executor.Options{Root: *root, State: *state, Host: h, Operator: operator(),
		ModelCommit: *commit, AllowNonRoot: allowNonRoot, Cmd: executor.CommandsFromEnv(), Out: stdout})
	if err != nil {
		return fail(err)
	}
	switch rest[0] {
	case "undo":
		if err := x.UndoDir(ctx, rest[1]); err != nil {
			return fail(err)
		}
		fmt.Fprintln(stdout, "undone:", rest[1])
		return 0
	case "plan", "apply", "check", "record-existing":
		var fix *remediation.Fix
		for i := range m.Fixes {
			if m.Fixes[i].ID == rest[1] {
				fix = &m.Fixes[i]
			}
		}
		if fix == nil {
			return fail(fmt.Errorf("unknown fix %q (see: unheaded-remediate list)", rest[1]))
		}
		switch rest[0] {
		case "plan":
			if err := x.Plan(ctx, *fix); err != nil {
				return fail(err)
			}
		case "check":
			devs, err := x.Check(ctx, *fix)
			if err != nil {
				return fail(err)
			}
			if len(devs) > 0 {
				fmt.Fprintf(stdout, "%s on %s: not in place\n  %s\n", fix.ID, h, strings.Join(devs, "\n  "))
				return exitDeviates
			}
			fmt.Fprintf(stdout, "%s on %s: in place\n", fix.ID, h)
		case "record-existing":
			if err := x.RecordExisting(ctx, *fix, *appliedBy); err != nil {
				return fail(err)
			}
		default:
			if _, err := x.Apply(ctx, *fix); err != nil {
				return fail(err)
			}
		}
		return 0
	}
	return usage()
}

// exitDeviates is check's answer "not in place", apart from 1 (an error).
const exitDeviates = 3

// loadSnapshot opens a sealed snapshot for host; its fixes are the model.
func loadSnapshot(path, pubPath, host string) (*remediation.Model, error) {
	pub, err := gungnir.LoadPublicKeyFile(pubPath)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path) // #nosec G304 -- operator-named snapshot, trust-checked before any write
	if err != nil {
		return nil, err
	}
	snap, err := snapshot.Open(raw, pub, host)
	if err != nil {
		return nil, err
	}
	return snap.Model(), nil
}

func operator() string {
	for _, k := range []string{"SUDO_USER", "USER"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return "unknown"
}

func loadModel(path string) (*remediation.Model, error) {
	f, err := os.Open(path) // #nosec G304 -- operator-supplied model path, trust-checked before any write
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxModelBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxModelBytes {
		return nil, fmt.Errorf("%s: larger than %d bytes", path, maxModelBytes)
	}
	return remediation.Parse(b)
}

// checkTrust refuses a model anyone but uid could have written: a regular
// file (not a symlink) owned by uid, not group or world writable, in a
// directory with the same properties (as unheaded-baseline's baseline).
func checkTrust(path string, uid int) error {
	for i, p := range []string{path, filepath.Dir(path)} {
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if i == 0 && !fi.Mode().IsRegular() {
			return fmt.Errorf("%s: not a regular file", p)
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok {
			return errors.New(p + ": cannot read owner")
		}
		if int(st.Uid) != uid {
			return fmt.Errorf("%s: owned by uid %d, want %d", p, st.Uid, uid)
		}
		if fi.Mode().Perm()&0o022 != 0 {
			return fmt.Errorf("%s: writable by group or others (%v)", p, fi.Mode().Perm())
		}
	}
	return nil
}
