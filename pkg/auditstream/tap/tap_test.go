// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tap

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"unheaded/pkg/audit"
	"unheaded/pkg/audit/chain"
	"unheaded/pkg/auditstream"
)

func TestText(t *testing.T) {
	// Put together here, so that no scanner takes the test for a leak.
	const s = "hunter" + "2"
	long := strings.Repeat("a1B2", 10)
	for _, c := range []string{
		"password=" + s, "PGPASSWORD=" + s + " psql", "x --password " + s, "x --db-password '" + s + "'", "sh -c \"x --token " + s + "\"",
		"PASSWORD=ab" + s[6:], "pass\x00word=" + s, "https://me:" + s + "@example.org/", "Authorization: Basic " + s, "Cookie: a=" + s,
		"x-api-key: " + s, "Bearer " + long, "ghp_" + long, "pass\xffword: x --secret " + s, "TOKEN=\"" + s + " " + s + "\"",
	} {
		got := Text(c)
		if strings.Contains(got, s) || strings.Contains(got, long) || !strings.Contains(got, "[REDACTED") {
			t.Errorf("%q is written as %q", c, got)
		}
	}
	for _, c := range []string{"ls -la /etc/passwd", "ssh govan@east", "git commit -m 'the password is not here'", "go test ./pkg/token", "--no-password-check x", "é ü"} {
		if got := Text(c); got != c {
			t.Errorf("%q is written as %q", c, got)
		}
	}
}

func TestArgs(t *testing.T) {
	const s = "hunter" + "2"
	for _, c := range [][]string{
		{"x", "--password", s}, {"x", "--password=" + s}, {"x", "-token", s}, {"env", "DB_PASSWORD=" + s, "x"}, {"env", "PASSWORD=x9", "y"}, {"env", "APP_DSN=x9", "y"}, {"run", "--session-cookie=x9"},
		{"sshpass", "-p", s, "ssh", "h"}, {"sshpass", "-p" + s, "ssh"}, {"/usr/bin/curl", "-u", "me:" + s, "https://h"}, {"curl", "-ume:" + s},
		{"curl", "-H", "Authorization: Token " + s}, {"mysql", "-p" + s}, {"redis-cli", "-a", s}, {"sudo", "-u", "x", "curl", "--user", "a:" + s},
		{"sudo", "mysql", "-uroot", "-p" + s}, {"docker", "login", "-u", "me", "-p", s}, {"bash", "-c", "export API_KEY=" + s + "; run"},
		{"bash", "-c", "--password " + s}, {"openssl", "enc", "-k", s}, {"sudo", "API_KEY=" + s, "x"},
	} {
		got := Args(slices.Clone(c))
		if strings.Contains(strings.Join(got, "\n"), s) {
			t.Errorf("%q is written as %q", c, got)
		}
		if strings.Contains(strings.Join(got, "\n"), "x9") {
			t.Errorf("a short one: %q", got)
		}
	}
	for _, c := range [][]string{{"docker", "run", "-p", "127.0.0.1:80:80"}, {"mkdir", "-p", "a/b"}, {"ls", "--token-count"}, {"tar", "-pxf", "a.tar"}, {"id", ""}} {
		if got := Args(slices.Clone(c)); !slices.Equal(got, c) {
			t.Errorf("%q is written as %q", c, got)
		}
	}
}

// sink takes what a tap puts.
type sink struct {
	mu    sync.Mutex
	recs  []auditstream.Record
	place string
}

func (s *sink) put(ctx context.Context, recs []auditstream.Record, place string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range recs { // what a line would refuse
		if _, _, err := (auditstream.Head{Life: strings.Repeat("a", 32)}).Next("west/full", time.Now(), r); err != nil {
			return err
		}
	}
	s.recs = append(s.recs, recs...)
	if place != "" {
		s.place = place
	}
	return ctx.Err()
}

func (s *sink) all() []auditstream.Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.recs)
}

// running starts a tap; the returned func stops it and gives its error.
func running(t *testing.T, tp Tap, s *sink) func() error {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	s.mu.Lock()
	place := s.place
	s.mu.Unlock()
	go func() { done <- tp.Run(ctx, place, s.put) }()
	var once sync.Once
	var err error
	stop := func() error { once.Do(func() { cancel(); err = <-done }); return err }
	t.Cleanup(func() { _ = stop() })
	return stop
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if f() {
			return
		}
	}
	t.Fatalf("not in time: %s", what)
}

// auditd writes its log as auditd does.
type auditd struct {
	t      *testing.T
	dir    string
	serial int
}

func (a *auditd) raw(s string) {
	a.t.Helper()
	f, err := os.OpenFile(filepath.Join(a.dir, "audit.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		a.t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteString(s); err != nil {
		a.t.Fatal(err)
	}
}

func (a *auditd) id() string {
	a.serial++
	return fmt.Sprintf("%d.%03d:%d", 1798284873+a.serial/1000, a.serial%1000, a.serial)
}

// command is the records of one command, the way west's auditd writes them.
func (a *auditd) command(args ...string) (id, recs string) {
	id = a.id()
	var argv strings.Builder
	for i, s := range args {
		if strings.ContainsAny(s, " \"\n\x00") {
			fmt.Fprintf(&argv, " a%d=%s", i, strings.ToUpper(hex.EncodeToString([]byte(s))))
		} else {
			fmt.Fprintf(&argv, " a%d=\"%s\"", i, s)
		}
	}
	m := "msg=audit(" + id + "): "
	return id, "type=SYSCALL " + m + `arch=c000003e syscall=59 success=yes exit=0 a0=5b94 a1=5b95 items=2 ppid=10 pid=11 auid=1000 uid=1000 gid=1000 euid=0 suid=0 tty=pts1 ses=2 comm="x" exe="/usr/bin/x" subj=unconfined key="cmd-root"` + "\x1d" + `ARCH=x86_64 SYSCALL=execve AUID="govan" UID="govan" EUID="root"` + "\n" +
		"type=EXECVE " + m + fmt.Sprintf("argc=%d", len(args)) + argv.String() + "\n" +
		"type=CWD " + m + `cwd="/home/govan/tmp"` + "\n" +
		"type=PATH " + m + `item=0 name="/usr/bin/x" inode=2491203 mode=0100755` + "\n" +
		"type=PROCTITLE " + m + "proctitle=" + hex.EncodeToString([]byte(strings.Join(args, "\x00"))) + "\n"
}

func (a *auditd) run(args ...string) { _, r := a.command(args...); a.raw(r) }

// rotate does what auditd does at its size: the oldest goes at keep files.
func (a *auditd) rotate(keep int) {
	a.t.Helper()
	name := func(i int) string {
		if i == 0 {
			return filepath.Join(a.dir, "audit.log")
		}
		return filepath.Join(a.dir, fmt.Sprintf("audit.log.%d", i))
	}
	_ = os.Remove(name(keep - 1))
	for i := keep - 2; i >= 0; i-- {
		if err := os.Rename(name(i), name(i+1)); err != nil && !errors.Is(err, os.ErrNotExist) {
			a.t.Fatal(err)
		}
	}
	a.raw("")
}

func newExec(t *testing.T) (*auditd, *Exec) {
	a := &auditd{t: t, dir: t.TempDir()}
	a.raw("")
	return a, &Exec{Dir: a.dir, File: "audit.log", Poll: 2 * time.Millisecond}
}

func commands(t *testing.T, s *sink) (out []command) {
	t.Helper()
	for _, r := range s.all() {
		if r.Source != SourceExec {
			continue
		}
		var c command
		if err := json.Unmarshal(r.Data, &c); err != nil {
			t.Fatal(err)
		}
		out = append(out, c)
	}
	return out
}

func TestExec_ACommand(t *testing.T) {
	a, e := newExec(t)
	id, recs := a.command("bash", "-c", "echo \"a b\" --token hunter"+"2", "")
	a.raw(recs)
	s := &sink{}
	running(t, e, s)
	eventually(t, "the command", func() bool { return len(s.all()) == 1 })
	c := commands(t, s)[0]
	if c.ID != id || !slices.Equal(c.Args, []string{"bash", "-c", "echo " + hidden("a b") + " --token " + hidden("hunter"+"2"), ""}) || c.AUID != "1000" || c.User != "govan" || c.UID != "1000" || c.EUID != "0" ||
		c.Ses != "2" || c.TTY != "pts1" || c.PID != "11" || c.PPID != "10" || c.Exe != "/usr/bin/x" || c.Comm != "x" || c.CWD != "/home/govan/tmp" || c.Key != "cmd-root" || c.OK == nil || !*c.OK || c.Type != "" || c.Text != "" {
		t.Errorf("read as %+v", c)
	}
	r := s.all()[0]
	if r.Place != id || r.At != "2026-12-26T11:34:33.001Z" {
		t.Errorf("at %s, place %s", r.At, r.Place)
	}
}

func TestExec_WhatElseIsThere(t *testing.T) {
	a, e := newExec(t)
	sudo := a.id()
	a.raw(`type=USER_CMD msg=audit(` + sudo + `): pid=5 uid=1000 auid=1000 ses=2 subj=unconfined msg='cwd="/root" cmd=` + hex.EncodeToString([]byte("git --password hunter"+"2")) + ` exe="/usr/bin/sudo" terminal=pts/1 res=success'` + "\x1dUID=\"govan\"\n")
	typed := a.id()
	a.raw(`type=TTY msg=audit(` + typed + `): tty pid=5 uid=0 data=` + hex.EncodeToString([]byte("hunter"+"2")) + "\n")
	conf := a.id()
	a.raw("type=CONFIG_CHANGE msg=audit(" + conf + "): op=remove_rule key=\"cmd-root\" list=4 res=1\ntype=SYSCALL msg=audit(" + conf + "): success=yes auid=1000 uid=0 exe=\"/usr/sbin/auditctl\"\ntype=PROCTITLE msg=audit(" + conf + "): proctitle=\"auditctl\"\n")
	s := &sink{}
	running(t, e, s)
	eventually(t, "three events", func() bool { return len(s.all()) == 3 })
	c := commands(t, s)
	if c[0].Type != "USER_CMD" || !strings.Contains(c[0].Text, "cmd=git --password "+hidden("hunter"+"2")) || !strings.Contains(c[0].Text, "res=success") || strings.Contains(c[0].Text, "hunter") {
		t.Errorf("sudo: %+v", c[0])
	}
	if c[1].Type != "TTY" || strings.Contains(string(s.all()[1].Data), hex.EncodeToString([]byte("hunter"))) {
		t.Errorf("keystrokes: %s", s.all()[1].Data)
	}
	if c[2].Type != "CONFIG_CHANGE" || c[2].Exe != "/usr/sbin/auditctl" || !strings.Contains(c[2].Text, "op=remove_rule") {
		t.Errorf("a rule taken out: %+v", c[2])
	}
}

// Records of two events that are written into each other, and one event whose
// end never comes.
func TestExec_Interleaved(t *testing.T) {
	a, e := newExec(t)
	_, one := a.command("one")
	_, two := a.command("two")
	o, w := strings.SplitAfter(one, "\n"), strings.SplitAfter(two, "\n")
	a.raw(o[0] + w[0] + w[1] + o[1] + strings.Join(w[2:], "") + strings.Join(o[2:], ""))
	_, three := a.command("three")
	a.raw(strings.Join(strings.SplitAfter(three, "\n")[:2], ""))
	s := &sink{}
	running(t, e, s)
	eventually(t, "three commands", func() bool { return len(s.all()) == 3 })
	for i, c := range commands(t, s) {
		if want := []string{"one", "two", "three"}[i]; len(c.Args) != 1 || c.Args[0] != want {
			t.Errorf("command %d is %+v, want %s", i, c, want)
		}
	}
}

func TestExec_LongArguments(t *testing.T) {
	a, e := newExec(t)
	id := a.id()
	m := " msg=audit(" + id + "): "
	h := func(s string) string { return hex.EncodeToString([]byte(s)) }
	a.raw("type=SYSCALL" + m + "success=yes\ntype=EXECVE" + m + "argc=3 a0=\"echo\" a1_len=20 a1[0]=" + h("first ") + "\ntype=EXECVE" + m + "a1[1]=" + h("second") + "\ntype=EXECVE" + m + " a2=\"x\"\ntype=PROCTITLE" + m + "proctitle=\"sh\"\n")
	long := []string{"ls"}
	for i := range 600 {
		long = append(long, fmt.Sprintf("/a/directory/%03d", i))
	}
	a.run(long...)
	s := &sink{}
	running(t, e, s)
	eventually(t, "two commands", func() bool { return len(s.all()) == 2 })
	c := commands(t, s)
	if !slices.Equal(c[0].Args, []string{"echo", hidden("first second"), hidden("x")}) {
		t.Errorf("%q", c[0].Args)
	}
	if n := len(strings.Join(c[1].Args, "")); n > DefaultMaxArgs+100 || c[1].Cut < 5000 || !strings.HasSuffix(c[1].Args[len(c[1].Args)-1], " more]") {
		t.Errorf("%d bytes kept, %d cut, %q", n, c[1].Cut, c[1].Args[len(c[1].Args)-1])
	}
}

func names(t *testing.T, s *sink) (out []string) {
	for _, c := range commands(t, s) {
		out = append(out, strings.Join(c.Args, " "))
	}
	return out
}

func lostOf(s *sink) (out []*auditstream.Own) {
	for _, r := range s.all() {
		if o := (&auditstream.Line{Record: r}).Own(); o != nil {
			out = append(out, o)
		}
	}
	return out
}

// Files are rotated while the tap runs and while it does not, and it is stopped
// and started: every command comes once.
func TestExec_RotationAndRestart(t *testing.T) {
	a, e := newExec(t)
	s := &sink{}
	var want []string
	run := func(n int) {
		for range n {
			want = append(want, fmt.Sprint("c", len(want)))
			a.run(want[len(want)-1])
		}
	}
	run(3)
	for round := range 6 {
		stop := running(t, e, s)
		run(4)
		if round%2 == 0 {
			eventually(t, "what is there", func() bool { return len(s.all()) == len(want) })
		}
		a.rotate(6)
		run(2)
		a.rotate(6)
		run(1)
		eventually(t, "across rotations", func() bool { return len(s.all()) == len(want) })
		if err := stop(); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		run(2)
		a.rotate(6)
		run(1)
	}
	running(t, e, s)
	eventually(t, "the end", func() bool { return len(s.all()) == len(want) })
	if got := names(t, s); !slices.Equal(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
	if l := lostOf(s); len(l) != 0 {
		t.Errorf("said to be lost: %+v", l[0])
	}
}

func TestExec_FilesThatAreGone(t *testing.T) {
	a, e := newExec(t)
	s := &sink{}
	stop := running(t, e, s)
	a.run("first")
	eventually(t, "the first", func() bool { return len(s.all()) == 1 })
	_ = stop()
	for i := range 6 {
		a.run(fmt.Sprint("n", i))
		a.rotate(3)
	}
	a.run("now")
	stop = running(t, e, s)
	eventually(t, "what is left", func() bool { return slices.Contains(names(t, s), "now") })
	if got := names(t, s); !slices.Equal(got, []string{"first", "n4", "n5", "now"}) {
		t.Errorf("read %v", got)
	}
	l := lostOf(s)
	if len(l) != 1 || l[0].Count != 4 || l[0].Source != SourceExec || l[0].From == "" || l[0].To == "" {
		t.Errorf("lost: %+v", l)
	}
	_ = stop()

	// Emptied in its place, while it is read.
	stop = running(t, e, s)
	time.Sleep(50 * time.Millisecond)
	if err := os.Truncate(filepath.Join(a.dir, "audit.log"), 0); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	a.run("after")
	eventually(t, "after it was emptied", func() bool { return slices.Contains(names(t, s), "after") })
	if len(lostOf(s)) != 2 {
		t.Errorf("not said: %v", names(t, s))
	}
	_ = stop()
}

// The place names an event of several records: the rest of it is not another.
func TestExec_RestartInsideAnEvent(t *testing.T) {
	a, e := newExec(t)
	id := a.id()
	a.raw("type=LOGIN msg=audit(" + id + "): pid=1 uid=0 auid=1000 ses=9 res=1\ntype=SYSCALL msg=audit(" + id + "): success=yes auid=1000\ntype=PROCTITLE msg=audit(" + id + "): proctitle=\"x\"\n")
	s := &sink{}
	stop := running(t, e, s)
	eventually(t, "the login", func() bool { return len(s.all()) == 1 })
	_ = stop()
	running(t, e, s)
	a.run("next")
	eventually(t, "the next", func() bool { return slices.Contains(names(t, s), "next") })
	if n := len(s.all()); n != 2 {
		t.Errorf("%d events of 2", n)
	}
}

// What was written between the last read and a rotation is read before the next
// file.
func TestExec_WrittenBeforeARotation(t *testing.T) {
	a, e := newExec(t)
	root, err := os.OpenRoot(a.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	fw := &follow{root: root}
	defer fw.close()
	if err := fw.open("audit.log"); err != nil {
		t.Fatal(err)
	}
	if _, err := fw.line(); !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	a.run("late")
	a.rotate(5)
	if moved, gone, err := e.rotated(fw); !moved || gone || err != nil {
		t.Fatal(moved, gone, err)
	}
	if l, err := fw.line(); err != nil || !strings.Contains(l, "SYSCALL") {
		t.Errorf("%q %v", l, err)
	}
}

func TestRowRecord_Withheld(t *testing.T) {
	for what, details := range map[string]map[string]any{
		"a key that names one": {"pin_secret": 12},
		"a value inside it":    {"password": map[string]any{"is": []any{"x" + "1"}}},
		"a text":               {"reason": "--token hunter" + "2"},
		"not read":             {"a": "b"},
		"too long":             {"a": strings.Repeat("\"", 4000), "b": strings.Repeat("\"", 4000), "z": strings.Repeat("\"", 4000)},
	} {
		r := chain.RowOf(&audit.AuditEvent{ID: "e", Timestamp: time.Now(), Type: audit.EventTypeAuthorization, Severity: audit.SeverityInfo, Action: "x", Outcome: audit.OutcomeSuccess, Details: details}, 1<<20)
		if err := r.Place(1, "", 1); err != nil {
			t.Fatal(err)
		}
		if what == "too long" {
			r.Details = `{"a":"` + strings.Repeat("x", auditstream.MaxLine) + `"}`
		}
		if what == "not read" {
			r.Unreadable = "it is too long"
		}
		rec, err := rowRecord(r)
		if err != nil || !strings.HasPrefix(string(rec.Data), `{"withheld":`) {
			t.Errorf("%s: %.60s %v", what, rec.Data, err)
		}
	}
}

func TestExec_ALineWrittenInTwo(t *testing.T) {
	a, e := newExec(t)
	s := &sink{}
	running(t, e, s)
	_, r := a.command("halved")
	a.raw(r[:len(r)/2])
	time.Sleep(30 * time.Millisecond)
	a.raw(r[len(r)/2:])
	eventually(t, "the command", func() bool { return len(s.all()) == 1 })
	if c := commands(t, s)[0]; c.CWD != "/home/govan/tmp" || !slices.Equal(c.Args, []string{"halved"}) {
		t.Errorf("%+v", c)
	}
}

func FuzzRecord(f *testing.F) {
	a := &auditd{}
	_, r := a.command("sh", "a b")
	f.Add(r)
	f.Add("type=EXECVE msg=audit(1.000:1): a99999999999=1 a1[=2 a='")
	f.Fuzz(func(t *testing.T, in string) {
		j := &joiner{}
		for l := range strings.SplitSeq(in, "\n") {
			if r, ok := parseRecord(l); ok {
				j.add(r)
			}
		}
		for _, ev := range j.take(true) {
			r, err := (&Exec{}).record(ev)
			if err != nil {
				t.Fatal(err)
			}
			if err := (&sink{}).put(context.Background(), []auditstream.Record{r}, ""); err != nil {
				t.Fatalf("%q: no line: %v", r.Data, err)
			}
		}
	})
}

// fakeJournal is journalctl as a script over a file of entries: it knows the
// options the tap uses.
func fakeJournal(t *testing.T) (j *Journal, add func(e map[string]any), vacuum func(n int)) {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "entries")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	const script = `#!/bin/bash
f="$(dirname "$0")/entries"
after= from= follow= last=
for a in "$@"; do case "$a" in
--after-cursor=*) after="${a#--after-cursor=}" ;;
--cursor=*) from="${a#--cursor=}" ;;
--follow) follow=1 ;;
--lines=1) last=1 ;;
esac; done
[ -n "$follow" ] && printf '%s\n' "$@" end > "$(dirname "$0")/asked"
[ -n "$last" ] && { tail -n 1 "$f"; exit; }
c="${after:-$from}"; c="${c#*i=}"; c=$((16#${c%%;*}))
awk -v c="$c" -v after="$after" '{ match($0, /"N":"[0-9]+"/); n = substr($0, RSTART+5, RLENGTH-6) + 0; if (n > c || (n == c && after == "")) print }' "$f"
[ -n "$follow" ] && exec tail -n 0 -f "$f"
exit 0
`
	prog := filepath.Join(dir, "journalctl")
	if err := os.WriteFile(prog, []byte(script), 0o700); err != nil { //nolint:gosec // a program has to be run
		t.Fatal(err)
	}
	n := 0
	add = func(e map[string]any) {
		t.Helper()
		n++
		e["N"] = fmt.Sprint(n)
		e["__CURSOR"] = fmt.Sprintf("s=abc;i=%x;b=1", n)
		e["__REALTIME_TIMESTAMP"] = "1798284791844994"
		b, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		if _, err := f.Write(append(b, '\n')); err != nil {
			t.Fatal(err)
		}
	}
	vacuum = func(n int) {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(strings.Join(strings.SplitAfter(string(b), "\n")[n:], "")), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return &Journal{Program: prog, Units: []string{"zhen-agentd.service"}}, add, vacuum
}

func sudo(msg string) map[string]any {
	return map[string]any{"MESSAGE": msg, "SYSLOG_FACILITY": "4", "SYSLOG_IDENTIFIER": "sudo", "_EXE": "/usr/bin/sudo", "_COMM": "sudo", "_UID": "1000", "_AUDIT_LOGINUID": "1000", "_AUDIT_SESSION": "2", "_PID": "7", "_HOSTNAME": "west"}
}

func messages(t *testing.T, s *sink) (out []string) {
	t.Helper()
	for _, r := range s.all() {
		if r.Source != SourceJournal {
			out = append(out, "lost")
			continue
		}
		var l logged
		if err := json.Unmarshal(r.Data, &l); err != nil {
			t.Fatal(err)
		}
		if len(l.Auth) > 0 {
			out = append(out, "auth "+string(l.Auth))
		} else {
			out = append(out, l.Msg)
		}
	}
	return out
}

func TestJournal(t *testing.T) {
	j, add, vacuum := fakeJournal(t)
	add(sudo("before the first start"))
	s := &sink{}
	stop := running(t, j, s)
	eventually(t, "a place", func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.place != "" })
	time.Sleep(100 * time.Millisecond) // journalctl follows
	add(sudo("COMMAND=/usr/bin/git --password hunter" + "2"))
	add(map[string]any{"MESSAGE": `{"event_type":"auth","result":"allowed","subject":"stevie","token":"abc"}`, "SYSLOG_FACILITY": "3", "_SYSTEMD_UNIT": "zhen-agentd.service"})
	add(map[string]any{"MESSAGE": "what a service says of itself", "SYSLOG_FACILITY": "3", "_SYSTEMD_UNIT": "zhen-agentd.service"})
	e := sudo("")
	e["MESSAGE"] = []int{104, 105, 255}
	add(e)
	hook := map[string]any{"MESSAGE": "the tool was told a word", "SYSLOG_IDENTIFIER": "claude-code", "SYSLOG_FACILITY": "3"}
	add(hook)
	want := []string{"COMMAND=/usr/bin/git --password " + hidden("hunter"+"2"), `auth {"event_type":"auth","result":"allowed","subject":"stevie","token":"[REDACTED:assignment]"}`, "hi\uFFFD", hidden("the tool was told a word")}
	eventually(t, "four entries", func() bool { return slices.Equal(messages(t, s), want) })
	r := s.all()[0]
	var l logged
	_ = json.Unmarshal(r.Data, &l)
	if l.Exe != "/usr/bin/sudo" || l.UID != "1000" || l.AUID != "1000" || l.Ses != "2" || l.ID != "sudo" || l.Host != "west" || r.At != "2026-12-26T11:33:11.844994Z" || r.Place != "s=abc;i=2;b=1" {
		t.Errorf("%+v at %s, %s", l, r.At, r.Place)
	}
	if u := UnitOfDecision(s.all()[1].Data); u != "zhen-agentd.service" {
		t.Errorf("the decision's unit is %q", u)
	}
	if u := UnitOfDecision(r.Data); u != "" {
		t.Errorf("sudo is a decision of %q", u)
	}
	_ = stop()

	add(sudo("while nobody reads"))
	stop = running(t, j, s)
	eventually(t, "what came meanwhile", func() bool { m := messages(t, s); return m[len(m)-1] == "while nobody reads" })
	_ = stop()
	if n := len(s.all()); n != 5 {
		t.Errorf("%d entries, one of them twice: %v", n, messages(t, s))
	}

	// What the tap had come to is gone.
	for i := range 5 {
		add(sudo(fmt.Sprint("n", i)))
	}
	vacuum(9)
	stop = running(t, j, s)
	eventually(t, "what is left", func() bool { return slices.Equal(messages(t, s)[5:], []string{"lost", "n2", "n3", "n4"}) })
	if o := lostOf(s)[0]; o.Count != 2 || o.Source != SourceJournal {
		t.Errorf("%+v", o)
	}
	_ = stop()

	// The first entry left is read without the matches: one that is not for the
	// stream is not sent.
	add(sudo("n5"))
	add(map[string]any{"MESSAGE": "a program nobody asked for", "SYSLOG_IDENTIFIER": "nginx", "SYSLOG_FACILITY": "3", "_SYSTEMD_UNIT": "nginx.service"})
	add(sudo("n6"))
	vacuum(4)
	stop = running(t, j, s)
	eventually(t, "what is left again", func() bool { m := messages(t, s); return m[len(m)-1] == "n6" })
	_ = stop()
	if m := messages(t, s)[9:]; !slices.Equal(m, []string{"lost", "n6"}) {
		t.Errorf("after the second loss: %q", m)
	}
}

func TestJournal_Fails(t *testing.T) {
	j := &Journal{Program: filepath.Join(t.TempDir(), "none")}
	if err := j.Run(context.Background(), "", (&sink{}).put); err == nil {
		t.Error("no journalctl, and no error")
	}
	j.Program = "/bin/false"
	if err := j.Run(context.Background(), "s=1;i=1", (&sink{}).put); err == nil {
		t.Error("a journalctl that fails, and no error")
	}
	j, add, _ := fakeJournal(t)
	add(sudo("x"))
	if err := j.Run(context.Background(), "--vacuum-size=1", (&sink{}).put); err == nil || !strings.Contains(err.Error(), "no cursor") {
		t.Errorf("a place that is an option: %v", err)
	}
}

// table is audit_events as a slice.
type table struct {
	mu   sync.Mutex
	rows []*chain.Row
}

func (tb *table) add(t *testing.T, id, reason string) {
	t.Helper()
	tb.mu.Lock()
	defer tb.mu.Unlock()
	r := chain.RowOf(&audit.AuditEvent{ID: id, Timestamp: time.Now(), Type: audit.EventTypeAuthorization, Severity: audit.SeverityInfo, Action: "tool_call", Outcome: audit.OutcomeSuccess,
		Actor: &audit.Actor{ID: "claude-api/m", Type: "model"}, Details: map[string]any{"reason": reason}}, 0)
	prev := ""
	if n := len(tb.rows); n > 0 {
		prev = *tb.rows[n-1].ChainHash
	}
	if err := r.Place(int64(len(tb.rows)+1), prev, time.Now().UnixMicro()); err != nil {
		t.Fatal(err)
	}
	tb.rows = append(tb.rows, r)
}

func (tb *table) from(_ context.Context, from int64, most int) ([]*chain.Row, error) {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	i := int(min(from-1, int64(len(tb.rows))))
	return slices.Clone(tb.rows[i:min(i+most, len(tb.rows))]), nil
}

func TestAuditEvents(t *testing.T) {
	tb := &table{}
	tp := &AuditEvents{Rows: tb.from, Poll: time.Millisecond}
	s := &sink{}
	stop := running(t, tp, s)
	for i := range 450 {
		tb.add(t, fmt.Sprint("e", i), "ok")
	}
	eventually(t, "every row", func() bool { return len(s.all()) == 450 })
	_ = stop()
	tb.add(t, "secret", "used password=hunter"+"2")
	tb.add(t, "mail", "asked by someone@example.org")
	stop = running(t, tp, s)
	eventually(t, "two more", func() bool { return len(s.all()) == 452 })
	time.Sleep(20 * time.Millisecond)
	_ = stop()
	got := s.all()
	for i, r := range got {
		if i == 450 {
			var w auditstream.Withheld
			if err := json.Unmarshal(r.Data, &w); err != nil || w.Withheld == "" || w.Seq != 451 || w.Hash != *tb.rows[450].ChainHash || w.Previous != *tb.rows[449].ChainHash || strings.Contains(string(r.Data), "hunter") {
				t.Errorf("withheld: %s", r.Data)
			}
			continue
		}
		var row chain.Row
		if err := json.Unmarshal(r.Data, &row); err != nil {
			t.Fatal(err)
		}
		if h, err := row.ComputeV2(); err != nil || h != *row.ChainHash || *row.Seq != int64(i+1) {
			t.Fatalf("row %d does not give its hash: %v", i+1, err)
		}
	}

	// The Well is put back from a copy, and goes on differently.
	tb.mu.Lock()
	tb.rows = tb.rows[:10]
	tb.mu.Unlock()
	stop = running(t, tp, s)
	eventually(t, "from the beginning", func() bool { return len(s.all()) == 452+1+10 })
	_ = stop()
	if o := lostOf(s); len(o) != 1 || o[0].Source != auditstream.SourceAuditEvents {
		t.Errorf("%+v", o)
	}
	for i := range 5 {
		tb.add(t, fmt.Sprint("again", i), "ok")
	}
	tb.mu.Lock()
	tb.rows[9] = tb.rows[8]
	tb.mu.Unlock()
	stop = running(t, tp, s)
	eventually(t, "another row in its place", func() bool { return len(lostOf(s)) == 2 })
	_ = stop()
}

// A table that was put back from a copy and has gone on to the same place has
// another row there: it is read again from its beginning.
func TestAuditEvents_AnotherRowInThePlace(t *testing.T) {
	one, other := &table{}, &table{}
	for i := range 3 {
		one.add(t, fmt.Sprint("e", i), "ok")
		other.add(t, fmt.Sprint("e", i), "ok")
	}
	one.add(t, "e3", "ok")
	other.add(t, "x3", "ok")
	s := &sink{}
	stop := running(t, &AuditEvents{Rows: one.from, Poll: time.Millisecond}, s)
	eventually(t, "the first table", func() bool { return len(s.all()) == 4 })
	_ = stop()
	stop = running(t, &AuditEvents{Rows: other.from, Poll: time.Millisecond}, s)
	eventually(t, "the other from its beginning", func() bool { return len(s.all()) == 4+1+4 })
	_ = stop()
	if o := lostOf(s); len(o) != 1 || o[0].Source != auditstream.SourceAuditEvents {
		t.Errorf("%+v", o)
	}
}

func TestAuditEvents_AKeyThatNamesASecret(t *testing.T) {
	for s, want := range map[string]bool{
		`{"password":"x1"}`: true, `{"a":[{"api_key":12}]}`: true, `{"token":"[REDACTED:assignment]"}`: false,
		`{"input_sha256":"ab","input_tokens":5}`: false, `{"token":""}`: false, `text`: false,
	} {
		if secretKey(s) != want {
			t.Errorf("%s: %v", s, !want)
		}
	}
}

// An entry too long to read is said to be lost, and the next one is read.
func TestJournal_AnEntryTooLong(t *testing.T) {
	s := &sink{}
	next, err := json.Marshal(sudo("next"))
	if err != nil {
		t.Fatal(err)
	}
	in := `{"MESSAGE":"` + strings.Repeat("x", 2*maxEntry) + "\"}\n" + string(next) + "\n"
	if err := (&Journal{}).read(context.Background(), bufio.NewReaderSize(strings.NewReader(in), maxEntry), s.put); !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	if m := messages(t, s); !slices.Equal(m, []string{"lost", "next"}) || lostOf(s)[0].Count != 1 {
		t.Errorf("%q, %+v", m, lostOf(s))
	}
}

// A service's decision longer than a line may hold is cut, not sent whole.
func TestJournal_ALongDecision(t *testing.T) {
	e := entry{"MESSAGE": `{"event_type":"auth","result":"allowed","subject":"` + strings.Repeat("x", 500) + `"}`, "SYSLOG_FACILITY": "4"}
	r, ok, err := (&Journal{Max: 100}).record(e)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	var l logged
	if err := json.Unmarshal(r.Data, &l); err != nil {
		t.Fatal(err)
	}
	if len(l.Auth) != 0 || l.Msg == "" || len(l.Msg) > 200 {
		t.Errorf("auth of %d bytes, msg of %d", len(l.Auth), len(l.Msg))
	}
}

// journalctl is asked for the services of the settings too.
func TestJournal_AsksForTheUnits(t *testing.T) {
	j, add, _ := fakeJournal(t)
	add(sudo("x"))
	s := &sink{}
	stop := running(t, j, s)
	asked := func() string {
		b, _ := os.ReadFile(filepath.Join(filepath.Dir(j.Program), "asked"))
		return string(b)
	}
	eventually(t, "the question", func() bool { return strings.HasSuffix(asked(), "\nend\n") })
	_ = stop()
	if want := "\nSYSLOG_IDENTIFIER=claude-code\n+\n_SYSTEMD_UNIT=zhen-agentd.service\nend\n"; !strings.HasSuffix(asked(), want) {
		t.Errorf("asked for %q, want it to end in %q", asked(), want)
	}
}
