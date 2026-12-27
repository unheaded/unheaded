// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package advisory is Tyrin's enrichment (ADR-113; Stevie, 2026-12-07, ask
// 41): the advisories that touch what a checkout pins, matched against the
// host's copy of OSV (osv-poller) and the CISA KEV catalog (kev-poller), and
// laid against Tyrin's catalog items. `tyrin enrich` builds a report from a
// clone of develop once a day; `tyrin serve` shows it. It reads local files
// only.
package advisory

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"unheaded/pkg/threatfeed/inventory"
	"unheaded/pkg/threatfeed/match"
	"unheaded/pkg/threatfeed/osv"
	"unheaded/pkg/threatfeed/osvfeed"
)

// MaxReport bounds a report file read back.
const MaxReport = 16 << 20

// Finding is one advisory against one pinned component. Item is Tyrin's
// catalog ID for it, empty for a component the catalog does not list (a
// transitive crate, say).
type Finding struct {
	Item string `json:"item,omitempty"`
	match.Finding
}

// Report is one enrichment run.
type Report struct {
	ScannedAt  time.Time            `json:"scanned_at"`
	Commit     string               `json:"commit,omitempty"`
	OSV        map[string]time.Time `json:"osv"` // ecosystem -> when its dump was fetched
	Components int                  `json:"components"`
	Unchecked  int                  `json:"unchecked"`
	Findings   []Finding            `json:"findings"`
}

// Build scans root's pins and matches them. osvRoot is osv-poller's state
// directory; an ecosystem it has no copy of is left out (and absent from
// Report.OSV). kevFile may be empty. items are the catalog's IDs.
func Build(root, osvRoot, kevFile, commit string, items []string, now time.Time) (Report, error) {
	r := Report{ScannedAt: now.UTC(), Commit: commit, OSV: map[string]time.Time{}}
	comps, _, unread, err := inventory.ScanTree(root)
	if err != nil {
		return r, fmt.Errorf("scan %s: %w", root, err)
	}
	if len(unread) > 0 {
		// A report that silently leaves part of the tree out reads as clean.
		return r, fmt.Errorf("scan %s: directories not readable: %s", root, strings.Join(unread, ", "))
	}
	if len(comps) == 0 { // a wrong -root: the report would read as clean
		return r, fmt.Errorf("scan %s: no component found", root)
	}
	r.Components = len(comps)
	var vulns []osv.Vuln
	for _, eco := range osvfeed.DefaultEcosystems {
		st, err := osvfeed.ReadState(osvRoot, eco)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return r, err
		}
		vs, err := osv.LoadDir(osvfeed.Current(osvRoot, eco))
		if err != nil {
			return r, fmt.Errorf("osv %s: %w", eco, err)
		}
		vulns = append(vulns, vs...)
		r.OSV[eco] = st.FetchedAt
	}
	if len(r.OSV) == 0 {
		return r, fmt.Errorf("no OSV copy under %s (is osv-poller running?)", osvRoot)
	}
	kevIDs, err := match.LoadKEV(kevFile)
	if err != nil {
		return r, fmt.Errorf("kev: %w", err)
	}
	found, unchecked := match.Match(comps, vulns, kevIDs)
	r.Unchecked = len(unchecked)
	byLower := make(map[string]string, len(items))
	for _, id := range items {
		byLower[strings.ToLower(id)] = id
	}
	r.Findings = make([]Finding, 0, len(found))
	for _, f := range found {
		r.Findings = append(r.Findings, Finding{Item: byLower[strings.ToLower(ItemID(f.Ecosystem, f.Package, f.Source))], Finding: f})
	}
	return r, nil
}

// ItemID is the catalog ID Tyrin's collector gives a dependency
// (cmd/tyrin/internal/collect makeID): Go_ and the module with '/' as '-',
// Rust_ and the crate, Python_ with the package and the requirements file.
func ItemID(ecosystem, name, source string) string {
	dash := func(s string) string { return strings.ReplaceAll(s, "/", "-") }
	switch ecosystem {
	case osv.EcoGo:
		return "Go_" + dash(name)
	case osv.EcoCrates:
		return "Rust_" + name
	case osv.EcoPyPI:
		return "Python_" + name + "_" + dash(source)
	}
	return ""
}

// Write replaces path with r, through a temporary file in the same
// directory.
func Write(path string, r Report) error {
	b, err := json.MarshalIndent(r, "", " ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".advisories.")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Load reads a report; a missing file is fs.ErrNotExist.
func Load(path string) (Report, error) {
	var r Report
	fsys := os.DirFS(filepath.Dir(path))
	fi, err := fs.Stat(fsys, filepath.Base(path))
	if err != nil {
		return r, err
	}
	if fi.Size() > MaxReport {
		return r, fmt.Errorf("%s: over %d bytes", path, MaxReport)
	}
	b, err := fs.ReadFile(fsys, filepath.Base(path))
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return Report{}, fmt.Errorf("%s: %w", path, err)
	}
	return r, nil
}
