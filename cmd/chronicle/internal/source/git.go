// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package source reads the repository. It never writes to it: every read goes
// through git, from one commit, so uncommitted work is not seen and the same
// commit always gives the same answer.
package source

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"unheaded/pkg/sandbox"
)

const (
	gitTimeout = 60 * time.Second
	maxOutput  = 256 << 20 // all of one git command's output
	maxBlob    = 16 << 20  // one file
)

var refRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)

// Git runs read-only git commands in Dir.
type Git struct{ Dir string }

type limited struct {
	bytes.Buffer
	left int
}

func (l *limited) Write(p []byte) (int, error) {
	if len(p) > l.left {
		return 0, errors.New("output over the limit")
	}
	l.left -= len(p)
	return l.Buffer.Write(p)
}

func (g Git) run(stdin io.Reader, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	cmd := sandbox.HostGit(ctx, g.Dir, append([]string{"--no-pager", "--literal-pathspecs", "-c", "log.showSignature=false"}, args...)...)
	cmd.Env = append(cmd.Env, "LC_ALL=C")
	cmd.Stdin = stdin
	out := &limited{left: maxOutput}
	var errOut limited
	errOut.left = 1 << 20
	cmd.Stdout, cmd.Stderr = out, &errOut
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(errOut.String()))
	}
	return out.Bytes(), nil
}

func checkRef(ref string) error {
	if !refRE.MatchString(ref) || strings.Contains(ref, "..") {
		return fmt.Errorf("not a plain ref or commit: %q", ref)
	}
	return nil
}

// Commit is one commit's hash and author date.
type Commit struct {
	Hash string
	Date string // 2026-12-22
}

// Commit resolves ref. Dates are the author's own, as `git log --date=short`.
func (g Git) Commit(ref string) (Commit, error) {
	if err := checkRef(ref); err != nil {
		return Commit{}, err
	}
	b, err := g.run(nil, "log", "-1", "--format=%H %ad", "--date=short", ref, "--")
	if err != nil {
		return Commit{}, err
	}
	f := strings.Fields(string(b))
	if len(f) != 2 {
		return Commit{}, fmt.Errorf("git log: unexpected answer for %q", ref)
	}
	return Commit{f[0], f[1]}, nil
}

// Days counts commits, merges included, per author date.
func (g Git) Days(ref string) (map[string]int, error) {
	if err := checkRef(ref); err != nil {
		return nil, err
	}
	b, err := g.run(nil, "log", "--format=%ad", "--date=short", ref, "--")
	if err != nil {
		return nil, err
	}
	days := map[string]int{}
	for _, d := range strings.Fields(string(b)) {
		days[d]++
	}
	return days, nil
}

// Behind counts the commits ref has that branch lacks.
func (g Git) Behind(branch, ref string) (int, error) {
	if err := errors.Join(checkRef(branch), checkRef(ref)); err != nil {
		return 0, err
	}
	b, err := g.run(nil, "rev-list", "--count", branch+".."+ref, "--")
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(b)))
}

// History lists the commits that touched path, oldest first.
func (g Git) History(ref, path string) ([]Commit, error) {
	if err := checkRef(ref); err != nil {
		return nil, err
	}
	b, err := g.run(nil, "log", "--reverse", "--format=%H %ad", "--date=short", ref, "--", path)
	if err != nil {
		return nil, err
	}
	var out []Commit
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if f := strings.Fields(l); len(f) == 2 {
			out = append(out, Commit{f[0], f[1]})
		}
	}
	return out, nil
}

// Files reads many "commit:path" objects at once. One that does not exist is
// absent from the map; the caller says so, never "empty".
func (g Git) Files(specs []string) (map[string][]byte, error) {
	var in bytes.Buffer
	for _, s := range specs {
		if strings.ContainsAny(s, "\n\r\x00") {
			return nil, fmt.Errorf("bad path %q", s)
		}
		in.WriteString(s + "\n")
	}
	b, err := g.run(&in, "cat-file", "--batch")
	if err != nil {
		return nil, err
	}
	out := map[string][]byte{}
	r := bufio.NewReader(bytes.NewReader(b))
	for _, s := range specs {
		h, err := r.ReadString('\n')
		if err != nil {
			return nil, fmt.Errorf("git cat-file: short answer at %q", s)
		}
		f := strings.Fields(h)
		if strings.HasSuffix(strings.TrimSpace(h), " missing") {
			continue
		}
		if len(f) != 3 {
			return nil, fmt.Errorf("git cat-file: unexpected header for %q", s)
		}
		n, err := strconv.Atoi(f[2])
		if err != nil || n < 0 || n > maxBlob {
			return nil, fmt.Errorf("%s: size %s refused", s, f[2])
		}
		body := make([]byte, n+1) // and the newline after it
		if _, err := io.ReadFull(r, body); err != nil {
			return nil, err
		}
		if f[1] == "blob" {
			out[s] = body[:n]
		}
	}
	return out, nil
}
