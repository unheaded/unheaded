// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package collect

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func scanFixture(t *testing.T) *Result {
	t.Helper()
	r, err := Scan(fixtureRepo(t), Options{})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestScanFixture(t *testing.T) {
	r := scanFixture(t)
	want := []struct {
		id      string
		path    string
		line    int
		version string
		scope   string
		pinned  bool
	}{
		{"Go_github.com-rs-zerolog", "go.mod", 6, "v1.35.1", "", false},
		{"Go_golang.org-x-sys", "go.mod", 7, "v0.49.0", "", false},
		{"Go_github.com-rs-zerolog", "sub/go.mod", 5, "v1.34.0", "", false},
		{"Go_gopkg.in-yaml.v3", "go.mod", 8, "v3.0.1", "", false},
		{"Go_github.com-unheaded-doomgeneric", "go.mod", 10, "v0.0.0", "", false},
		{"Go_github.com-lib-pq", "go.mod", 15, "v1.12.3", "", false},
		{"Go_github.com-google-uuid", "sub/go.mod", 4, "v1.6.0", "", false},
		{"Rust_serde", "Cargo.toml", 8, "1.0", "workspace", false},
		{"Rust_serde", "cmd/a/Cargo.toml", 12, "workspace", "", false},
		{"Rust_tokio", "Cargo.toml", 9, "1.35", "workspace", false},
		{"Rust_tokio", "cmd/a/Cargo.toml", 10, "1", "", false},
		{"Rust_anyhow", "cmd/a/Cargo.toml", 11, "1.0", "", false},
		{"Rust_x25519-dalek", "cmd/a/Cargo.toml", 14, "2", "", false},
		{"Rust_hyper", "cmd/a/Cargo.toml", 15, "1.1", "", false},
		{"Rust_sled", "cmd/a/Cargo.toml", 16, "git+https://example.invalid/sled.git", "", false},
		{"Rust_clap", "cmd/a/Cargo.toml", 17, "4", "", false},
		{"Rust_aya", "cmd/a/Cargo.toml", 21, "0.13", "", false},
		{"Rust_tempfile", "cmd/a/Cargo.toml", 28, "3", "dev", false},
		{"Rust_tonic-build", "cmd/a/Cargo.toml", 31, "0.12", "build", false},
		{"Rust_libc", "cmd/a/Cargo.toml", 34, "0.2", "", false},
		{"Python_anthropic_raft-requirements.txt", "raft/requirements.txt", 2, "==0.84.0", "", false},
		{"Python_Flask_raft-requirements.txt", "raft/requirements.txt", 3, "==3.1.3", "", false},
		{"Python_requests_raft-requirements.txt", "raft/requirements.txt", 6, "==2.34.2", "", false},
		{"Python_numpy_raft-requirements.txt", "raft/requirements.txt", 7, "==2.4.3", "", false},
		{"Python_pkg_raft-requirements.txt", "raft/requirements.txt", 10, "@ https://example.invalid/pkg-1.0.tar.gz", "", false},
		{"Python_pytest_raft-requirements.txt", "raft/requirements.txt", 11, "==9.0.3", "", false},
		{"Python_certifi_.github-ci-python-requirements.in", ".github/ci-python/requirements.in", 1, ">=2026.10.19", "", false},
		{"Python_pytest_.github-ci-python-requirements.in", ".github/ci-python/requirements.in", 2, "==9.1.1", "", false},
		{"Container_docker-dockerfile", "docker/app/Dockerfile", 1, "1", "syntax", false},
		{"Container_golang", "docker/app/Dockerfile", 4, "${GO_VERSION}-bookworm", "from", false},
		{"Container_alpine", "docker/app/Dockerfile", 7, "3.24", "from", false},
		{"Container_alpine", ".github/workflows/ci.yml", 11, "3.24", "uses", false},
		{"Container_busybox", "docker/app/Dockerfile", 9, "1.36", "copy-from", false},
		{"Container_gcr.io-distroless-static-debian12", "docker/app/Dockerfile", 13, "nonroot", "from", true},
		{"Container_debian", "docker/app/Dockerfile", 14, "bookworm-slim", "from", false},
		{"Container_localhost:5000-team-img", "docker/app/Dockerfile", 15, "2", "from", false},
		{"Container_grafana-grafana", "docker-compose.yml", 3, "11.5.1", "compose", false},
		{"Container_postgres", "docker-compose.yml", 5, "16.15-alpine", "compose", false},
		{"Container_ghcr.io-open-webui-open-webui", "docker-compose.yml", 7, "main", "compose", false},
		{"GitHub_actions-checkout", ".github/workflows/ci.yml", 6, "11bd71901bbe5b1630ceea73d27597364c9af683", "uses", true},
		{"GitHub_actions-setup-go", ".github/workflows/ci.yml", 7, "v5", "uses", false},
		{"GitHub_github-codeql-action-upload-sarif", ".github/workflows/ci.yml", 9, "v3", "uses", false},
		{"GitHub_actions-cache", ".github/workflows/ci.yml", 12, "v4", "uses", false},
		{"GitHub_org-repo-.github-workflows-x.yml", ".github/workflows/ci.yml", 14, "main", "uses", false},
	}
	seen := map[string]int{}
	for _, w := range want {
		c, ok := r.Component(w.id)
		if !ok {
			t.Errorf("missing component %s", w.id)
			continue
		}
		found := false
		for _, o := range c.Occurrences {
			if o.Path == w.path && o.Line == w.line {
				found = true
				if o.Version != w.version || o.Scope != w.scope || o.Pinned != w.pinned {
					t.Errorf("%s %s:%d = %+v, want version %q scope %q pinned %v", w.id, w.path, w.line, o, w.version, w.scope, w.pinned)
				}
			}
		}
		if !found {
			t.Errorf("%s: no occurrence at %s:%d (have %+v)", w.id, w.path, w.line, c.Occurrences)
		}
		seen[w.id]++
	}
	for _, c := range r.Components {
		if seen[c.ID] != len(c.Occurrences) {
			t.Errorf("component %s: %d occurrences, test expects %d", c.ID, len(c.Occurrences), seen[c.ID])
		}
	}
	for _, id := range []string{
		"Go_github.com-mattn-go-isatty", "Go_golang.org-x-text", "Go_example.com-local",
		"Go_github.com-unheaded-unheaded", "Go_github.com-unheaded-unheaded-sub", "Go_github.com-should-not-appear",
		"Rust_not-appear", "Rust_own", "Rust_fake", "Rust_dalek", "Python_not-appear_node_modules-y-requirements.txt",
		"Container_scratch", "Container_build", "GitHub_actions-not-a-workflow",
	} {
		if _, ok := r.Component(id); ok {
			t.Errorf("unexpected component %s", id)
		}
	}
	wantRep := []Replace{
		{Path: "go.mod", Line: 19, Old: "github.com/unheaded/doomgeneric", New: "../projects/doomgeneric/unheaded", Local: true, OutsideRoot: true},
		{Path: "go.mod", Line: 22, Old: "example.com/local", New: "./local", Local: true},
		{Path: "go.mod", Line: 23, Old: "golang.org/x/sys", OldVersion: "v0.49.0", New: "golang.org/x/sys", NewVersion: "v0.50.0"},
	}
	if !reflect.DeepEqual(r.Replaces, wantRep) {
		t.Errorf("replaces = %+v\nwant %+v", r.Replaces, wantRep)
	}
	wantWarn := []Warning{
		{Path: "docker/app/Dockerfile", Line: 16, Msg: "image name with unresolved variable skipped"},
		{Path: "raft/requirements.txt", Line: 4, Msg: `"other.txt" is not read: its name is not that of a requirements file`},
		{Path: "raft/requirements.txt", Line: 9, Msg: "bare URL requirement skipped"},
		{Path: "raft/requirements.txt", Line: 12, Msg: "unparsed requirement"},
	}
	if !reflect.DeepEqual(r.Warnings, wantWarn) {
		t.Errorf("warnings = %+v\nwant %+v", r.Warnings, wantWarn)
	}
	for _, f := range r.Files {
		for _, bad := range []string{"vendor/", "node_modules/", "target/", "testdata/", "notworkflow"} {
			if strings.Contains(f, bad) {
				t.Errorf("parsed skipped file %s", f)
			}
		}
	}
}

func TestScanStableJSON(t *testing.T) {
	a, err := json.Marshal(scanFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(scanFixture(t))
	if string(a) != string(b) {
		t.Fatal("scan output not stable")
	}
	empty, err := Scan(t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	j, _ := json.Marshal(empty)
	if want := `{"files":[],"components":[],"replaces":[],"warnings":[]}`; string(j) != want {
		t.Fatalf("empty = %s, want %s", j, want)
	}
}

// TestSeedIDScheme rebuilds every seed ID in a scannable section from its
// name (and path, for Python) and checks the fixture's IDs against the seed.
func TestSeedIDScheme(t *testing.T) {
	b, err := os.ReadFile("../verdict/seed/items.json")
	if err != nil {
		t.Fatal(err)
	}
	var seed struct {
		Items []struct{ ID, Name, Where, Sec string }
	}
	if err := json.Unmarshal(b, &seed); err != nil {
		t.Fatal(err)
	}
	ecos := map[string]Ecosystem{"Go_": EcoGo, "Rust_": EcoRust, "Python_": EcoPython, "Container_": EcoContainer, "GitHub_": EcoGitHub}
	known := map[string]bool{}
	n := 0
	for _, it := range seed.Items {
		known[it.ID] = true
		pre, _, _ := strings.Cut(it.ID, "_")
		e, ok := ecos[pre+"_"]
		if !ok {
			if Scannable(it.ID) {
				t.Errorf("%s: Scannable but no ecosystem", it.ID)
			}
			continue
		}
		n++
		if got := makeID(e, it.Name, it.Where); got != it.ID {
			t.Errorf("seed %q (%s): rebuilt %q", it.ID, it.Sec, got)
		}
		if !safeName(it.Name) {
			t.Errorf("seed name %q rejected by safeName", it.Name)
		}
	}
	if n != 178 {
		t.Errorf("checked %d scannable seed items, want 178", n)
	}
	for _, id := range []string{
		"Go_github.com-rs-zerolog", "Go_gopkg.in-yaml.v3", "Go_github.com-unheaded-doomgeneric",
		"Rust_tokio", "Rust_x25519-dalek", "Rust_tonic-build",
		"Python_Flask_raft-requirements.txt", "Python_numpy_raft-requirements.txt", "Python_certifi_.github-ci-python-requirements.in",
		"Container_alpine", "Container_golang", "Container_gcr.io-distroless-static-debian12", "Container_ghcr.io-open-webui-open-webui",
		"GitHub_actions-checkout", "GitHub_github-codeql-action-upload-sarif",
	} {
		if _, ok := scanFixture(t).Component(id); !ok {
			t.Errorf("fixture lacks %s", id)
		}
		if !known[id] {
			t.Errorf("seed lacks %s", id)
		}
	}
}

// parse runs one parser over content as if read from p.
func parse(p, content string) *Result {
	s := &scanner{opts: Options{}.withDefaults(), modules: map[string]bool{}, goLocal: map[string]map[string]bool{}}
	lines := s.lines(p, []byte(content))
	switch classify(p) {
	case kindGoMod:
		s.parseGoMod(p, lines)
	case kindCargo:
		s.parseCargo(p, lines)
	case kindPython:
		s.parsePython(p, lines)
	case kindDockerfile:
		s.parseDockerfile(p, lines)
	case kindCompose:
		s.parseCompose(p, lines)
	case kindWorkflow:
		s.parseWorkflow(p, lines)
	}
	return s.result()
}

// summary renders components as "id@version:line" for compact comparison.
func summary(r *Result) []string {
	out := []string{}
	for _, c := range r.Components {
		for _, o := range c.Occurrences {
			out = append(out, c.ID+"@"+o.Version+":"+strconv.Itoa(o.Line))
		}
	}
	return out
}

func TestParsers(t *testing.T) {
	tests := []struct {
		name, path, in string
		want           []string
	}{
		{"go single", "go.mod", "require a.io/b v1.0.0\n", []string{"Go_a.io-b@v1.0.0:1"}},
		{"go indirect block", "go.mod", "require (\n a.io/b v1 // indirect\n c.io/d v2\n)\n", []string{"Go_c.io-d@v2:3"}},
		{"go block without a space", "go.mod", "require(\n a.io/b v1\n)\nreplace(\n c.io/d => e.io/f v2\n)\n", []string{"Go_a.io-b@v1:2", "Go_e.io-f@v2:5"}},
		{"go tabs", "go.mod", "require\t(\n\ta.io/b\tv1\n)\nrequire\tc.io/d\tv2\n", []string{"Go_a.io-b@v1:2", "Go_c.io-d@v2:4"}},
		{"go malformed", "go.mod", "require a.io/b\n", []string{}},
		{"go unsafe name", "go.mod", "require a.io/$(x) v1\n", []string{}},
		{"go other blocks", "go.mod", "exclude (\n a.io/b v1\n)\nretract v1.0.0\ntool a.io/c\n", []string{}},
		{"rust inline", "Cargo.toml", "[dependencies]\na = { version = \"1\", default-features = false }\n", []string{"Rust_a@1:2"}},
		{"rust dotted", "Cargo.toml", "[dependencies]\na.version = \"2\"\na.features = [\"x\"]\n", []string{"Rust_a@2:2"}},
		{"rust ws inline", "Cargo.toml", "[dev-dependencies]\na = { workspace = true }\n", []string{"Rust_a@workspace:2"}},
		{"rust path skipped", "Cargo.toml", "[dependencies]\na = { path = \"x\", version = \"1\" }\n", []string{}},
		{"rust other table", "Cargo.toml", "[features]\ndefault = [\"a\"]\n[package.metadata.x]\nb = \"1\"\n", []string{}},
		{"rust target ws", "Cargo.toml", "[target.x86_64-unknown-linux-gnu.build-dependencies]\ncc = \"1\"\n", []string{"Rust_cc@1:2"}},
		{"rust escaped", "Cargo.toml", "[dependencies]\na = \"1\\\"\"\n", []string{"Rust_a@1\":2"}},
		{"rust bad header", "Cargo.toml", "[dependencies\na = \"1\"\n", []string{}},
		{"py specs", "requirements.txt", "a>=1,<2\nb~=3.0\nc\nd===1\n", []string{"Python_a_requirements.txt@>=1,<2:1", "Python_b_requirements.txt@~=3.0:2", "Python_c_requirements.txt@:3", "Python_d_requirements.txt@===1:4"}},
		{"py hash inline", "requirements-dev.in", "a==1 --hash=sha256:00\n", []string{"Python_a_requirements-dev.in@==1:1"}},
		{"py url fragment", "requirements.txt", "a==1#not-a-comment\n", []string{"Python_a_requirements.txt@==1#not-a-comment:1"}},
		{"docker args", "Dockerfile.prod", "ARG R=ghcr.io/x\nFROM ${R}/img:1\n", []string{"Container_ghcr.io-x-img@1:2"}},
		{"docker whole ref", "Dockerfile", "ARG B=alpine:3.24\nFROM $B\n", []string{"Container_alpine@3.24:2"}},
		{"docker cont", "Dockerfile", "FROM \\\n  nginx:1.25\n", []string{"Container_nginx@1.25:1"}},
		{"docker lower as", "x.dockerfile", "FROM a:1 as Base\nFROM base\n", []string{"Container_a@1:1"}},
		{"compose", "compose.yaml", "services:\n  a:\n    image: 'redis:7'\n", []string{"Container_redis@7:3"}},
		{"compose tag var", "docker-compose.prod.yml", "image: nginx:${TAG:-1}\n", []string{"Container_nginx@${TAG:-1}:1"}},
		{"gha bad", ".github/workflows/a.yaml", "- uses: noslash@v1\n- uses: a/b\n- uses: a/b@${{ x }}\n", []string{}},
		{"gha upper sha", ".github/workflows/a.yml", "- uses: a/b@ABCDEF0123456789ABCDEF0123456789ABCDEF01\n", []string{"GitHub_a-b@ABCDEF0123456789ABCDEF0123456789ABCDEF01:1"}},
		{"crlf bom", "requirements.txt", "\xef\xbb\xbfa==1\r\nb==2\r\n", []string{"Python_a_requirements.txt@==1:1", "Python_b_requirements.txt@==2:2"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := summary(parse(tt.path, tt.in))
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSplitImage(t *testing.T) {
	tests := []struct{ in, name, tag, digest string }{
		{"alpine", "alpine", "", ""},
		{"alpine:3", "alpine", "3", ""},
		{"a/b:1@sha256:ff", "a/b", "1", "sha256:ff"},
		{"host:5000/a", "host:5000/a", "", ""},
		{"host:5000/a:2", "host:5000/a", "2", ""},
		{"${R:-x}/a", "${R:-x}/a", "", ""},
		{"a:${T:-1}", "a", "${T:-1}", ""},
	}
	for _, tt := range tests {
		n, tg, d := splitImage(tt.in)
		if n != tt.name || tg != tt.tag || d != tt.digest {
			t.Errorf("splitImage(%q) = %q %q %q", tt.in, n, tg, d)
		}
	}
}

func TestEscapesRoot(t *testing.T) {
	tests := []struct {
		dir, rel string
		want     bool
	}{
		{".", "./x", false},
		{".", "../x", true},
		{"a/b", "../../x", false},
		{"a/b", "../../../x", true},
		{".", "/abs", true},
		{"a", `..\..\x`, true},
	}
	for _, tt := range tests {
		if got := escapesRoot(tt.dir, tt.rel); got != tt.want {
			t.Errorf("escapesRoot(%q,%q) = %v", tt.dir, tt.rel, got)
		}
	}
}

func write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestHostileInput(t *testing.T) {
	outside := t.TempDir()
	write(t, filepath.Join(outside, "go.mod"), "require evil.io/x v1\n")
	write(t, filepath.Join(outside, "sub", "go.mod"), "require evil.io/y v1\n")
	root := t.TempDir()
	if err := os.Symlink(filepath.Join(outside, "go.mod"), filepath.Join(root, "go.mod")); err != nil {
		t.Skip("symlinks unsupported:", err)
	}
	if err := os.Symlink(filepath.Join(outside, "sub"), filepath.Join(root, "linked")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, "big", "requirements.txt"), strings.Repeat("a==1\n", 100))
	write(t, filepath.Join(root, "long", "requirements.txt"), "b==1\n"+strings.Repeat("x", 300)+"\nc==1\n")
	write(t, filepath.Join(root, "bin", "requirements.txt"), "d==1\x00\n\xff\xfe==1\ne==1\n")
	r, err := Scan(root, Options{MaxFileBytes: 400, MaxLineBytes: 200})
	if err != nil {
		t.Fatal(err)
	}
	got := summary(r)
	want := []string{"Python_b_long-requirements.txt@==1:1", "Python_c_long-requirements.txt@==1:3", "Python_e_bin-requirements.txt@==1:3"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if len(r.Warnings) != 4 {
		t.Errorf("warnings = %+v, want 4 (big, long, NUL, bad UTF-8)", r.Warnings)
	}
}

func TestScanLimits(t *testing.T) {
	if _, err := Scan(fixtureRepo(t), Options{MaxFiles: 2}); !errors.Is(err, ErrLimit) {
		t.Errorf("MaxFiles: err = %v", err)
	}
	if _, err := Scan(fixtureRepo(t), Options{MaxEntries: 3}); !errors.Is(err, ErrLimit) {
		t.Errorf("MaxEntries: err = %v", err)
	}
	if _, err := Scan(filepath.Join(t.TempDir(), "missing"), Options{}); err == nil {
		t.Error("missing root: no error")
	}
}

// fixtureRepo unpacks testdata/repo.fixture ("=== path" sections) into a
// temporary directory and returns it. The sample manifests live in one file
// so the repository's own gates do not take them for real ones.
func fixtureRepo(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "repo.fixture"))
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "repo")
	var cur *os.File
	closeCur := func() {
		if cur != nil {
			if err := cur.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, line := range strings.SplitAfter(string(data), "\n") {
		if rel, ok := strings.CutPrefix(line, "=== "); ok {
			closeCur()
			p := filepath.Join(root, filepath.FromSlash(strings.TrimSuffix(rel, "\n")))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if cur, err = os.Create(p); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if cur == nil {
			continue // the header comment
		}
		if _, err := cur.WriteString(line); err != nil {
			t.Fatal(err)
		}
	}
	closeCur()
	return root
}
