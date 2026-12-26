// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"unheaded/cmd/unheaded-cli/output"
	"unheaded/pkg/audit/chain"
	"unheaded/pkg/audit/storage"
	"unheaded/pkg/database"
)

// Environment of `audit verify`, each a default of its option.
const (
	envChainAnchor   = "AUDIT_CHAIN_ANCHOR"
	envChainAccepted = "AUDIT_CHAIN_ACCEPTED"
)

// Exit codes of `audit verify`. A usage mistake is 2 too: it did not look.
const (
	exitChainBroken = 1
	exitChainUnseen = 2
)

// ExitError is an error with an exit code of its own.
type ExitError struct {
	Code int
	Err  error
}

func (e *ExitError) Error() string { return e.Err.Error() }

// Unwrap gives the cause.
func (e *ExitError) Unwrap() error { return e.Err }

func unseen(format string, args ...any) error {
	return &ExitError{Code: exitChainUnseen, Err: fmt.Errorf("the audit chain was not checked: "+format, args...)}
}

// NewAuditCommand creates the audit command.
func NewAuditCommand() *Command {
	cmd := &Command{
		Name:  "audit",
		Short: "Check the hash chain of the Well's audit trail",
		Long: `The audit trail is unheaded_ops.audit_events: tool calls, approvals and agent
runs, one hash chain (wiki/Zhen-Audit.md).`,
		SubCommands: make(map[string]*Command),
	}
	cmd.AddCommand(newAuditVerifyCommand())
	return cmd
}

type verifyOptions struct {
	events, anchor, accepted string
	writeAnchor              bool
}

func newAuditVerifyCommand() *Command {
	var o verifyOptions
	flags := flag.NewFlagSet("verify", flag.ContinueOnError)
	flags.StringVar(&o.events, "events", "", "Check the events of this file, one JSON row a line, with no database")
	flags.StringVar(&o.anchor, "anchor", os.Getenv(envChainAnchor), "What the last whole check saw (env "+envChainAnchor+"); empty: none")
	flags.BoolVar(&o.writeAnchor, "write-anchor", false, "Put what this check saw in the anchor's file, if the chain is whole")
	flags.StringVar(&o.accepted, "accepted", os.Getenv(envChainAccepted), "Breaks a person has accepted: a mark and the reason on each line (env "+envChainAccepted+")")

	return &Command{
		Name:  "verify",
		Short: "Read the whole chain and name the first row where it breaks",
		Long: `Read every row of the audit chain once and say whether it is whole, or where it
breaks first and how: changed, missing, inserted, fork, order, version,
unreadable. It reads to the end, names the first hundred breaks of each
kind that nobody has accepted and counts them all.

It cannot see a tail that was cut off, or the chain written again from some row
on, unless --anchor gives it what an earlier check saw (cut, rewritten,
legacy-changed). Whoever is root on this host can write the table, the anchor
and this program: only a copy of the events that has left the host settles
that, and --events checks such a copy.

Exit: 0 whole, 1 broken, 2 it could not look.

The Well: WELL_HOST, WELL_PORT, WELL_DB (unheaded_ops), WELL_USER
(audit_verifier, which may read this table and nothing else), WELL_SSLMODE,
WELL_SSLROOTCERT, and the password in WELL_PASSWORD, the file WELL_PASSWORD_FILE
names, or the systemd credential well-password.`,
		Usage: "unheaded audit verify [--anchor FILE [--write-anchor]] [--accepted FILE] [--events FILE] [-o json]",
		Flags: flags,
		RunFunc: func(ctx *Context, args []string) error {
			if len(args) > 0 {
				return &UsageError{fmt.Sprintf("unexpected argument %q\nTry 'unheaded audit verify --help' for more information.", args[0])}
			}
			if o.writeAnchor && o.anchor == "" {
				return &UsageError{"--write-anchor needs --anchor\nTry 'unheaded audit verify --help' for more information."}
			}
			return auditVerify(context.Background(), ctx.Output, o)
		},
	}
}

// checkWell checks the chain in the Well. Tests replace it.
var checkWell = func(ctx context.Context, opt chain.Options) (*chain.Report, error) {
	cfg := database.OpsWriterConfig()
	cfg.User = envOr("WELL_USER", "audit_verifier")
	cfg.ReadOnly = true
	var err error
	if cfg.Password, err = wellPassword(); err != nil {
		return nil, err
	}
	db, err := database.Connect(ctx, cfg)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	ds, err := storage.NewDatabaseStorage(db, "")
	if err != nil {
		return nil, err
	}
	return ds.VerifyIntegrity(ctx, opt)
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// wellPassword is WELL_PASSWORD, or what the file WELL_PASSWORD_FILE or the
// systemd credential well-password holds.
func wellPassword() (string, error) {
	password, file := os.Getenv("WELL_PASSWORD"), os.Getenv("WELL_PASSWORD_FILE")
	if password != "" && file != "" {
		return "", errors.New("set WELL_PASSWORD or WELL_PASSWORD_FILE, not both")
	}
	if password != "" {
		return password, nil
	}
	if dir := os.Getenv("CREDENTIALS_DIRECTORY"); file == "" && dir != "" {
		file = filepath.Join(dir, "well-password")
	}
	if file == "" {
		return "", database.ErrMissingCredentials
	}
	f, err := openNamed(file)
	if err != nil {
		return "", err
	}
	data, err := io.ReadAll(io.LimitReader(f, 4096))
	if err = errors.Join(err, f.Close()); err != nil {
		return "", err
	}
	if password = strings.TrimRight(string(data), "\r\n"); password == "" {
		return "", fmt.Errorf("%s is empty", file)
	}
	return password, nil
}

// openNamed opens a file the operator named, in the directory it is said to
// be in.
func openNamed(path string) (*os.File, error) {
	return os.OpenInRoot(filepath.Dir(path), filepath.Base(path))
}

// readNamed reads a file the operator named with parse.
func readNamed[T any](path string, parse func(io.Reader) (T, error)) (T, error) {
	var none T
	f, err := openNamed(path)
	if err != nil {
		return none, err
	}
	v, err := parse(f)
	if err = errors.Join(err, f.Close()); err != nil {
		return none, fmt.Errorf("%s: %w", path, err)
	}
	return v, nil
}

func auditVerify(ctx context.Context, out *output.Writer, o verifyOptions) error {
	var opt chain.Options
	var err error
	if o.accepted != "" {
		if opt.Accepted, err = readNamed(o.accepted, chain.ReadAccepted); err != nil {
			return unseen("the accepted breaks: %w", err)
		}
	}
	if o.anchor != "" {
		opt.Anchor, err = readNamed(o.anchor, chain.ReadAnchor)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return unseen("the anchor: %w", err)
		}
	}
	var rep *chain.Report
	if o.events != "" {
		rep, err = chain.Verify(ctx, chain.Events{Open: func() (io.ReadCloser, error) { return openNamed(o.events) }}, opt)
	} else {
		rep, err = checkWell(ctx, opt)
	}
	if err != nil {
		return unseen("%w", err)
	}
	if out.Format() == output.FormatJSON || out.Format() == output.FormatYAML {
		err = out.Write(rep)
	} else {
		err = out.WriteString(describeChain(rep, opt.Anchor))
	}
	if err != nil {
		return unseen("%w", err)
	}
	if !rep.Whole() {
		return &ExitError{Code: exitChainBroken, Err: errors.New("the audit chain is broken")}
	}
	if !o.writeAnchor {
		return nil
	}
	anchor := rep.Anchor(time.Now())
	line, err := json.Marshal(anchor)
	if err != nil {
		return unseen("the anchor: %w", err)
	}
	if out.Format() == output.FormatTable || out.Format() == output.FormatWide {
		_ = out.WriteStringln("anchor " + string(line)) // for the journal, which keeps the earlier ones
	}
	dir, err := os.OpenRoot(filepath.Dir(o.anchor))
	if err != nil {
		return unseen("the anchor was not kept: %w", err)
	}
	if err := errors.Join(chain.WriteAnchor(dir, filepath.Base(o.anchor), anchor), dir.Close()); err != nil {
		return unseen("the anchor was not kept: %w", err)
	}
	return nil
}

func describeChain(r *chain.Report, anchor *chain.Anchor) string {
	var b strings.Builder
	first := r.Broken()
	if first != nil {
		fmt.Fprintf(&b, "BROKEN: %s\n", describeBreak(first))
	} else {
		fmt.Fprintln(&b, "whole")
	}
	for i := range r.Findings {
		f := &r.Findings[i]
		if f == first {
			continue
		}
		word := "also"
		if f.Accepted {
			word = "accepted"
		}
		fmt.Fprintf(&b, "  %s: %s\n", word, describeBreak(f))
	}
	fmt.Fprintf(&b, "breaks: %d, accepted: %d; named here: %d\n", r.Breaks, r.Breaks-r.Open, len(r.Findings))
	for _, kind := range slices.Sorted(maps.Keys(r.Kinds)) {
		fmt.Fprintf(&b, "  %s: %d\n", kind, r.Kinds[kind])
	}
	fmt.Fprintf(&b, "rows: %d (%d to %d); version 1 rows: %d\n", r.Rows, r.FirstSeq, r.LastSeq, r.LegacyRows)
	if r.LegacyRows > 0 {
		fmt.Fprintln(&b, "version 1 rows prove no actor, resource, source or severity")
	}
	if anchor != nil {
		fmt.Fprintf(&b, "anchor: %s, row %d; rows after it written again would not show\n", anchor.At.UTC().Format(time.RFC3339), anchor.Seq)
	} else {
		fmt.Fprintln(&b, "anchor: none; a tail cut off or a chain written again would not show")
	}
	return b.String()
}

func describeBreak(f *chain.Finding) string {
	where := ""
	switch {
	case f.Seq > 0:
		where = fmt.Sprintf(" at row %d (%q, %s)", f.Seq, f.ID, f.At)
	case f.ID != "":
		where = fmt.Sprintf(" at %q (%s)", f.ID, f.At)
	}
	return fmt.Sprintf("%s%s: %s [mark %s]", f.Kind, where, f.How, f.Mark)
}
