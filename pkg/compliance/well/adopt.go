// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

package well

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"

	"unheaded/pkg/compliance/crosswalk"
)

// AdoptedFinding is one register entry whose row in The Well differs, and
// the top-level fields of the entry that differ.
type AdoptedFinding struct {
	Key    string   `json:"key"`
	Fields []string `json:"fields"`
}

// AdoptReport says what AdoptFindings wrote (or, dry, would write).
type AdoptReport struct {
	Changed []AdoptedFinding `json:"changed"`
	Same    int              `json:"same"`
	// Absent are register entries The Well has no row for: Sync seeds
	// those; this never creates a row.
	Absent []string `json:"absent"`
}

// AdoptFindings writes the repository register's triage over The Well's,
// for the entries whose row differs. Sync never does this: The Well owns
// findings triage, and a row that differs from its YAML is reported and left
// alone. This is the other half, a person's deliberate act: after the
// register in the repository was changed on purpose (an acceptance renewed, a
// plan rewritten), the same change is carried to The Well, one row at a time
// through UpsertFinding, so the table's trigger records who and why.
//
// keys limits it to those entries; empty means every entry that differs. A
// key the register does not hold is an error before anything is written. It
// is not one transaction: a failure part way leaves the rows before it
// written, the report returned with the error names them, and running it
// again completes the rest. Nor is a row read and written under one lock: a
// change made to that row by someone else in between is overwritten. Only
// the entry is compared, as Sync does: a row whose repeated columns
// (accepted_until and the like) were changed by hand reads as the same.
func AdoptFindings(ctx context.Context, repoDir string, opsDB *sql.DB, actor, reason string, keys []string, dryRun bool) (*AdoptReport, error) {
	if err := checkWho(actor, reason); err != nil {
		return nil, err
	}
	cat, reg, err := loadRegister(repoDir)
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	for _, e := range reg.Entries {
		known[e.Key()] = true
	}
	for _, k := range keys {
		if !known[k] {
			return nil, fmt.Errorf("%w: the register holds no entry %q", ErrInvalidChange, k)
		}
	}
	rep := &AdoptReport{}
	store := NewOpsStore(opsDB)
	for _, e := range reg.Entries {
		if len(keys) > 0 && !slices.Contains(keys, e.Key()) {
			continue
		}
		want, err := json.Marshal(e)
		if err != nil {
			return rep, err
		}
		var have []byte
		err = opsDB.QueryRowContext(ctx, `SELECT entry FROM compliance_findings WHERE key = $1`, e.Key()).Scan(&have)
		if errors.Is(err, sql.ErrNoRows) {
			rep.Absent = append(rep.Absent, e.Key())
			continue
		}
		if err != nil {
			return rep, fmt.Errorf("finding %s: %w", e.Key(), err)
		}
		fields, err := differingFields(have, want)
		if err != nil {
			return rep, fmt.Errorf("finding %s: %w", e.Key(), err)
		}
		if len(fields) == 0 {
			rep.Same++
			continue
		}
		if !dryRun {
			if err := store.UpsertFinding(ctx, cat, e, actor, reason); err != nil {
				return rep, err
			}
		}
		rep.Changed = append(rep.Changed, AdoptedFinding{Key: e.Key(), Fields: fields})
	}
	return rep, nil
}

// differingFields names the top-level fields of two JSON objects whose
// values differ, a field only one of them has included, sorted.
func differingFields(have, want []byte) ([]string, error) {
	var h, w map[string]json.RawMessage
	if err := json.Unmarshal(have, &h); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(want, &w); err != nil {
		return nil, err
	}
	var out []string
	for k, hv := range h {
		wv, ok := w[k]
		if !ok {
			out = append(out, k)
			continue
		}
		same, err := jsonEqual(hv, wv)
		if err != nil {
			return nil, err
		}
		if !same {
			out = append(out, k)
		}
	}
	for k := range w {
		if _, ok := h[k]; !ok {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out, nil
}

// loadRegister reads the repository's catalog and findings register.
func loadRegister(repoDir string) (*crosswalk.Catalog, *crosswalk.Register, error) {
	cat, err := crosswalk.LoadFS(os.DirFS(repoDir), "compliance/catalog/frameworks", "compliance/catalog/controls.yaml")
	if err != nil {
		return nil, nil, err
	}
	raw, err := os.ReadFile(repoDir + "/compliance/findings/register.yaml") // #nosec G304 -- fixed path under the operator's repo dir
	if err != nil {
		return nil, nil, err
	}
	reg, err := crosswalk.LoadRegister(raw, cat)
	if err != nil {
		return nil, nil, err
	}
	return cat, reg, nil
}
