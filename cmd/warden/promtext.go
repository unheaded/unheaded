// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// sample is one line of the Prometheus text format.
type sample struct {
	name   string
	labels map[string]string
	value  float64
}

// The bounds of one line. A label set past them is somebody's mistake or
// somebody's attempt; the line is dropped and counted.
const (
	maxPromLabels     = 32
	maxPromLabelValue = 512
)

// parseProm reads the text format strictly: a line that is neither empty, a
// comment nor a well-formed sample is counted in rejected and never guessed
// at. Only samples whose name is in want are kept, so what a file or a
// service says beyond that costs no memory.
func parseProm(raw []byte, want map[string]bool) (out []sample, rejected int) {
	for _, line := range bytes.Split(raw, []byte("\n")) {
		l := strings.TrimSpace(string(line))
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		s, ok := parseSample(l)
		if !ok {
			rejected++
			continue
		}
		if want[s.name] {
			out = append(out, s)
		}
	}
	return out, rejected
}

func isNameStart(c byte) bool {
	return c == '_' || c == ':' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isNameChar(c byte) bool { return isNameStart(c) || (c >= '0' && c <= '9') }

// parseSample reads `name{label="value",...} value [timestamp]`.
func parseSample(l string) (sample, bool) {
	i := 0
	for i < len(l) && (i == 0 && isNameStart(l[i]) || i > 0 && isNameChar(l[i])) {
		i++
	}
	if i == 0 {
		return sample{}, false
	}
	s := sample{name: l[:i]}
	rest := l[i:]
	if strings.HasPrefix(rest, "{") {
		labels, after, ok := parseLabels(rest[1:])
		if !ok {
			return sample{}, false
		}
		s.labels, rest = labels, after
	}
	fields := strings.Fields(rest)
	if len(fields) < 1 || len(fields) > 2 || rest == strings.TrimLeft(rest, " \t") {
		return sample{}, false
	}
	v, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return sample{}, false
	}
	if len(fields) == 2 {
		if _, err := strconv.ParseInt(fields[1], 10, 64); err != nil {
			return sample{}, false
		}
	}
	s.value = v
	return s, true
}

// parseLabels reads up to the closing brace and returns what follows it.
func parseLabels(l string) (map[string]string, string, bool) {
	labels := map[string]string{}
	for {
		l = strings.TrimLeft(l, " \t")
		if strings.HasPrefix(l, "}") {
			return labels, l[1:], true
		}
		i := 0
		for i < len(l) && isNameChar(l[i]) && l[i] != ':' {
			i++
		}
		if i == 0 || (l[0] >= '0' && l[0] <= '9') || len(labels) >= maxPromLabels {
			return nil, "", false
		}
		name := l[:i]
		l = strings.TrimLeft(l[i:], " \t")
		if !strings.HasPrefix(l, "=") {
			return nil, "", false
		}
		l = strings.TrimLeft(l[1:], " \t")
		if !strings.HasPrefix(l, `"`) {
			return nil, "", false
		}
		var v strings.Builder
		j, closed := 1, false
		for ; j < len(l) && !closed; j++ {
			switch c := l[j]; {
			case c == '"':
				closed = true
			case c == '\\' && j+1 < len(l):
				j++
				switch l[j] {
				case 'n':
					v.WriteByte('\n')
				case '\\', '"':
					v.WriteByte(l[j])
				default:
					return nil, "", false
				}
			case c == '\\':
				return nil, "", false
			default:
				v.WriteByte(c)
			}
		}
		// A value with no closing quote runs to the end of the line, where
		// neither a comma nor a brace follows: it is refused just below.
		if _, twice := labels[name]; twice || v.Len() > maxPromLabelValue {
			return nil, "", false
		}
		labels[name] = v.String()
		l = strings.TrimLeft(l[j:], " \t")
		switch {
		case strings.HasPrefix(l, ","):
			l = l[1:]
		case strings.HasPrefix(l, "}"):
		default:
			return nil, "", false
		}
	}
}

// find returns the samples of a name whose labels hold every pair given.
func find(samples []sample, name string, pairs ...string) []sample {
	var out []sample
next:
	for _, s := range samples {
		if s.name != name {
			continue
		}
		for i := 0; i+1 < len(pairs); i += 2 {
			if s.labels[pairs[i]] != pairs[i+1] {
				continue next
			}
		}
		out = append(out, s)
	}
	return out
}

// seriesName is the name of a registry series: what stands before its label
// matchers, if it has any.
func seriesName(s string) string {
	name, _, _ := strings.Cut(s, "{")
	return name
}

var (
	errTooLarge   = errors.New("larger than the cap")
	errNotRegular = errors.New("not a regular file")
)

// readCapped reads one regular file of a directory, at most max bytes of it.
// A longer file is an error, not a short read: half a file would be judged as
// if it were whole. Nothing it opens can hold the warden: the open does not
// wait (a named pipe with no writer would, for ever, inside a system call no
// deadline reaches), a link is not followed, wherever it leads, and what the
// open descriptor turns out to be is asked of the descriptor itself before a
// byte is read.
func readCapped(dir, name string, max int64) ([]byte, fs.FileInfo, error) {
	return readFile(dir, name, max, syscall.O_NOFOLLOW)
}

// readFollow is readCapped for a file that only root can put in place and
// that may be a link inside its own directory (the deployment CA).
func readFollow(dir, name string, max int64) ([]byte, fs.FileInfo, error) {
	return readFile(dir, name, max, 0)
}

func readFile(dir, name string, max int64, flag int) ([]byte, fs.FileInfo, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = root.Close() }()
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK|flag, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, nil, fmt.Errorf("%s: %w", name, errNotRegular)
		}
		return nil, nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s: %w", name, errNotRegular)
	}
	if flag&syscall.O_NOFOLLOW != 0 {
		// os.Root follows a link that stays inside the directory whatever the
		// flag says. So the name is asked once more without following: it must
		// be the very file that is open, and no link to it.
		at, err := root.Lstat(name)
		if err != nil {
			return nil, nil, err
		}
		if !at.Mode().IsRegular() || !os.SameFile(at, info) {
			return nil, nil, fmt.Errorf("%s: %w", name, errNotRegular)
		}
	}
	raw, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, nil, err
	}
	if int64(len(raw)) > max {
		return nil, nil, errTooLarge
	}
	return raw, info, nil
}
