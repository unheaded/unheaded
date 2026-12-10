// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package collect

import (
	"sort"
	"strconv"
	"strings"
)

// Drift is the difference between a scan and the inventory.
type Drift struct {
	Added []string `json:"added"` // found by the scan, not in the inventory
	Gone  []string `json:"gone"`  // in the inventory, not found by the scan
}

// Scannable reports whether id belongs to an ecosystem the collector reads.
// Inventory sections such as external tools, foreign code, outside
// services, Dockerfile-installed software and browser CDN assets are not.
func Scannable(id string) bool {
	for _, p := range idPrefix {
		if strings.HasPrefix(id, p) {
			return true
		}
	}
	return false
}

// Diff compares a scan to the set of known inventory IDs.
func Diff(known map[string]bool, res *Result) Drift {
	d := Drift{Added: []string{}, Gone: []string{}}
	found := map[string]bool{}
	if res != nil {
		for _, c := range res.Components {
			found[c.ID] = true
			if !known[c.ID] {
				d.Added = append(d.Added, c.ID)
			}
		}
	}
	for id, ok := range known {
		if ok && Scannable(id) && !found[id] {
			d.Gone = append(d.Gone, id)
		}
	}
	sort.Strings(d.Added)
	sort.Strings(d.Gone)
	return d
}

// Severity of a gate violation.
type Severity string

const (
	SevError Severity = "error"
	SevWarn  Severity = "warn"
)

// Gate rules.
const (
	RuleCut           = "cut"             // component has verdict cut
	RuleNoVerdict     = "no-verdict"      // component has no verdict
	RuleBadVerdict    = "bad-verdict"     // verdict is not keep, replace or cut
	RuleActionNoSHA   = "action-unpinned" // workflow action ref is not a commit SHA
	RuleImageNoDigest = "image-no-digest" // container image has no digest
)

// CheckPolicy selects the gate rules beyond the cut rule, which always
// applies.
type CheckPolicy struct {
	RequireVerdict      bool `json:"require_verdict"`       // undecided component is an error
	WarnUnpinnedActions bool `json:"warn_unpinned_actions"` // warn on actions not pinned by SHA
	WarnImageNoDigest   bool `json:"warn_image_no_digest"`  // warn on images without a digest
}

// Violation is one gate finding at one place in the tree.
type Violation struct {
	ID       string   `json:"id"`
	Path     string   `json:"path"`
	Line     int      `json:"line"`
	Rule     string   `json:"rule"`
	Message  string   `json:"message"`
	Severity Severity `json:"severity"`
}

// Where returns "path:line".
func (v Violation) Where() string { return v.Path + ":" + strconv.Itoa(v.Line) }

// Check evaluates a scan against current verdicts (ID to keep, replace,
// cut, or empty). One violation is reported per occurrence. Output is
// sorted: errors first, then by ID, path, line, rule.
func Check(res *Result, verdicts map[string]string, policy CheckPolicy) []Violation {
	out := []Violation{}
	if res == nil {
		return out
	}
	for _, c := range res.Components {
		v := verdicts[c.ID]
		for _, o := range c.Occurrences {
			add := func(rule, msg string, sev Severity) {
				out = append(out, Violation{ID: c.ID, Path: o.Path, Line: o.Line, Rule: rule, Message: msg, Severity: sev})
			}
			switch v {
			case "cut":
				add(RuleCut, c.Name+" has verdict cut", SevError)
			case "keep", "replace":
			case "":
				if policy.RequireVerdict {
					add(RuleNoVerdict, c.Name+" has no verdict", SevError)
				}
			default:
				add(RuleBadVerdict, c.Name+" has unknown verdict "+strconv.Quote(v), SevError)
			}
			if policy.WarnUnpinnedActions && c.Ecosystem == EcoGitHub && !o.Pinned {
				add(RuleActionNoSHA, c.Name+"@"+o.Version+" is not pinned to a commit SHA", SevWarn)
			}
			if policy.WarnImageNoDigest && c.Ecosystem == EcoContainer && !o.Pinned {
				add(RuleImageNoDigest, c.Name+" has no digest", SevWarn)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Severity != b.Severity {
			return a.Severity == SevError
		}
		if a.ID != b.ID {
			return a.ID < b.ID
		}
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Rule < b.Rule
	})
	return out
}

// Failed reports whether any violation is an error.
func Failed(vs []Violation) bool {
	for _, v := range vs {
		if v.Severity == SevError {
			return true
		}
	}
	return false
}
