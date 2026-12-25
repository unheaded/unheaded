// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"unheaded/pkg/expectations"
)

// `warden check --artifacts` is the registry's half of
// scripts/check-artifact-freshness.sh (ADR-116 R6): it reads the registry
// with the one parser there is and writes the artifact rows a line each, for
// a shell to judge by git and by each row's compare. It runs nothing and
// reads no document.
//
//	signal  state  window-seconds  match  generator  mirrors  compare  inputs  age
//
// Tabs between the fields, "-" for an empty one, commas between inputs; a
// row that is not expected has window 0; age is "age" for a row that says
// age_only, whose reason stays in the registry. Sorted by signal.
//
// It holds the list both ways before it prints a line, and prints none when
// it does not hold: a script that writes a document by its name (gen-*,
// generate-*) and has no row; a row whose generator or compare is gone.

// exitNoRegistry is `check --artifacts`' answer when the registry could not
// be read at all: no row was printed because none was read, which the gate
// must not take for a list that does not hold (exit 1).
const exitNoRegistry = 3

// artifactLines returns the lines, or what is wrong with the list.
func artifactLines(f *expectations.File, root string) ([]string, []string) {
	var lines, bad []string
	exists := func(p string) bool {
		_, err := os.Stat(filepath.Join(root, filepath.FromSlash(p)))
		return err == nil
	}
	generators, err := expectations.Generators(filepath.Join(root, "scripts"))
	if err != nil {
		bad = append(bad, fmt.Sprintf("scripts: %v", err))
	}
	named := map[string]bool{}
	for _, r := range f.Rows {
		if r.Kind != expectations.KindArtifact {
			continue
		}
		named[r.Generator] = true
		wrong := func(format string, a ...any) {
			bad = append(bad, r.Signal+": "+fmt.Sprintf(format, a...))
		}
		if r.Generator != "" && !exists(r.Generator) {
			wrong("its generator %s is gone", r.Generator)
		}
		script, _, _ := strings.Cut(r.Compare, " ")
		if script != "" && !exists(script) {
			wrong("%s, which would compare it, is gone", script)
		}
		for _, p := range append([]string{r.Match, r.Generator, r.Mirrors, script}, r.Inputs...) {
			if !plainPath(p) {
				wrong("%q holds a character the gate's lines cannot carry (a space, a comma, a leading dash)", p)
			}
		}
		window := int64(0)
		if r.State() == expectations.StateExpected {
			window = int64(r.MaxSilence.Duration().Seconds())
		}
		dash := func(s string) string {
			if s == "" {
				return "-"
			}
			return s
		}
		age := ""
		if r.AgeOnly != "" {
			age = "age"
		}
		lines = append(lines, strings.Join([]string{
			r.Signal, r.State(), fmt.Sprint(window), r.Match, dash(r.Generator), dash(r.Mirrors), dash(r.Compare), dash(strings.Join(r.Inputs, ",")), dash(age),
		}, "\t"))
	}
	if len(lines) == 0 {
		bad = append(bad, "the registry holds no artifact row: nothing would be judged, and that is no pass")
	}
	for _, g := range generators {
		if !named[g] {
			bad = append(bad, fmt.Sprintf("%s writes something, and no artifact row has generator: %s", g, g))
		}
	}
	slices.Sort(lines)
	return lines, bad
}

// plainPath reports whether a path of a row can stand in a line of tabs and
// commas and be handed to git and to a shell's read as it is.
func plainPath(p string) bool {
	if strings.HasPrefix(p, "-") {
		return false
	}
	for _, c := range p {
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("._/@+-", c)
		if !ok {
			return false
		}
	}
	return true
}

func printArtifacts(stdout, stderr io.Writer, f *expectations.File, root string) int {
	lines, bad := artifactLines(f, root)
	if len(bad) > 0 {
		for _, b := range bad {
			_, _ = fmt.Fprintln(stderr, "warden:", b)
		}
		return 1
	}
	for _, l := range lines {
		_, _ = fmt.Fprintln(stdout, l)
	}
	return 0
}
