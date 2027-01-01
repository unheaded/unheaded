// SPDX-License-Identifier: GPL-3.0-or-later
//
// textfile.go — metrics that other processes leave in a directory, the
// node_exporter textfile pattern (ERDA 1.4). Root-run jobs that huginn
// cannot observe itself (The Well's backup, restore drill and offsite copy)
// write <name>.prom there on success; huginn forwards their samples with
// its host label, plus each file's age.
//
// Only lines that look like the Prometheus text format pass: # HELP/# TYPE
// comments and `name{labels} value`. Anything else is dropped and counted,
// so a stray file cannot inject arbitrary text into the push.
//
// Two families of series are not anybody's to write (owned): what the warden
// says of a host (unheaded_expectation_*, unheaded_warden_*; ADR-116), and the
// marks of a planned stop (unheaded_planned_stop_*), which excuse a stopped
// container and a burnt SLO. Every writer of the directory can create a file
// there, so a line "nothing is missing" or "all of it is planned" could come
// from any of them. Those lines are forwarded only from a file of the account
// that writes them, the warden's and root's, and dropped and counted from
// every other. No line may name another host: a sample with a host label that
// is not this host's is dropped and counted.
//
// Emitted metrics (all labelled host=):
//   <whatever the files hold>
//   huginn_textfile_mtime_seconds{file}   when the file was last written
//   huginn_textfile_rejected_lines{file}  lines dropped: malformed, for another
//                                         host, of a series only its owner's
//                                         file may hold; one
//                                         more for a file that cannot be
//                                         read, is no regular file (a link, a
//                                         pipe), or is cut at 64 KiB
//   huginn_textfile_ok                    1 if the directory was read, whole: 0
//                                         also when it holds more than 64
//                                         files, of which 64 are forwarded

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
)

const (
	textfileMaxFiles = 64
	textfileMaxBytes = 64 << 10
)

var (
	textfileSample  = regexp.MustCompile(`^([a-zA-Z_:][a-zA-Z0-9_:]*)(\{[^{}]*\})?[ \t]+([-+]?([0-9]*\.?[0-9]+([eE][-+]?[0-9]+)?|Inf|NaN))$`)
	textfileComment = regexp.MustCompile(`^# (HELP|TYPE) [a-zA-Z_:][a-zA-Z0-9_:]*( .*)?$`)
	textfileLabel   = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*="([^"\\]|\\.)*"$`)
)

// TextFile is one .prom file's accepted lines.
type TextFile struct {
	Name     string
	MTime    int64
	Lines    []string // samples with host added, and comments
	Rejected int
}

// ownedSeries are the prefixes of the series that only one account may write.
type ownedSeries struct {
	prefixes []string
	uid      uint32
}

// ownedSeriesOf is who may write what, by the configuration.
func ownedSeriesOf(cfg *Config) []ownedSeries {
	return []ownedSeries{
		{[]string{"unheaded_expectation_", "unheaded_warden_"}, cfg.TextfileWardenUID},
		{[]string{"unheaded_planned_stop_"}, cfg.TextfilePlannedStopUID},
	}
}

// mayWrite reports whether a line, a sample or its HELP or TYPE comment, may
// come from a file of uid; known is false when the owner could not be asked.
func mayWrite(owned []ownedSeries, line string, uid uint32, known bool) bool {
	for _, c := range []string{"# HELP ", "# TYPE "} {
		line = strings.TrimPrefix(line, c)
	}
	for _, o := range owned {
		for _, p := range o.prefixes {
			if strings.HasPrefix(line, p) {
				return known && uid == o.uid
			}
		}
	}
	return true
}

// collectTextfiles reads every *.prom file in dir (not recursive).
// ok is false when the directory cannot be read, or holds more files than are
// read. owned says whose files may carry which series.
func collectTextfiles(dir, host string, owned []ownedSeries) (files []TextFile, ok bool) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, false
	}
	ok = true
	for _, e := range ents {
		if !strings.HasSuffix(e.Name(), ".prom") || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if len(files) >= textfileMaxFiles {
			// Whose series are missing is not known: say that some are.
			ok = false
			break
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		tf := TextFile{Name: e.Name(), MTime: info.ModTime().Unix()}
		if !e.Type().IsRegular() {
			// Whatever stood under that name before is gone: say so.
			tf.Rejected++
			files = append(files, tf)
			continue
		}
		// O_NONBLOCK: the name may have become a FIFO since the listing, and
		// an open that waits for its writer would end every push.
		f, err := os.OpenFile(filepath.Join(dir, e.Name()), os.O_RDONLY|syscall.O_NONBLOCK, 0) // #nosec G304 -- a name listed in the configured directory, regular files only
		if errors.Is(err, fs.ErrNotExist) {
			continue // replaced or taken away since the listing
		}
		if err != nil {
			// Its series are missing: say so, or nobody looks.
			tf.Rejected++
			files = append(files, tf)
			continue
		}
		// Asked of the open file itself, not of its name: a name can be
		// given to another file between the two.
		var owner uint32
		known := false
		if open, err := f.Stat(); err == nil {
			if !open.Mode().IsRegular() {
				_ = f.Close()
				tf.Rejected++
				files = append(files, tf)
				continue
			}
			if st, isStat := open.Sys().(*syscall.Stat_t); isStat {
				owner, known = st.Uid, true
			}
		}
		body, err := io.ReadAll(io.LimitReader(f, textfileMaxBytes+1))
		if len(body) > textfileMaxBytes {
			// Up to the last whole line: half of one is another number.
			body = body[:bytes.LastIndexByte(body[:textfileMaxBytes], '\n')+1]
			tf.Rejected++
		}
		if err != nil {
			tf.Rejected++
		}
		for line := range strings.Lines(string(body)) {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			if out, good := textfileLine(line, host); good && mayWrite(owned, line, owner, known) {
				tf.Lines = append(tf.Lines, out)
			} else {
				tf.Rejected++
			}
		}
		_ = f.Close()
		files = append(files, tf)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	return files, ok
}

// textfileLine validates one line and adds host to a sample's labels
// (unless the sample already has it). A sample that names another host is
// refused: a file on one host says nothing of the other.
func textfileLine(line, host string) (string, bool) {
	if strings.HasPrefix(line, "#") {
		return line, textfileComment.MatchString(line)
	}
	m := textfileSample.FindStringSubmatch(line)
	if m == nil {
		return "", false
	}
	name, labels, value := m[1], strings.TrimSuffix(strings.TrimPrefix(m[2], "{"), "}"), m[3]
	own := fmt.Sprintf("host=%q", host)
	var parts []string
	seen := map[string]bool{}
	if strings.TrimSpace(labels) != "" {
		for _, p := range splitLabels(labels) {
			p = strings.TrimSpace(p)
			// A label named __name__ is another name for the series, one
			// that wardens never sees.
			if !textfileLabel.MatchString(p) || strings.HasPrefix(p, "__") {
				return "", false
			}
			if strings.HasPrefix(p, "host=") {
				if p != own {
					return "", false
				}
				host = ""
			}
			// Prometheus refuses the whole page for one such sample.
			key, _, _ := strings.Cut(p, "=")
			if seen[key] {
				return "", false
			}
			seen[key] = true
			parts = append(parts, p)
		}
	}
	if host != "" {
		parts = append([]string{own}, parts...)
	}
	return fmt.Sprintf("%s{%s} %s", name, strings.Join(parts, ","), value), true
}

// splitLabels splits on commas outside quoted values.
func splitLabels(s string) []string {
	var out []string
	var b strings.Builder
	inQuote, esc := false, false
	for _, r := range s {
		switch {
		case esc:
			esc = false
		case r == '\\' && inQuote:
			esc = true
		case r == '"':
			inQuote = !inQuote
		case r == ',' && !inQuote:
			out = append(out, b.String())
			b.Reset()
			continue
		}
		b.WriteRune(r)
	}
	if strings.TrimSpace(b.String()) != "" {
		out = append(out, b.String())
	}
	return out
}

func promTextTextfiles(host string, files []TextFile, ok bool) string {
	var b strings.Builder
	okv := 0
	if ok {
		okv = 1
	}
	fmt.Fprintf(&b, "huginn_textfile_ok{host=%q} %d\n", host, okv)
	for _, f := range files {
		for _, l := range f.Lines {
			b.WriteString(l)
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "huginn_textfile_mtime_seconds{host=%q,file=%q} %d\n", host, f.Name, f.MTime)
		fmt.Fprintf(&b, "huginn_textfile_rejected_lines{host=%q,file=%q} %d\n", host, f.Name, f.Rejected)
	}
	return b.String()
}
