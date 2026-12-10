// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package match matches the components a tree pins (pkg/threatfeed/inventory)
// against OSV records (pkg/threatfeed/osv) and marks the ones whose CVE is in
// the CISA KEV catalog. cmd/vulnmatch and Tyrin's enrichment share it. Local
// files only; no network code.
package match

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"

	"unheaded/pkg/threatfeed/inventory"
	"unheaded/pkg/threatfeed/kev"
	"unheaded/pkg/threatfeed/osv"
)

// Finding is one component inside one record's affected range.
type Finding struct {
	KEV       bool     `json:"kev"`
	ID        string   `json:"id"`
	Aliases   []string `json:"aliases,omitempty"`
	Ecosystem string   `json:"ecosystem"`
	Package   string   `json:"package"`
	Version   string   `json:"version"`
	FixedIn   string   `json:"fixed_in,omitempty"`
	Source    string   `json:"source"`
	Summary   string   `json:"summary,omitempty"`
}

// Match returns every affected component, KEV entries first, then by id,
// package and version. A withdrawn record never matches. A record whose
// range cannot be compared with a component's version (OSV has PyPI records
// with versions PEP 440 does not allow, such as torch's "2.6.0-cu124") is
// neither a finding nor a reason to stop: it comes back in unchecked, which the
// caller reports, so the pair is known to be unread.
func Match(comps []inventory.Component, vulns []osv.Vuln, kevIDs map[string]bool) (out []Finding, unchecked []string) {
	for _, v := range vulns {
		if v.Withdrawn != "" {
			continue
		}
		inKEV := kevIDs[v.ID]
		for _, a := range v.Aliases {
			inKEV = inKEV || kevIDs[a]
		}
		for _, c := range comps {
			for _, a := range v.Affected {
				hit, err := a.Matches(c.Ecosystem, c.Name, c.Version)
				if err != nil {
					unchecked = append(unchecked, fmt.Sprintf("%s against %s %s (%s): %v", v.ID, c.Name, c.Version, c.Source, err))
					continue
				}
				if hit {
					out = append(out, Finding{inKEV, v.ID, v.Aliases, c.Ecosystem, c.Name, c.Version,
						a.FirstFixed(c.Ecosystem), c.Source, v.Summary})
					break
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.KEV != b.KEV {
			return a.KEV
		}
		if a.ID != b.ID {
			return a.ID < b.ID
		}
		if a.Package != b.Package {
			return a.Package < b.Package
		}
		return a.Version < b.Version
	})
	return out, unchecked
}

// LoadKEV returns the catalog's CVE ids; an empty path means no catalog.
func LoadKEV(path string) (map[string]bool, error) {
	ids := map[string]bool{}
	if path == "" {
		return ids, nil
	}
	b, err := fs.ReadFile(os.DirFS(filepath.Dir(path)), filepath.Base(path))
	if err != nil {
		return nil, err
	}
	c, err := kev.Parse(b)
	if err != nil {
		return nil, err
	}
	for _, v := range c.Vulnerabilities {
		ids[v.CVEID] = true
	}
	return ids, nil
}
