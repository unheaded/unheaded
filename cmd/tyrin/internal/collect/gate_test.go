// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package collect

import (
	"reflect"
	"testing"
)

func TestDiff(t *testing.T) {
	r := scanFixture(t)
	known := map[string]bool{
		"Go_github.com-rs-zerolog":           true,
		"Go_github.com-gone-mod":             true,
		"Rust_crossbeam":                     true,
		"External_bpftool":                   true,
		"Foreign_IETF-RFC-texts":             true,
		"Outside_Anthropic-API":              true,
		"Dockerfile_FRR":                     true,
		"Browser_xterm":                      true,
		"Container_alpine":                   true,
		"GitHub_ossf-scorecard-action":       true,
		"Python_torch_raft-requirements.txt": true,
	}
	d := Diff(known, r)
	wantGone := []string{"GitHub_ossf-scorecard-action", "Go_github.com-gone-mod", "Python_torch_raft-requirements.txt", "Rust_crossbeam"}
	if !reflect.DeepEqual(d.Gone, wantGone) {
		t.Errorf("gone = %q, want %q", d.Gone, wantGone)
	}
	if len(d.Added) != len(r.Components)-2 {
		t.Errorf("added %d, want %d", len(d.Added), len(r.Components)-2)
	}
	for _, id := range d.Added {
		if known[id] {
			t.Errorf("known id %s reported added", id)
		}
	}
	if d := Diff(nil, nil); d.Added == nil || d.Gone == nil {
		t.Error("nil slices in empty drift")
	}
}

func TestCheck(t *testing.T) {
	res := &Result{Components: []Component{
		{ID: "Container_a", Ecosystem: EcoContainer, Name: "a", Occurrences: []Occurrence{
			{Path: "Dockerfile", Line: 2}, {Path: "Dockerfile", Line: 1, Pinned: true}}},
		{ID: "GitHub_o-r", Ecosystem: EcoGitHub, Name: "o/r", Occurrences: []Occurrence{
			{Path: ".github/workflows/a.yml", Line: 5, Version: "v1"}}},
		{ID: "Go_x", Ecosystem: EcoGo, Name: "x", Occurrences: []Occurrence{{Path: "go.mod", Line: 3}}},
		{ID: "Rust_y", Ecosystem: EcoRust, Name: "y", Occurrences: []Occurrence{{Path: "Cargo.toml", Line: 4}}},
	}}
	verdicts := map[string]string{"Go_x": "cut", "GitHub_o-r": "keep", "Rust_y": "maybe"}
	tests := []struct {
		name   string
		policy CheckPolicy
		want   []string
		failed bool
	}{
		{"cut only", CheckPolicy{}, []string{"error cut Go_x go.mod:3", "error bad-verdict Rust_y Cargo.toml:4"}, true},
		{"require verdict", CheckPolicy{RequireVerdict: true}, []string{
			"error no-verdict Container_a Dockerfile:1", "error no-verdict Container_a Dockerfile:2",
			"error cut Go_x go.mod:3", "error bad-verdict Rust_y Cargo.toml:4"}, true},
		{"warnings", CheckPolicy{WarnUnpinnedActions: true, WarnImageNoDigest: true}, []string{
			"error cut Go_x go.mod:3", "error bad-verdict Rust_y Cargo.toml:4",
			"warn image-no-digest Container_a Dockerfile:2", "warn action-unpinned GitHub_o-r .github/workflows/a.yml:5"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vs := Check(res, verdicts, tt.policy)
			got := []string{}
			for _, v := range vs {
				if v.Message == "" {
					t.Errorf("empty message: %+v", v)
				}
				got = append(got, string(v.Severity)+" "+v.Rule+" "+v.ID+" "+v.Where())
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %q\nwant %q", got, tt.want)
			}
			if Failed(vs) != tt.failed {
				t.Errorf("Failed = %v", !tt.failed)
			}
		})
	}
	if vs := Check(res, map[string]string{"Go_x": "keep", "Rust_y": "replace"}, CheckPolicy{WarnImageNoDigest: true}); Failed(vs) || len(vs) != 1 {
		t.Errorf("warn-only: %+v", vs)
	}
	if vs := Check(nil, nil, CheckPolicy{RequireVerdict: true}); vs == nil || len(vs) != 0 {
		t.Error("nil result")
	}
}
