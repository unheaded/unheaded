// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// The exception list (ADR-159 ruling 5, S-CNSA-NOW Step 160): every row of
// the inventory that cannot meet the profile says what it uses today and what
// it moves to.

const (
	exceptionsFile = "compliance/crypto/exceptions.yaml"
	// maxUnchecked is how long an entry stands without somebody looking
	// whether what it waits for has shipped.
	maxUnchecked = 180 * 24 * time.Hour

	propBumpTo = "unheaded:bump-to"
	propWatch  = "unheaded:watch"
)

type exception struct {
	What    string   `yaml:"what"`
	Today   string   `yaml:"today"`
	Why     string   `yaml:"why"`
	BumpTo  string   `yaml:"bump_to"`
	Watch   string   `yaml:"watch"`
	Checked string   `yaml:"checked"`
	Match   []string `yaml:"match"`

	at time.Time
	re []*regexp.Regexp
}

// needsException are the statuses of a row that is below the profile: the
// peer can end up without a post-quantum key exchange or signature, or the
// tool cannot say.
var needsException = []string{pqClassical, pqClassicalSig, pqHybridOpp, pqHybrid, pqPSKStatic, pqUnknown}

func parseExceptions(b []byte) ([]exception, error) {
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	var list []exception
	if err := dec.Decode(&list); err != nil {
		return nil, fmt.Errorf("%s: %w", exceptionsFile, err)
	}
	seen := map[string]bool{}
	for i := range list {
		e := &list[i]
		for name, v := range map[string]string{"what": e.What, "today": e.Today, "why": e.Why, "bump_to": e.BumpTo, "watch": e.Watch, "checked": e.Checked} {
			if strings.TrimSpace(v) == "" {
				return nil, fmt.Errorf("%s: entry %d (%q) has no %s", exceptionsFile, i+1, e.What, name)
			}
		}
		if seen[e.What] {
			return nil, fmt.Errorf("%s: %q is listed twice", exceptionsFile, e.What)
		}
		seen[e.What] = true
		var err error
		if e.at, err = time.Parse(time.DateOnly, e.Checked); err != nil {
			return nil, fmt.Errorf("%s: %q: checked %q is not a date", exceptionsFile, e.What, e.Checked)
		}
		for _, m := range e.Match {
			re, err := regexp.Compile(m)
			if err != nil || m == "" {
				return nil, fmt.Errorf("%s: %q: match %q is not a regular expression", exceptionsFile, e.What, m)
			}
			e.re = append(e.re, re)
		}
	}
	return list, nil
}

// loadExceptions reads the tree's list; a tree without one has none.
func loadExceptions(t *Tree) ([]exception, error) {
	if len(t.Match(func(f string) bool { return f == exceptionsFile })) == 0 {
		return nil, nil
	}
	b, err := t.Read(exceptionsFile)
	if err != nil {
		return nil, err
	}
	return parseExceptions(b)
}

// exceptionFor is the first entry that covers a, if a is below the profile.
func exceptionFor(list []exception, a Asset) (int, bool) {
	if !slices.Contains(needsException, a.PQStatus) {
		return 0, false
	}
	key := a.Path + " " + a.Kind
	for i := range list {
		if slices.ContainsFunc(list[i].re, func(re *regexp.Regexp) bool { return re.MatchString(key) }) {
			return i, true
		}
	}
	return 0, false
}

// withExceptions notes on each covered row what it waits for.
func withExceptions(assets []Asset, list []exception) []Asset {
	for i := range assets {
		if n, ok := exceptionFor(list, assets[i]); ok {
			assets[i].BumpTo, assets[i].Watch = list[n].BumpTo, list[n].Watch
		}
	}
	return assets
}

// lintExceptions are the faults between the inventory and the list.
func lintExceptions(assets []Asset, list []exception, now time.Time) []string {
	var out []string
	used := make([]bool, len(list))
	for _, a := range assets {
		if !slices.Contains(needsException, a.PQStatus) || lintIsExempt(a.Path) {
			continue
		}
		n, ok := exceptionFor(list, a)
		if !ok {
			out = append(out, fmt.Sprintf("%s (%s) is %s and no entry of %s covers it: fix it, or write down what it waits for", a.Ref(), a.Name, a.PQStatus, exceptionsFile))
			continue
		}
		used[n] = true
	}
	for i, e := range list {
		if len(e.re) > 0 && !used[i] {
			out = append(out, fmt.Sprintf("%s: %q covers no row of the inventory any more: what it waited for has happened, or its match is wrong", exceptionsFile, e.What))
		}
		if age := now.Sub(e.at); age > maxUnchecked {
			out = append(out, fmt.Sprintf("%s: %q was last checked %s: see whether %q has shipped, then set checked", exceptionsFile, e.What, e.Checked, e.Watch))
		} else if age < -24*time.Hour {
			out = append(out, fmt.Sprintf("%s: %q was checked on %s, which is still to come", exceptionsFile, e.What, e.Checked))
		}
	}
	slices.Sort(out)
	return out
}

// cmdExceptions exits 1 when the list and the inventory do not fit.
func cmdExceptions(root string, stdout, stderr io.Writer) int {
	bad := func(err error) int {
		fmt.Fprintln(stderr, "exceptions:", err)
		return 2
	}
	tr, err := gitTree(root)
	if err != nil {
		return bad(err)
	}
	b, err := tr.Read(exceptionsFile)
	if err != nil {
		return bad(err)
	}
	list, err := parseExceptions(b)
	if err != nil {
		return bad(err)
	}
	assets, err := scanAll(tr)
	if err != nil {
		return bad(err)
	}
	faults := lintExceptions(assets, list, time.Now())
	for _, f := range faults {
		fmt.Fprintln(stderr, "[FAIL]", f)
	}
	if len(faults) > 0 {
		return 1
	}
	fmt.Fprintf(stdout, "[PASS] every row below the profile is one of the %d entries of %s\n", len(list), exceptionsFile)
	return 0
}
