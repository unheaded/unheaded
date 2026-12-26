// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// artifactHead is the least registry that loads.
const artifactHead = `schema: unheaded.monitoring.expectations/v1
defaults:
  heartbeat_max_silence: 10m
  timer_factor: 2
  daily_max_silence: 26h
  ready_max_silence: 5m
  gap_max_age: 30d
  review_after: 90d
  host_up_limit: 14d
  ceilings: {scrape: 1d, series: 1d, unit: 1d, container: 1d, artifact: 30d, ready: 1d, page: 1d, log-source: 14d, volume: 1d, job: 14d, heartbeat: 1d, delivery: 3d, stated: 7d}
  volume: {below: 0.10, of: median, over: 7d, min_days: 4}
hosts:
  west: {warden: planned}
include:
  log_sources: config/monitoring/sources.yaml
expectations:
`

func artifactRow(name, rest string) string {
	r := "  - signal: west/artifact/" + name + "\n    host: west\n    kind: artifact\n" +
		"    absence: the document says something the tree does not\n    owner: stevie\n    runbook: wiki/Page.md#artifact\n"
	for _, l := range strings.Split(rest, "\n") {
		if l != "" {
			r += "    " + l + "\n"
		}
	}
	return r
}

// artifactTree writes a small repository and returns its root.
func artifactTree(t *testing.T, rows string, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	all := map[string]string{
		"config/monitoring/expectations.yaml": artifactHead + rows,
		"config/monitoring/sources.yaml":      "schema: unheaded.logging.sources/v1\nsources:\n  - {id: west/app, host: west, kind: journal-unit, match: app.service, retention: operational, max_silence: 6h, canary: logger, owner: architect, status: shipped}\n",
		"wiki/Page.md":                        "# Page\n\n## Artifact\n\ntext\n",
		"scripts/gen-list.sh":                 "#!/bin/sh\n",
		"docs/list.md":                        "list\n",
		"docs/copy.md":                        "list\n",
		"docs/story.md":                       "story\n",
		"cmd/tool/main.go":                    "package main\n",
	}
	for k, v := range files {
		all[k] = v
	}
	for name, text := range all {
		if text == "" {
			continue // left out on purpose
		}
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

const listRow = "match: docs/list.md\ngenerator: scripts/gen-list.sh\ninputs: [cmd/tool, docs/copy.md]\nmax_silence: 7d\ncompare: scripts/gen-list.sh --check"

// One line a row, every field in its place, and nothing a shell would trip on.
func TestArtifactsAreWrittenALineARow(t *testing.T) {
	root := artifactTree(t,
		artifactRow("list", listRow)+
			artifactRow("copy", "match: docs/copy.md\nmirrors: docs/list.md\nmax_silence: 1d")+
			artifactRow("keys", "match: configs/keys\nmax_silence: 7d\nstatus: \"waived: kept out of git\"\nsince: \"2026-12-01\"")+
			artifactRow("story", "match: docs/story.md\ninputs: [cmd/tool]\nmax_silence: 30d\nage_only: kept by hand from everything that happens")+
			"  - signal: west/unit/app\n    host: west\n    kind: unit\n    match: app.service\n    boot: enabled\n    absence: the application is down and nobody can log in\n    owner: stevie\n    runbook: wiki/Page.md#artifact\n",
		nil)
	code, out, errout := call("check", "--artifacts", "--root", root)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errout)
	}
	want := "west/artifact/copy\texpected\t86400\tdocs/copy.md\t-\tdocs/list.md\t-\t-\t-\n" +
		"west/artifact/keys\twaived\t0\tconfigs/keys\t-\t-\t-\t-\t-\n" +
		"west/artifact/list\texpected\t604800\tdocs/list.md\tscripts/gen-list.sh\t-\tscripts/gen-list.sh --check\tcmd/tool,docs/copy.md\t-\n" +
		"west/artifact/story\texpected\t2592000\tdocs/story.md\t-\t-\t-\tcmd/tool\tage\n"
	if out != want {
		t.Errorf("got:\n%s\nwant:\n%s", out, want)
	}
}

// What makes the list not worth judging: each is said and none is a pass.
func TestArtifactsRefused(t *testing.T) {
	unit := "  - signal: west/unit/app\n    host: west\n    kind: unit\n    match: app.service\n    boot: enabled\n    absence: the application is down and nobody can log in\n    owner: stevie\n    runbook: wiki/Page.md#artifact\n"
	for name, c := range map[string]struct {
		rows  string
		files map[string]string
		want  string
	}{
		"no artifact row at all": {unit, map[string]string{"scripts/gen-list.sh": ""}, "no artifact row"},
		"a generator with no row": {artifactRow("list", listRow), map[string]string{"scripts/sub/generate-other.py": "#!/usr/bin/env python3\n"},
			"scripts/sub/generate-other.py writes something, and no artifact row has generator: scripts/sub/generate-other.py"},
		"a row whose generator is gone": {artifactRow("list", strings.Replace(listRow, "generator: scripts/gen-list.sh", "generator: scripts/gen-gone.sh", 1)),
			map[string]string{"scripts/gen-list.sh": "", "scripts/keep.sh": "#!/bin/sh\n"}, "west/artifact/list: its generator scripts/gen-gone.sh is gone"},
		"a waived row whose generator is gone": {artifactRow("list", listRow) + artifactRow("keys", "match: configs/keys\ngenerator: scripts/gen-keys.sh\nstatus: \"waived: kept out of git\"\nsince: \"2026-12-01\""),
			nil, "west/artifact/keys: its generator scripts/gen-keys.sh is gone"},
		"a compare that is gone": {artifactRow("list", strings.Replace(listRow, "compare: scripts/gen-list.sh --check", "compare: scripts/cmp-gone.sh", 1)),
			nil, "west/artifact/list: scripts/cmp-gone.sh, which would compare it, is gone"},
		"a path with a comma": {artifactRow("list", strings.Replace(listRow, "docs/copy.md]", "\"docs/a,b.md\"]", 1)),
			map[string]string{"docs/a,b.md": "x\n"}, "west/artifact/list: \"docs/a,b.md\" holds a character the gate's lines cannot carry"},
		"a path with a space": {artifactRow("list", strings.Replace(listRow, "match: docs/list.md", "match: \"docs/my list.md\"", 1)),
			map[string]string{"docs/my list.md": "x\n"}, "holds a character the gate's lines cannot carry"},
		"a path that reads as an option": {artifactRow("list", strings.Replace(listRow, "match: docs/list.md", "match: \"-rf\"", 1)),
			map[string]string{"-rf": "x\n"}, "holds a character the gate's lines cannot carry"},
	} {
		root := artifactTree(t, c.rows, c.files)
		code, out, errout := call("check", "--artifacts", "--root", root)
		if code != 1 || !strings.Contains(errout, c.want) {
			t.Errorf("%s: exit %d, want 1 and %q\nstderr: %s", name, code, c.want, errout)
		}
		if out != "" {
			t.Errorf("%s: a list that does not hold still printed rows the gate would judge:\n%s", name, out)
		}
	}
}

// The repository's own rows load, and every expected one can be judged by
// something: inputs or a mirror to date it by.
func TestArtifactsOfTheRepository(t *testing.T) {
	code, out, errout := call("check", "--artifacts", "--root", repo)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errout)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) < 10 {
		t.Fatalf("%d artifact rows, the registry has more:\n%s", len(lines), out)
	}
	compared := 0
	for _, l := range lines {
		f := strings.Split(l, "\t")
		if len(f) != 9 {
			t.Fatalf("%d fields, want 9: %q", len(f), l)
		}
		// Every expected row has one way to be judged, and says which.
		if f[1] == "expected" && f[6] == "-" && f[8] != "age" && f[5] == "-" {
			t.Errorf("%s is expected and has no compare, no mirror and no age rule", f[0])
		}
		if f[1] == "expected" && f[5] == "-" && f[7] == "-" {
			t.Errorf("%s is expected and has neither inputs nor a mirror", f[0])
		}
		if f[6] != "-" {
			compared++
		}
	}
	if compared == 0 {
		t.Error("no row of the repository names a compare: every one could be satisfied by touching its file")
	}
}

// A registry that cannot be read is another answer than a list that does
// not hold: the gate has to tell "nothing was judged, it could not run" from
// a finding.
func TestArtifactsRegistryThatCannotBeRead(t *testing.T) {
	if code, out, errout := call("check", "--artifacts", "--root", repo, "--registry", "/nonexistent/expectations.yaml"); code != 3 || out != "" || errout == "" {
		t.Errorf("no registry: exit %d, want 3\nstdout: %s\nstderr: %s", code, out, errout)
	}
	root := artifactTree(t, "  - this is no row\n", nil)
	if code, _, _ := call("check", "--artifacts", "--root", root); code != 3 {
		t.Errorf("a registry that does not parse: exit %d, want 3", code)
	}
	// Without --artifacts the answer is what it was.
	if code, _, _ := call("check", "--root", repo, "--registry", "/nonexistent/expectations.yaml"); code != 1 {
		t.Errorf("check with no registry: exit %d, want 1", code)
	}
	// And a list that does not hold stays 1.
	root = artifactTree(t, artifactRow("list", listRow), map[string]string{"scripts/sub/generate-other.py": "#!/usr/bin/env python3\n"})
	if code, _, _ := call("check", "--artifacts", "--root", root); code != 1 {
		t.Errorf("a generator with no row: exit %d, want 1", code)
	}
}

func TestArtifactsTakesNoHost(t *testing.T) {
	if code, _, errout := call("check", "--artifacts", "--host", "west", "--root", repo); code != 2 || !strings.Contains(errout, "--host") {
		t.Errorf("exit %d: %s", code, errout)
	}
}
