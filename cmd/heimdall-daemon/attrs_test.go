// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"unheaded/pkg/enkrateia"
)

func manifestWith(t *testing.T, spec string) (*MjolnirManifest, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "m.yaml")
	if err := os.WriteFile(p, []byte("kind: BaselineManifest\nspec:\n"+spec), 0o600); err != nil {
		t.Fatal(err)
	}
	return LoadManifest(p, Trust{AllowUnsigned: true})
}

// What a manifest names is checked or refused: a list of packages looked like
// a check nobody made, and a mode nobody can read would never match.
func TestLoadManifest_WhatIsNotCheckedIsRefused(t *testing.T) {
	const file = "  files:\n    - path: /etc/passwd\n      sha256: \"00\"\n"
	if _, err := manifestWith(t, file+"  packages:\n    - name: bash\n"); !errors.Is(err, ErrPackages) || !strings.Contains(err.Error(), "not checked yet") {
		t.Errorf("packages: %v, want ErrPackages", err)
	}
	for line, ok := range map[string]bool{
		`mode: "0644"`: true, `mode: 0644`: true, `mode: "644"`: true, `mode: "4755"`: true, `mode: "04755"`: true,
		`mode: "0888"`: false, `mode: "rw-r--r--"`: false, `mode: "44"`: false, `mode: "104755"`: false,
		`owner: root`: true, `owner: "root:root"`: true, `owner: "0:0"`: true, `owner: "_a-b.c$:x"`: true,
		`owner: ":root"`: false, `owner: "root:"`: false, `owner: "a:b:c"`: false, `owner: "a b"`: false,
	} {
		if _, err := manifestWith(t, file+"      "+line+"\n"); (err == nil) != ok {
			t.Errorf("%s: %v", line, err)
		}
	}
}

// The example is what people start from: it must load.
func TestLoadManifest_TheExampleLoads(t *testing.T) {
	m, err := LoadManifest("../../references/baseline/mjolnir.example.yaml", Trust{AllowUnsigned: true})
	if err != nil || len(m.Spec.Files) == 0 || m.Spec.Files[0].Mode == "" || m.Spec.Files[0].Owner == "" {
		t.Fatalf("%+v %v", m, err)
	}
}

// A file with the right content and another mode or owner is drift, said once
// for each state by the event-driven scan and at every periodic one.
func TestScan_ModeAndOwner(t *testing.T) {
	file := filepath.Join(t.TempDir(), "watched.conf")
	if err := os.WriteFile(file, []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sum, _, err := hashFile(file)
	if err != nil {
		t.Fatal(err)
	}
	uid, gid := os.Getuid(), os.Getgid()
	scan := func(extra string) *Heimdall {
		t.Helper()
		m, err := manifestWith(t, fmt.Sprintf("  files:\n    - path: %s\n      sha256: %s\n%s", file, sum, extra))
		if err != nil {
			t.Fatal(err)
		}
		h := &Heimdall{nodeID: "n", manifest: m, aggregator: enkrateia.NewAggregator(8)}
		h.ScanFiles()
		return h
	}
	for _, c := range []struct{ extra, want string }{
		{"", ""},
		{"      mode: \"0600\"\n", ""},
		{"      mode: \"600\"\n", ""},
		{"      mode: \"0644\"\n", "mode 0600, want 0644"},
		{"      mode: \"4600\"\n", "mode 0600, want 4600"},
		{fmt.Sprintf("      owner: \"%d:%d\"\n", uid, gid), ""},
		{fmt.Sprintf("      owner: \"%d\"\n", uid+1), fmt.Sprintf("owner uid %d, want %d", uid, uid+1)},
		{fmt.Sprintf("      owner: \"%d:%d\"\n", uid, gid+1), fmt.Sprintf("group gid %d, want %d", gid, gid+1)},
		{"      owner: no-such-user-here\n", fmt.Sprintf("owner uid %d, want no-such-user-here", uid)},
	} {
		h := scan(c.extra)
		if c.want == "" {
			if n := len(h.aggregator.Alerts()); n != 0 {
				t.Errorf("%q: %d alerts, want none", c.extra, n)
			}
			continue
		}
		if n := len(h.aggregator.Alerts()); n != 1 {
			t.Errorf("%q: %d alerts, want 1", c.extra, n)
			continue
		}
		a := <-h.aggregator.Alerts()
		if r := h.driftRecord(a); r.Kind != "attributes" || r.Detail != c.want || !strings.Contains(a.Message, c.want) {
			t.Errorf("%q: %+v, line %q; want attributes, %q", c.extra, r, a.Message, c.want)
		}
	}
	if uid != 0 {
		h := scan("      owner: root\n")
		if n := len(h.aggregator.Alerts()); n != 1 {
			t.Errorf("a file of uid %d where root is named: %d alerts", uid, n)
		}
	}

	h := scan("      mode: \"0600\"\n")
	for i, mode := range []os.FileMode{0o600, 0o644, 0o644, 0o600 | os.ModeSetuid, 0o600} {
		if err := os.Chmod(file, mode); err != nil {
			t.Fatal(err)
		}
		h.ScanChanged()
		if n, want := len(h.aggregator.Alerts()), []int{0, 1, 1, 2, 2}[i]; n != want {
			t.Errorf("after mode %v: %d alerts, want %d", mode, n, want)
		}
	}
}
