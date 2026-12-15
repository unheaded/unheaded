// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"os"
	"strings"
	"testing"
	"time"
)

const oneEntry = `- what: WireGuard
  today: a PSK
  why: fixed
  bump_to: a hybrid
  watch: a release
  checked: 2026-12-15
  match: [' wireguard$']
`

func TestParseExceptions(t *testing.T) {
	if l, err := parseExceptions([]byte(oneEntry)); err != nil || len(l) != 1 || len(l[0].re) != 1 {
		t.Fatalf("%+v, %v", l, err)
	}
	for name, in := range map[string]string{
		"no watch":         strings.Replace(oneEntry, "  watch: a release\n", "", 1),
		"an empty why":     strings.Replace(oneEntry, "why: fixed", "why: ''", 1),
		"an unknown field": oneEntry + "  until: 2027-01-01\n",
		"a bad date":       strings.Replace(oneEntry, "2026-12-15", "soon", 1),
		"a bad match":      strings.Replace(oneEntry, "' wireguard$'", "'('", 1),
		"twice":            oneEntry + oneEntry,
	} {
		if l, err := parseExceptions([]byte(in)); err == nil {
			t.Errorf("%s: %+v", name, l)
		}
	}
}

func TestLintExceptions(t *testing.T) {
	list, err := parseExceptions([]byte(oneEntry))
	if err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	wg := Asset{Path: "a.conf", Kind: "wireguard", PQStatus: pqPSKStatic}
	good := Asset{Path: "b.go", Kind: kindTLSConfig, PQStatus: pqHybridStrict}
	bare := Asset{Path: "c.go", Kind: kindTLSConfig, PQStatus: pqClassical}
	dunno := Asset{Path: "d.yml", Kind: "proxy-image", PQStatus: pqUnknown}
	lich := Asset{Path: "cmd/lich-security/campaigns/x.go", Kind: kindTLSConfig, PQStatus: pqClassical}
	for name, tc := range map[string]struct {
		assets []Asset
		now    time.Time
		want   []string // one substring per fault
	}{
		"all covered":             {[]Asset{wg, good, lich}, day, nil},
		"a classical row, bare":   {[]Asset{wg, bare}, day, []string{"c.go"}},
		"a row nobody can tell":   {[]Asset{wg, dunno}, day, []string{"d.yml"}},
		"the entry covers none":   {[]Asset{good}, day, []string{"covers no row"}},
		"180 days: still good":    {[]Asset{wg}, time.Date(2027, 6, 13, 0, 0, 0, 0, time.UTC), nil},
		"a day more":              {[]Asset{wg}, time.Date(2027, 6, 14, 0, 0, 0, 0, time.UTC), []string{"last checked"}},
		"checked in the future":   {[]Asset{wg}, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), []string{"still to come"}},
		"bare, unused and at age": {[]Asset{bare}, time.Date(2028, 1, 1, 0, 0, 0, 0, time.UTC), []string{"c.go", "covers no row", "last checked"}},
	} {
		got := lintExceptions(tc.assets, list, tc.now)
		if len(got) != len(tc.want) {
			t.Errorf("%s: %v", name, got)
			continue
		}
		all := strings.Join(got, "\n")
		for _, w := range tc.want {
			if !strings.Contains(all, w) {
				t.Errorf("%s: no %q in %v", name, w, got)
			}
		}
	}
	out := withExceptions([]Asset{wg, good, bare}, list)
	if out[0].BumpTo != "a hybrid" || out[0].Watch != "a release" || out[1].BumpTo != "" || out[2].BumpTo != "" {
		t.Errorf("noted: %+v", out)
	}
}

// The shipped list: it loads, and every entry says something.
func TestShippedExceptions(t *testing.T) {
	b, err := os.ReadFile("../../compliance/crypto/exceptions.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if l, err := parseExceptions(b); err != nil || len(l) < 10 {
		t.Fatalf("%d entries, %v", len(l), err)
	}
}
