// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/auditstream/tap"
)

const good = `{"sender":"west","state_dir":"/s","key_file":"k","cert_file":"c","full":{"address":"192.0.2.1:19160","cert_file":"b"},"zhen":{},"exec":{"dir":"/var/log/audit","file":"audit.log"}}`

func TestConfig(t *testing.T) {
	name := filepath.Join(t.TempDir(), "c.json")
	read := func(s string) (*config, error) {
		if err := os.WriteFile(name, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		return readConfig(name)
	}
	c, err := read(good)
	if err != nil {
		t.Fatal(err)
	}
	if c.Full.Max != 4<<30 || c.Full.Keep == 0 || c.Zhen.Max == 0 || time.Duration(c.Beat) != time.Minute || len(c.ZhenFilter.Sources) == 0 {
		t.Errorf("defaults: %+v", c)
	}
	for what, r := range map[string][2]string{
		"a key nobody knows":  {`"sender"`, `"read":1,"sender"`},
		"no name":             {`"west"`, `"We st"`},
		"an address alone":    {`,"cert_file":"b"`, ``},
		"no source":           {`,"exec":{"dir":"/var/log/audit","file":"audit.log"}`, ``},
		"no log":              {`"audit.log"`, `""`},
		"no room":             {`"cert_file":"b"`, `"cert_file":"b","max_bytes":5`},
		"all of it reserved":  {`"cert_file":"b"`, `"cert_file":"b","reserve_bytes":4294967296`},
		"a beat a receiver\n": {`"zhen":{}`, `"beat":"10m"`},
	} {
		if !strings.Contains(good, r[0]) {
			t.Fatal(what)
		}
		if _, err := read(strings.Replace(good, r[0], r[1], 1)); err == nil {
			t.Errorf("%s: taken", what)
		}
	}
}

func TestExample(t *testing.T) {
	if _, err := readConfig("../../deploy/audit-sender/sender.json.example"); err != nil {
		t.Error(err)
	}
	b, err := os.ReadFile("../../deploy/audit-sender/programs.json.example")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tap.UseTable([]byte(`{}`)) }()
	if err := tap.UseTable(b); err != nil {
		t.Error(err)
	}
}

func TestShow(t *testing.T) {
	name := filepath.Join(t.TempDir(), "p.json")
	if err := os.WriteFile(name, []byte(`{"programs": {"mytool": {"words": ["start"]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	defer func() { stdin = os.Stdin; _ = tap.UseTable([]byte(`{}`)) }()
	for _, c := range []struct {
		args []string
		want string
	}{{[]string{"show"}, "mytool [5 bytes: "}, {[]string{"show", "--programs", name}, "mytool start [4 bytes: "}} {
		stdin = strings.NewReader("mytool start word\n")
		var out, errs bytes.Buffer
		if code := run(c.args, &out, &errs); code != 0 || !strings.HasPrefix(out.String(), c.want) {
			t.Errorf("%v: %d %s%s", c.args, code, out.String(), errs.String())
		}
	}
	if err := (&config{StateDir: t.TempDir(), ProgramsFile: "/nonexistent"}).prepare(); err == nil {
		t.Error("a file that is not there, and no error")
	}
}

func TestHashKey(t *testing.T) {
	c := &config{StateDir: t.TempDir()}
	line := []string{"/opt/tool", "a b"}
	if err := c.hashKey(); err != nil {
		t.Fatal(err)
	}
	was := tap.Args(line)
	tap.UseKey([]byte("another"))
	if err := c.hashKey(); err != nil || !slices.Equal(tap.Args(line), was) {
		t.Errorf("not the same after a restart: %v", err)
	}
	name := filepath.Join(c.StateDir, hashKeyFile)
	if st, err := os.Stat(name); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("%v %v", st.Mode(), err)
	}
	if err := os.WriteFile(name, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if c.hashKey() == nil {
		t.Error("an empty key is taken")
	}
}

func TestBootTime(t *testing.T) {
	if got := bootTime("cpu 1 2\nbtime 1798034306\nx 1\n"); !got.Equal(time.Unix(1798034306, 0)) {
		t.Errorf("%v", got)
	}
	if !bootTime("").IsZero() || !bootTime("btime x\n").IsZero() {
		t.Error("a time out of nothing")
	}
	if b := booted(); b.IsZero() || b.After(time.Now()) {
		t.Errorf("this host started %v", b)
	}
}

func TestUsage(t *testing.T) {
	for _, c := range []struct {
		args []string
		code int
		want string
	}{
		{nil, 2, "a command is missing"}, {[]string{"stop"}, 2, "unknown command"}, {[]string{"--help"}, 0, "keygen"}, {[]string{"--version"}, 0, "(unheaded)"},
		{[]string{"--man"}, 0, ".TH"}, {[]string{"keygen"}, 2, "--dir"}, {[]string{"run", "--config", "/nonexistent"}, 2, "no such file"},
	} {
		var out, errs bytes.Buffer
		if code := run(c.args, &out, &errs); code != c.code || !strings.Contains(out.String()+errs.String(), c.want) {
			t.Errorf("%v: exit %d, %s%s", c.args, code, out.String(), errs.String())
		}
	}
}
