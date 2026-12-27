// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"unheaded/cmd/tyrin/internal/signed"
	"unheaded/cmd/tyrin/internal/verdict"
	"unheaded/cmd/tyrin/internal/wellstore"
	"unheaded/pkg/crypto/mlsig"
	"unheaded/pkg/database"
)

// Where `tyrin check` takes its verdicts from (ADR-113 R5), in this order:
//
//	-log FILE      a JSONL verdict log, when named;
//	-export FILE   a signed export of the Well's verdicts (GET /api/v1/export),
//	               when named: the signature first, then the content. This is
//	               the Well's verdicts where the Well cannot be reached (CI);
//	the Well       the live verdicts, read with the service's own login when
//	               this process has it (TYRIN_WELL_PASSWORD);
//	the seed       the verdicts built into the binary: the fallback when the
//	               Well is not configured or does not answer, or the named
//	               export or log is not there.
//
// The source used, and the reason for a fallback, is one line on stderr. An
// export that is there and does not verify is an error, never a fallback: a
// changed file must not quietly become "use the older verdicts".

const (
	defaultExportPub   = "/etc/unheaded/keys/tyrin-export.pub"
	defaultWellTimeout = 5 * time.Second
	maxWellTimeout     = 10 * time.Minute
)

// gateOpts is what the command line says about the source.
type gateOpts struct {
	logPath     string
	exportPath  string
	exportKey   string // "": TYRIN_EXPORT_PUBKEY, then defaultExportPub
	wellTimeout time.Duration
}

// wellConfigured reports whether this process has the service's login to the
// Well. wellReader reads the current verdicts with it. This package's tests
// replace both before any of them runs (testmain_test.go), so that no test
// dials a Well it did not name: the default address is the live one's.
var (
	wellConfigured = wellPasswordSet
	wellReader     = readWell
)

func wellPasswordSet() bool { return os.Getenv("TYRIN_WELL_PASSWORD") != "" }

// readWell reads every current verdict from the Well as tyrin_svc, over one
// connection, with the certificate checked as `tyrin serve` checks it. It
// writes nothing.
func readWell(ctx context.Context) (map[string]string, uint64, error) {
	cfg := database.TyrinConfig()
	if err := database.CheckVerifiedTLS(cfg, false); err != nil {
		return nil, 0, err
	}
	db, err := database.Connect(ctx, cfg)
	if err != nil {
		return nil, 0, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1) // tyrin_svc's limit is 3 and the service holds 2
	return wellstore.ReadCurrent(ctx, db)
}

func exportPubPath(flagValue string) string {
	if flagValue != "" {
		return flagValue
	}
	return envOr("TYRIN_EXPORT_PUBKEY", defaultExportPub)
}

// exists reports whether path names a file; any other error than "not
// there" is returned. It asks for the file and never opens the directory:
// /etc/unheaded/keys is 0711, so a service may name its key there and may
// not list what else is.
func exists(path string) (bool, error) {
	_, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// readBounded reads a file of at most max bytes, opened inside its own
// directory.
func readBounded(path string, max int64) ([]byte, error) {
	dir, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	f, err := dir.Open(filepath.Base(path))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("%s is over %d bytes", path, max)
	}
	return b, nil
}

// openSigned verifies the envelope in file against the public key at key for
// purpose and returns the document.
func openSigned(file, key, purpose string) ([]byte, signed.Info, error) {
	pub, err := mlsig.LoadPublicKeyFile(key)
	if err != nil {
		return nil, signed.Info{}, fmt.Errorf("the public key to verify with: %w", err)
	}
	env, err := readBounded(file, signed.MaxEnvelope)
	if err != nil {
		return nil, signed.Info{}, err
	}
	return signed.Open(env, pub, purpose)
}

// seedVerdicts are the verdicts built into the binary.
func seedVerdicts(cat *verdict.Catalog) (map[string]string, error) {
	st, err := verdict.Open(cat, "")
	if err != nil {
		return nil, err
	}
	defer st.Close()
	snap, _ := st.Snapshot()
	return current(snap), nil
}

func current(snap map[string]verdict.State) map[string]string {
	m := make(map[string]string, len(snap))
	for id, s := range snap {
		if s.V != verdict.VerdictNone {
			m[id] = string(s.V)
		}
	}
	return m
}

// gateVerdicts resolves the verdict set for `tyrin check` and the line that
// says where it came from.
func gateVerdicts(cat *verdict.Catalog, o gateOpts) (verdicts map[string]string, from string, err error) {
	seed := func(why string) (map[string]string, string, error) {
		m, err := seedVerdicts(cat)
		if err != nil {
			return nil, "", err
		}
		return m, fmt.Sprintf("verdicts from the seed built into the binary (%d verdicts): %s", len(m), why), nil
	}
	switch {
	case o.logPath != "":
		ok, err := exists(o.logPath)
		if err != nil {
			return nil, "", fmt.Errorf("the log %s: %w", o.logPath, err)
		}
		if !ok {
			return seed("no log at " + o.logPath)
		}
		st, err := verdict.OpenRead(cat, o.logPath)
		if err != nil {
			return nil, "", fmt.Errorf("the log %s: %w", o.logPath, err)
		}
		defer st.Close()
		snap, _ := st.Snapshot()
		m := current(snap)
		from := fmt.Sprintf("verdicts from the log %s (%d verdicts, the seed's and the log's)", o.logPath, len(m))
		if t := st.Tail(); t.Bytes > 0 && !t.Kept {
			from += fmt.Sprintf("; its last %d bytes are part of a line and were not read", t.Bytes)
		}
		return m, from, nil

	case o.exportPath != "":
		ok, err := exists(o.exportPath)
		if err != nil {
			return nil, "", fmt.Errorf("the export %s: %w", o.exportPath, err)
		}
		if !ok {
			return seed("no export at " + o.exportPath)
		}
		key := exportPubPath(o.exportKey)
		payload, info, err := openSigned(o.exportPath, key, signed.PurposeVerdicts)
		if err != nil {
			return nil, "", fmt.Errorf("the export %s does not verify against %s: %w", o.exportPath, key, err)
		}
		ex, err := verdict.ParseExport(payload)
		if err != nil {
			return nil, "", fmt.Errorf("the export %s is signed but does not read: %w", o.exportPath, err)
		}
		m := ex.Map()
		if len(m) == 0 {
			return nil, "", fmt.Errorf("the export %s holds no verdict: a gate that read it would pass everything", o.exportPath)
		}
		return m, fmt.Sprintf("verdicts from the signed export %s (%d verdicts, seq %d of the %s store, generated %s, key %s, %s)",
			o.exportPath, len(m), ex.Seq, ex.Source, ex.GeneratedAt.UTC().Format(time.RFC3339), info.KeyID, info.Algorithm), nil
	}

	if !wellConfigured() {
		return seed("the Well was not read: this process has no login to it (TYRIN_WELL_PASSWORD is unset), and no -export was named")
	}
	ctx, cancel := context.WithTimeout(context.Background(), o.wellTimeout)
	defer cancel()
	m, seq, err := wellReader(ctx)
	if err != nil {
		return seed("the Well was not read: " + err.Error())
	}
	if len(m) == 0 { // migrated, and no service has seeded it yet
		return seed("the Well holds no verdict yet")
	}
	return m, fmt.Sprintf("verdicts from the Well (%d verdicts, seq %d)", len(m), seq), nil
}
