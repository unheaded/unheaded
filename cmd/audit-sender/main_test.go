// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"unheaded/pkg/auditstream/tap"
	"unheaded/pkg/database"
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
	if c.Full.Max != 4<<30 || c.Full.Keep == 0 || c.Zhen.Max == 0 || c.Zhen.Keep == 0 || time.Duration(c.Beat) != time.Minute || len(c.ZhenFilter.Sources) == 0 {
		t.Errorf("defaults: %+v", c)
	}
	for what, r := range map[string][2]string{
		"a key nobody knows":  {`"sender"`, `"read":1,"sender"`},
		"no name":             {`"west"`, `"We st"`},
		"an address alone":    {`,"cert_file":"b"`, ``},
		"a certificate alone": {`"address":"192.0.2.1:19160",`, ``},
		"no certificate":      {`"cert_file":"c"`, `"cert_file":""`},
		"no room in zhen":     {`"zhen":{}`, `"zhen":{"max_bytes":5}`},
		"all of it kept":      {`"cert_file":"b"`, `"cert_file":"b","keep_bytes":4294967296`},
		"less than nothing":   {`"cert_file":"b"`, `"cert_file":"b","reserve_bytes":-1`},
		"long commands":       {`"audit.log"`, `"audit.log","max_args_bytes":65537`},
		"long messages":       {`"zhen":{}`, `"journal":{"max_message_bytes":65537}`},
		"a beat too often":    {`"zhen":{}`, `"beat":"999ms"`},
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
	var out, errs bytes.Buffer
	if code := run([]string{"show", "--programs", "/nonexistent"}, &out, &errs); code != 2 {
		t.Errorf("show with a file that is not there: %d", code)
	}
}

// A file of programs that cannot be used is no reason to be down, and never one
// to show more: the table that is built in stands alone, and it is said.
func TestPrograms(t *testing.T) {
	defer func() { _ = tap.UseTable([]byte(`{}`)) }()
	good := `{"programs": {"mytool": {"words": ["start"]}}}`
	line := []string{"mytool", "start"}
	dir := t.TempDir()
	put := func(name, text string, mode os.FileMode) string {
		name = filepath.Join(dir, name)
		if err := os.WriteFile(name, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(name, mode); err != nil {
			t.Fatal(err)
		}
		return name
	}
	sums := map[string]bool{}
	builtin := ""
	for _, c := range []struct {
		name, file string
		used       bool
	}{
		{"none", "", false}, {"good", put("good", good, 0o644), true}, {"missing", dir + "/none", false}, {"no JSON", put("bad", "x", 0o644), false},
		{"half", put("half", good[:30], 0o644), false}, {"written by all", put("all", good, 0o666), false}, {"written by a group", put("group", good, 0o664), false},
		{"a directory", dir, false}, {"another table", put("other", good+" ", 0o600), true},
	} {
		_ = tap.UseTable([]byte(good)) // of a run before
		var said []string
		h, err := (&config{StateDir: t.TempDir(), ProgramsFile: c.file}).prepare(func(s string) { said = append(said, s) })
		if err != nil {
			t.Errorf("%s: it does not start: %v", c.name, err)
		}
		if used := slices.Equal(tap.Args(line), line); used != c.used {
			t.Errorf("%s: used is %v", c.name, used)
		}
		bad := c.file != "" && !c.used
		if (h.TableError != "") != bad || (len(said) == 1) != bad {
			t.Errorf("%s: %+v, said %q", c.name, h, said)
		}
		if builtin == "" {
			builtin = h.Table
		}
		if len(h.Table) != 96 || c.used == (h.Table == builtin) {
			t.Errorf("%s: the table's hash is %q", c.name, h.Table)
		}
		sums[h.Table] = true
	}
	if len(sums) != 3 {
		t.Errorf("%d hashes of 3 tables", len(sums))
	}
}

// A pipe is not waited for: nobody may ever write to it.
func TestPrograms_APipe(t *testing.T) {
	name := filepath.Join(t.TempDir(), "pipe")
	if err := syscall.Mkfifo(name, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan string, 1)
	go func() {
		h, err := (&config{StateDir: t.TempDir(), ProgramsFile: name}).prepare(func(string) {})
		if err != nil {
			t.Error(err)
		}
		done <- h.TableError
	}()
	select {
	case got := <-done:
		if !strings.Contains(got, "no regular file") {
			t.Errorf("a pipe: %q", got)
		}
	case <-time.After(time.Minute):
		t.Fatal("it waits for a writer")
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

// The Well is read by a user that cannot write, over TLS, and the password comes
// from its file alone.
func TestWellConfig(t *testing.T) {
	for _, k := range []string{"WELL_USER", "WELL_PASSWORD", "WELL_DB", "WELL_PORT", "WELL_SSLROOTCERT"} {
		t.Setenv(k, "")
	}
	t.Setenv("WELL_HOST", "db.invalid")
	t.Setenv("WELL_SSLMODE", "disable")
	t.Setenv("WELL_PASSWORD_FILE", "")
	if _, err := wellConfig(); !errors.Is(err, database.ErrMissingCredentials) {
		t.Errorf("no password file: %v", err)
	}
	name := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(name, []byte("of the test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WELL_PASSWORD_FILE", name)
	if _, err := wellConfig(); err == nil {
		t.Error("a Well without TLS is taken")
	}
	t.Setenv("WELL_SSLMODE", "require")
	cfg, err := wellConfig()
	if err != nil || cfg.User != "audit_verifier" || cfg.Password != "of the test" || !cfg.ReadOnly {
		t.Errorf("%v: user %q, read only %v, password as in the file: %v", err, cfg.User, cfg.ReadOnly, cfg.Password == "of the test")
	}
}
