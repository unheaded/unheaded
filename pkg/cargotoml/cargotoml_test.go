// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package cargotoml

import (
	"reflect"
	"strings"
	"testing"
)

const manifest = `[package]
name = "demo"   # not a dependency
description = """
[dependencies]
not = "a table"
"""

[dependencies]
serde = "1.0" # a comment
tokio = { version = "1", features = ["rt", "macros"], default-features = false }
rustls = { version = "0.23", optional = true, features = ['ring'] }
local = { path = "../local" }
new-name = { package = "old-name", version = "2" }
anyhow.workspace = true
sled = { git = "https://example.invalid/sled.git" }

[dependencies.clap]
version = "4"
features = [
    "derive",
    "env",
]

[dev-dependencies]
tempfile = "3"

[build-dependencies]
cc = "1"

[target.'cfg(unix)'.dependencies]
libc = "0.2"

[workspace.dependencies]
bytes = "1.5"

[features]
default = ["x"]
`

func byName(deps []Dep) map[string]Dep {
	m := map[string]Dep{}
	for _, d := range deps {
		m[d.Name] = d
	}
	return m
}

func TestDependencies(t *testing.T) {
	deps, warns := Dependencies(Lines([]byte(manifest)))
	if len(warns) != 0 {
		t.Fatalf("warnings: %+v", warns)
	}
	m := byName(deps)
	if _, ok := m["not"]; ok {
		t.Fatal("read a key inside a multi-line string")
	}
	if _, ok := m["default"]; ok {
		t.Fatal("read [features] as a dependency table")
	}
	for _, c := range []struct {
		name string
		want Dep
	}{
		{"serde", Dep{Name: "serde", Version: "1.0", DefaultFeatures: true, Table: "dependencies", Line: 9}},
		{"tokio", Dep{Name: "tokio", Version: "1", Features: []string{"rt", "macros"}, Table: "dependencies", Line: 10}},
		{"rustls", Dep{Name: "rustls", Version: "0.23", Optional: true, DefaultFeatures: true, Features: []string{"ring"}, Table: "dependencies", Line: 11}},
		{"local", Dep{Name: "local", Path: "../local", DefaultFeatures: true, Table: "dependencies", Line: 12}},
		{"new-name", Dep{Name: "new-name", Package: "old-name", Version: "2", DefaultFeatures: true, Table: "dependencies", Line: 13}},
		{"anyhow", Dep{Name: "anyhow", Workspace: true, DefaultFeatures: true, Table: "dependencies", Line: 14}},
		{"sled", Dep{Name: "sled", Git: "https://example.invalid/sled.git", DefaultFeatures: true, Table: "dependencies", Line: 15}},
		{"clap", Dep{Name: "clap", Version: "4", Features: []string{"derive", "env"}, DefaultFeatures: true, Table: "dependencies", Line: 17}},
		{"tempfile", Dep{Name: "tempfile", Version: "3", DefaultFeatures: true, Table: "dev-dependencies", Line: 25}},
		{"cc", Dep{Name: "cc", Version: "1", DefaultFeatures: true, Table: "build-dependencies", Line: 28}},
		{"libc", Dep{Name: "libc", Version: "0.2", DefaultFeatures: true, Table: "dependencies", Target: "cfg(unix)", Line: 31}},
		{"bytes", Dep{Name: "bytes", Version: "1.5", DefaultFeatures: true, Table: "workspace.dependencies", Line: 34}},
	} {
		if got := m[c.name]; !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s:\n got  %+v\n want %+v", c.name, got, c.want)
		}
	}
	if len(deps) != 12 {
		t.Errorf("%d dependencies, want 12", len(deps))
	}
	if got := m["new-name"].Crate(); got != "old-name" {
		t.Errorf("Crate() %q", got)
	}
}

// What it cannot read is reported with its line, not guessed.
func TestDependenciesWarns(t *testing.T) {
	for _, c := range []struct {
		name, src string
		line      int
	}{
		{"key with no value", "[dependencies]\n= \"1\"\n", 2},
		{"key ends in a dot", "[dependencies]\nx. = \"1\"\n", 2},
		{"empty part", "[dependencies]\n\"\".x = \"1\"\n", 2},
		{"unclosed quote in a key", "[dependencies.\"x]\n", 1},
		{"character in a key", "[dependencies]\nx@1 = \"1\"\n", 2},
		{"inline table with a bad string", "[dependencies]\nx = { version = \"1\\q\" }\n", 2},
		{"inline table with a bad key", "[dependencies]\nx = { a b = \"1\" }\n", 2},
		{"inline table with no equals", "[dependencies]\nx = { version }\n", 2},
		{"text after a string", "[dependencies]\nx = '1' '2'\n", 2},
		{"text after a table", "[dependencies]\nx = { version = \"1\" } y\n", 2},
		{"too long", "[dependencies]\nx = {\n" + strings.Repeat("a", maxPendingBytes+1) + "\n", 2},
		{"unclosed value", "[dependencies]\nok = \"1\"\nbroken = { version = \"1\"\n", 3},
		{"bad header", "[dependencies\nx = \"1\"\n", 1},
		{"bad value", "[dependencies]\nx = 1 2\n", 2},
		{"bad key", "[dependencies]\nx y = \"1\"\n", 2},
		{"no equals", "[dependencies]\nserde\n", 2},
		{"inline dependencies", "dependencies = { serde = \"1\" }\n[package]\nname = \"x\"\n", 1},
		{"dotted dependencies", "[package]\nname = \"x\"\n[target.x]\ndependencies.serde = \"1\"\n", 4},
		{"workspace dependencies", "[workspace]\ndependencies.serde = \"1\"\n", 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, warns := Dependencies(Lines([]byte(c.src)))
			if len(warns) != 1 || warns[0].Line != c.line {
				t.Fatalf("warnings %+v, want one on line %d", warns, c.line)
			}
		})
	}
}

func TestLock(t *testing.T) {
	src := `version = 3

[[package]]
name = "demo"
version = "0.1.0"
dependencies = [
 "rustls",
]

[[package]]
name = "rustls"
version = "0.23.5"
source = "registry+https://github.com/rust-lang/crates.io-index"
checksum = "abc"

[[package]]
name = "sled"
version = "0.34.7"
source = "git+https://example.invalid/sled.git#deadbeef"

[metadata]
name = "not-a-package"
version = "9"
`
	got := Lock(Lines([]byte(src)))
	want := []Package{
		{"demo", "0.1.0", ""},
		{"rustls", "0.23.5", "registry+https://github.com/rust-lang/crates.io-index"},
		{"sled", "0.34.7", "git+https://example.invalid/sled.git#deadbeef"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}

// Text that looks like a dependency table and is not one, between two that are.
func TestDependenciesPassesOverTheRest(t *testing.T) {
	src := `[dependencies]
a = "1"
note = '''
z1 = "9"
'''
b-2_X = { version = "2", extra = { z2 = "9" }, features = ["f", ] }

[package]
keywords = [
  "x", # ]
  "y"]
exclude = [["n"],
  ["m"]]
[[bin]]
z3 = "9"
[dependencies.c.metadata]
z4 = "9"
[workspace.package]
z5 = "9"
[target.'cfg(any())'.dev-dependencies]
"q.uoted" = '3' # "
`
	deps, warns := Dependencies(Lines([]byte("\xef\xbb\xbf" + strings.ReplaceAll(src, "\n", "\r\n"))))
	if len(warns) != 0 {
		t.Errorf("warnings: %+v", warns)
	}
	want := []Dep{
		{Name: "a", Version: "1", DefaultFeatures: true, Table: "dependencies", Line: 2},
		{Name: "b-2_X", Version: "2", Features: []string{"f"}, DefaultFeatures: true, Table: "dependencies", Line: 6},
		{Name: "q.uoted", Version: "3", DefaultFeatures: true, Table: "dev-dependencies", Target: "cfg(any())", Line: 21},
	}
	if !reflect.DeepEqual(deps, want) {
		t.Errorf("got  %+v\nwant %+v", deps, want)
	}
}

func TestLockPassesOverTheRest(t *testing.T) {
	got := Lock(Lines([]byte(`name = "before"
version = "4"
[[package]]
name = "a"
version = "1"
source = 7
junk
[metadata]
name = "b"
version = "2"
[[package]]
name = "no-version"
`)))
	if want := []Package{{Name: "a", Version: "1"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}
