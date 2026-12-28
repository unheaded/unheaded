// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package collect scans a repository checkout for direct third-party
// dependencies (ADR-113 phase 1) and evaluates them against verdicts for the
// CI gate (ADR-113 phase 5): tyrin scan and tyrin check.
//
// Input is treated as hostile: files are opened through os.Root, symlinks
// are skipped, file sizes and line lengths are bounded, and nothing is
// executed.
package collect

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
	"unicode/utf8"
)

// Ecosystem names a dependency source the collector understands.
type Ecosystem string

const (
	EcoGo        Ecosystem = "go"
	EcoRust      Ecosystem = "rust"
	EcoPython    Ecosystem = "python"
	EcoContainer Ecosystem = "container"
	EcoGitHub    Ecosystem = "github"
)

// idPrefix maps each ecosystem to the seed inventory ID prefix.
var idPrefix = map[Ecosystem]string{
	EcoGo:        "Go_",
	EcoRust:      "Rust_",
	EcoPython:    "Python_",
	EcoContainer: "Container_",
	EcoGitHub:    "GitHub_",
}

// Defaults for Options.
const (
	DefaultMaxFileBytes = 4 << 20
	DefaultMaxLineBytes = 8 << 10
	DefaultMaxFiles     = 20000
	DefaultMaxEntries   = 500000
	maxIDBytes          = 200 // matches verdict.MaxIDBytes
)

// ErrLimit is returned when a scan exceeds Options.MaxFiles or MaxEntries.
var ErrLimit = errors.New("scan limit exceeded")

// Options bounds a scan. Zero values take the defaults.
type Options struct {
	MaxFileBytes int64    // manifests larger than this are skipped with a warning
	MaxLineBytes int      // longer lines are skipped with a warning
	MaxFiles     int      // manifest files parsed before ErrLimit
	MaxEntries   int      // directory entries visited before ErrLimit
	SkipDirs     []string // extra directory names to skip
}

func (o Options) withDefaults() Options {
	if o.MaxFileBytes <= 0 {
		o.MaxFileBytes = DefaultMaxFileBytes
	}
	if o.MaxLineBytes <= 0 {
		o.MaxLineBytes = DefaultMaxLineBytes
	}
	if o.MaxFiles <= 0 {
		o.MaxFiles = DefaultMaxFiles
	}
	if o.MaxEntries <= 0 {
		o.MaxEntries = DefaultMaxEntries
	}
	return o
}

// Finding is one dependency reference at one place in the tree.
type Finding struct {
	ID        string    `json:"id"`
	Ecosystem Ecosystem `json:"ecosystem"`
	Name      string    `json:"name"`
	Version   string    `json:"version,omitempty"`
	Path      string    `json:"path"` // repo-relative, slash form
	Line      int       `json:"line"`
	Scope     string    `json:"scope,omitempty"`  // rust: dev|build|workspace; container: from|copy-from|mount-from|syntax|compose|uses|container|service; github: uses; go: replace
	Digest    string    `json:"digest,omitempty"` // container: @sha256:...
	Pinned    bool      `json:"pinned"`           // github: ref is a 40-hex SHA; container: has digest
}

// Occurrence is a Finding without the component-level fields.
type Occurrence struct {
	Path    string `json:"path"`
	Line    int    `json:"line"`
	Version string `json:"version,omitempty"`
	Scope   string `json:"scope,omitempty"`
	Digest  string `json:"digest,omitempty"`
	Pinned  bool   `json:"pinned"`
}

// Component is every occurrence of one inventory ID.
type Component struct {
	ID          string       `json:"id"`
	Ecosystem   Ecosystem    `json:"ecosystem"`
	Name        string       `json:"name"`
	Versions    []string     `json:"versions"` // unique, sorted
	Occurrences []Occurrence `json:"occurrences"`
}

// Replace is a go.mod replace directive.
type Replace struct {
	Path        string `json:"path"`
	Line        int    `json:"line"`
	Old         string `json:"old"`
	OldVersion  string `json:"old_version,omitempty"`
	New         string `json:"new"`
	NewVersion  string `json:"new_version,omitempty"`
	Local       bool   `json:"local"`        // New is a filesystem path
	OutsideRoot bool   `json:"outside_root"` // local path resolves outside the scan root
}

// Warning is a skipped file or line, or an unparseable reference.
type Warning struct {
	Path string `json:"path"`
	Line int    `json:"line,omitempty"`
	Msg  string `json:"msg"`
}

// Result is the output of Scan. All slices are sorted for stable JSON.
type Result struct {
	Files      []string    `json:"files"` // manifests parsed
	Components []Component `json:"components"`
	Replaces   []Replace   `json:"replaces"`
	Warnings   []Warning   `json:"warnings"`
}

// Component returns the component with id.
func (r *Result) Component(id string) (Component, bool) {
	i := sort.Search(len(r.Components), func(i int) bool { return r.Components[i].ID >= id })
	if i < len(r.Components) && r.Components[i].ID == id {
		return r.Components[i], true
	}
	return Component{}, false
}

var defaultSkipDirs = []string{".git", "vendor", "node_modules", "target", "testdata"}

type fileKind int

const (
	kindNone fileKind = iota
	kindGoMod
	kindCargo
	kindPython
	kindDockerfile
	kindCompose
	kindWorkflow
)

// classify picks a parser from a slash-form repo-relative path.
func classify(p string) fileKind {
	base := path.Base(p)
	lower := strings.ToLower(base)
	ext := path.Ext(lower)
	switch {
	case base == "go.mod":
		return kindGoMod
	case base == "Cargo.toml":
		return kindCargo
	case strings.HasPrefix(lower, "requirements") && (ext == ".txt" || ext == ".in"):
		return kindPython
	case strings.HasPrefix(lower, "dockerfile") || strings.HasSuffix(lower, ".dockerfile") ||
		strings.HasPrefix(lower, "containerfile"):
		return kindDockerfile
	case (strings.HasPrefix(lower, "docker-compose") || strings.HasPrefix(lower, "compose.")) &&
		(ext == ".yml" || ext == ".yaml"):
		return kindCompose
	case path.Dir(p) == ".github/workflows" && (ext == ".yml" || ext == ".yaml"):
		return kindWorkflow
	}
	return kindNone
}

// besides is the path of a file that p names relative to itself.
func besides(p, name string) string { return path.Join(path.Dir(p), name) }

// scanner holds per-scan state.
type scanner struct {
	opts     Options
	findings []Finding
	replaces []Replace
	warns    []Warning
	files    []string
	modules  map[string]bool // module paths declared by go.mod files in the tree
	goLocal  map[string]map[string]bool
}

func (s *scanner) warn(p string, line int, format string, a ...any) {
	s.warns = append(s.warns, Warning{Path: p, Line: line, Msg: fmt.Sprintf(format, a...)})
}

// add validates and records a finding.
func (s *scanner) add(f Finding) {
	if !safeName(f.Name) {
		s.warn(f.Path, f.Line, "unsafe %s name skipped", f.Ecosystem)
		return
	}
	f.ID = makeID(f.Ecosystem, f.Name, f.Path)
	if len(f.ID) > maxIDBytes {
		s.warn(f.Path, f.Line, "id longer than %d bytes skipped", maxIDBytes)
		return
	}
	if !utf8.ValidString(f.Version) || len(f.Version) > 512 {
		f.Version = ""
	}
	s.findings = append(s.findings, f)
}

// makeID reproduces the seed inventory ID scheme.
func makeID(e Ecosystem, name, relPath string) string {
	dash := func(s string) string { return strings.ReplaceAll(s, "/", "-") }
	switch e {
	case EcoPython:
		return idPrefix[e] + name + "_" + dash(relPath)
	case EcoRust:
		return idPrefix[e] + name
	default:
		return idPrefix[e] + dash(name)
	}
}

// safeName accepts printable ASCII without spaces, quotes, or shell/HTML
// metacharacters.
func safeName(s string) bool {
	if s == "" || len(s) > maxIDBytes {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= ' ' || c >= 0x7f {
			return false
		}
		switch c {
		case '"', '\'', '`', '\\', '<', '>', '&', ';', '|', '$', '{', '}', '(', ')', '*', '?', '[', ']', '!', '#', ',', '=':
			return false
		}
	}
	return true
}

// Scan walks root and returns every direct dependency found.
func Scan(root string, opts Options) (*Result, error) {
	opts = opts.withDefaults()
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	skip := map[string]bool{}
	for _, d := range defaultSkipDirs {
		skip[d] = true
	}
	for _, d := range opts.SkipDirs {
		skip[d] = true
	}
	s := &scanner{opts: opts, modules: map[string]bool{}, goLocal: map[string]map[string]bool{}}
	fsys := r.FS()
	entries, parsed := 0, 0
	err = fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			if p == "." {
				return werr
			}
			s.warn(p, 0, "unreadable: %v", werr)
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		entries++
		if entries > opts.MaxEntries {
			return fmt.Errorf("%w: more than %d entries", ErrLimit, opts.MaxEntries)
		}
		if d.IsDir() {
			if p != "." && skip[d.Name()] {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() { // symlinks, devices, sockets
			return nil
		}
		k := classify(p)
		if k == kindNone {
			return nil
		}
		parsed++
		if parsed > opts.MaxFiles {
			return fmt.Errorf("%w: more than %d manifests", ErrLimit, opts.MaxFiles)
		}
		data, ok := s.read(r, p)
		if !ok {
			return nil
		}
		s.files = append(s.files, p)
		lines := s.lines(p, data)
		switch k {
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
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.result(), nil
}

// read opens p through the root and enforces the size bound.
func (s *scanner) read(r *os.Root, p string) ([]byte, bool) {
	f, err := r.Open(p)
	if err != nil {
		s.warn(p, 0, "open: %v", err)
		return nil, false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		s.warn(p, 0, "not a regular file")
		return nil, false
	}
	if st.Size() > s.opts.MaxFileBytes {
		s.warn(p, 0, "file larger than %d bytes skipped", s.opts.MaxFileBytes)
		return nil, false
	}
	data, err := io.ReadAll(io.LimitReader(f, s.opts.MaxFileBytes+1))
	if err != nil {
		s.warn(p, 0, "read: %v", err)
		return nil, false
	}
	if int64(len(data)) > s.opts.MaxFileBytes {
		s.warn(p, 0, "file larger than %d bytes skipped", s.opts.MaxFileBytes)
		return nil, false
	}
	return data, true
}

// line is one input line with its 1-based number.
type line struct {
	n    int
	text string
}

// lines splits data, dropping overlong and non-UTF-8 lines with a warning.
// Dropped lines keep their slot as empty text so numbering is preserved.
func (s *scanner) lines(p string, data []byte) []line {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	raw := bytes.Split(data, []byte{'\n'})
	out := make([]line, 0, len(raw))
	for i, b := range raw {
		b = bytes.TrimSuffix(b, []byte{'\r'})
		t := ""
		switch {
		case len(b) > s.opts.MaxLineBytes:
			s.warn(p, i+1, "line longer than %d bytes skipped", s.opts.MaxLineBytes)
		case !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0:
			s.warn(p, i+1, "invalid UTF-8 or NUL; line skipped")
		default:
			t = string(b)
		}
		out = append(out, line{n: i + 1, text: t})
	}
	return out
}

// joinContinued merges lines ending in a backslash. The result keeps the
// number of the first physical line.
func joinContinued(in []line) []line {
	var out []line
	var cur *line
	for _, l := range in {
		t := l.text
		cont := strings.HasSuffix(strings.TrimRight(t, " \t"), "\\")
		if cont {
			t = strings.TrimSuffix(strings.TrimRight(t, " \t"), "\\")
		}
		if cur == nil {
			out = append(out, line{n: l.n, text: t})
			cur = &out[len(out)-1]
		} else {
			cur.text += " " + t
		}
		if !cont {
			cur = nil
		}
	}
	return out
}

// result merges findings into components and sorts everything.
func (s *scanner) result() *Result {
	byID := map[string]*Component{}
	vers := map[string]map[string]bool{}
	for _, f := range s.findings {
		if f.Ecosystem == EcoGo && s.goSkip(f) {
			continue
		}
		c := byID[f.ID]
		if c == nil {
			c = &Component{ID: f.ID, Ecosystem: f.Ecosystem, Name: f.Name}
			byID[f.ID] = c
			vers[f.ID] = map[string]bool{}
		}
		c.Occurrences = append(c.Occurrences, Occurrence{Path: f.Path, Line: f.Line, Version: f.Version,
			Scope: f.Scope, Digest: f.Digest, Pinned: f.Pinned})
		if f.Version != "" {
			vers[f.ID][f.Version] = true
		}
	}
	res := &Result{Files: s.files, Replaces: s.replaces, Warnings: s.warns}
	for id, c := range byID {
		c.Versions = []string{}
		for v := range vers[id] {
			c.Versions = append(c.Versions, v)
		}
		sort.Strings(c.Versions)
		sort.Slice(c.Occurrences, func(i, j int) bool {
			a, b := c.Occurrences[i], c.Occurrences[j]
			if a.Path != b.Path {
				return a.Path < b.Path
			}
			if a.Line != b.Line {
				return a.Line < b.Line
			}
			return a.Version < b.Version
		})
		res.Components = append(res.Components, *c)
	}
	sort.Slice(res.Components, func(i, j int) bool { return res.Components[i].ID < res.Components[j].ID })
	sort.Strings(res.Files)
	sort.Slice(res.Replaces, func(i, j int) bool {
		a, b := res.Replaces[i], res.Replaces[j]
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		return a.Line < b.Line
	})
	sort.Slice(res.Warnings, func(i, j int) bool {
		a, b := res.Warnings[i], res.Warnings[j]
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Msg < b.Msg
	})
	if res.Files == nil {
		res.Files = []string{}
	}
	if res.Components == nil {
		res.Components = []Component{}
	}
	if res.Replaces == nil {
		res.Replaces = []Replace{}
	}
	if res.Warnings == nil {
		res.Warnings = []Warning{}
	}
	return res
}
