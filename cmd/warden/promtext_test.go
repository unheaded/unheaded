// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// What another writer's file or a service's /metrics says is read strictly:
// a line is a sample in full, or it is counted and nothing is taken from it.
func TestPromTextIsReadStrictly(t *testing.T) {
	want := map[string]bool{"a": true, "up": true}
	good := map[string]sample{
		`up 1`:                             {name: "up", value: 1},
		`a{x="1",y="two"} 2.5e3`:           {name: "a", labels: map[string]string{"x": "1", "y": "two"}, value: 2500},
		`a{x="1",} 1`:                      {name: "a", labels: map[string]string{"x": "1"}, value: 1},
		`a{} 0`:                            {name: "a", labels: map[string]string{}, value: 0},
		`a{ x = "1" } 1 1798000000000`:     {name: "a", labels: map[string]string{"x": "1"}, value: 1},
		`a{x="q\"uote\\slash\nline"} -1`:   {name: "a", labels: map[string]string{"x": "q\"uote\\slash\nline"}, value: -1},
		`a{x="has } and , and { in it"} 1`: {name: "a", labels: map[string]string{"x": "has } and , and { in it"}, value: 1},
		"  up\t1  ":                        {name: "up", value: 1},
	}
	for line, w := range good {
		got, rejected := parseProm([]byte(line+"\n"), want)
		if rejected != 0 || len(got) != 1 || got[0].name != w.name || got[0].value != w.value || len(got[0].labels) != len(w.labels) {
			t.Errorf("%q: %+v, %d rejected; want %+v", line, got, rejected, w)
			continue
		}
		for k, v := range w.labels {
			if got[0].labels[k] != v {
				t.Errorf("%q: label %s is %q, want %q", line, k, got[0].labels[k], v)
			}
		}
	}
	for name, line := range map[string]string{
		"no value":                  `up`,
		"no space before the value": `a{x="1"}1`,
		"a value that is no number": `up yes`,
		"words after the value":     `up 1 and more`,
		"a timestamp that is none":  `up 1 soon`,
		"a label twice":             `a{x="1",x="2"} 1`,
		"a label with no quotes":    `a{x=1} 1`,
		"a label with no value":     `a{x} 1`,
		"a label name from a digit": `a{1x="1"} 1`,
		"a label name with a colon": `a{x:y="1"} 1`,
		"an unclosed value":         `a{x="1} 1`,
		"an unclosed set":           `a{x="1" 1`,
		"no comma between labels":   `a{x="1" y="2"} 1`,
		"an escape that is none":    `a{x="\t"} 1`[:5] + `\q"} 1`,
		"a backslash at the end":    `a{x="\`,
		"a name from a digit":       `1up 1`,
		"a value past the bound":    `a{x="` + strings.Repeat("v", maxPromLabelValue+1) + `"} 1`,
		"labels past the bound":     `a{` + strings.Repeat(`l="1",`, 1) + manyLabels(maxPromLabels+1) + `} 1`,
		"text":                      `this is not a metric line at all`,
	} {
		if got, rejected := parseProm([]byte(line+"\n"), want); rejected != 1 || len(got) != 0 {
			t.Errorf("%s: %q gave %+v, %d rejected; want it counted and nothing taken", name, line, got, rejected)
		}
	}
	// Comments and empty lines are neither; a sample nobody asked for costs nothing.
	got, rejected := parseProm([]byte("# HELP up x\n# TYPE up gauge\n\nother 5\nup 1\n"), want)
	if rejected != 0 || len(got) != 1 {
		t.Errorf("comments and a series that was not asked for: %+v, %d rejected", got, rejected)
	}
	// Said twice with other labels: find holds every one to its pairs.
	samples, _ := parseProm([]byte("a{x=\"1\",y=\"a\"} 1\na{x=\"2\",y=\"a\"} 2\n"), want)
	if len(find(samples, "a", "y", "a")) != 2 || len(find(samples, "a", "x", "2")) != 1 || len(find(samples, "a", "x", "3")) != 0 || len(find(samples, "up")) != 0 {
		t.Errorf("find: %+v", samples)
	}
}

func manyLabels(n int) string {
	var b strings.Builder
	for i := range n {
		b.WriteString("l")
		b.WriteString(strings.Repeat("x", i+1))
		b.WriteString(`="1",`)
	}
	return b.String()
}

// readCapped never gives half a file, never follows a link out of the
// directory, and never reads what is not a regular file.
func TestReadCapped(t *testing.T) {
	h := newHost(t)
	h.write("textfile/a.prom", "0123456789", 0)
	if raw, info, err := readCapped(h.path("textfile"), "a.prom", 10); err != nil || string(raw) != "0123456789" || info.Size() != 10 {
		t.Errorf("a file of exactly the cap: %q %v", raw, err)
	}
	if raw, _, err := readCapped(h.path("textfile"), "a.prom", 9); !errors.Is(err, errTooLarge) || raw != nil {
		t.Errorf("a file one byte over the cap: %q %v, want it refused whole", raw, err)
	}
	if _, _, err := readCapped(h.path("textfile"), "../registry.yaml", 1<<20); err == nil {
		t.Error("a name that leaves the directory was read")
	}
	if _, _, err := readCapped(h.path(""), "textfile", 1<<20); err == nil {
		t.Error("a directory was read as a file")
	}
	if err := os.Symlink(h.path("sources.yaml"), h.path("textfile/link.prom")); err != nil {
		t.Fatal(err)
	}
	h.write("sources.yaml", "x", 0)
	if _, _, err := readCapped(h.path("textfile"), "link.prom", 1<<20); err == nil {
		t.Error("a link out of the directory was followed")
	}
}

// The deployment CA may be a link in its own directory; it is still opened
// without waiting, and what is no regular file is not read.
func TestReadFollow(t *testing.T) {
	h := newHost(t)
	h.write("tls/ca-2026.pem", "pem", 0)
	if err := os.Symlink("ca-2026.pem", h.path("tls/ca.pem")); err != nil {
		t.Fatal(err)
	}
	if raw, _, err := readFollow(h.path("tls"), "ca.pem", 1<<20); err != nil || string(raw) != "pem" {
		t.Errorf("a CA that is a link in its own directory: %q %v", raw, err)
	}
	if _, _, err := readCapped(h.path("tls"), "ca.pem", 1<<20); !errors.Is(err, errNotRegular) {
		t.Errorf("readCapped followed a link: %v", err)
	}
	h.fifo("tls/pipe.pem")
	within(t, 5*time.Second, "readFollow on a named pipe", func() {
		if raw, _, err := readFollow(h.path("tls"), "pipe.pem", 1<<20); !errors.Is(err, errNotRegular) || raw != nil {
			t.Errorf("a named pipe was read: %q %v", raw, err)
		}
	})
	if _, err := newFetcher(h.config("--ca", h.path("tls/pipe.pem"))); err == nil {
		t.Error("a named pipe was taken as the deployment CA")
	}
}
