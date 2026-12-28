// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"unheaded/pkg/auditstream/receive"
)

// proc is one of the two programs, running.
type proc struct {
	cmd *exec.Cmd
	log *bytes.Buffer
}

func start(t *testing.T, bin string, args ...string) *proc {
	t.Helper()
	p := &proc{cmd: exec.Command(bin, args...), log: &bytes.Buffer{}}
	p.cmd.Stderr = p.log
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.cmd.Process.Kill(); _ = p.cmd.Wait() })
	return p
}

func (p *proc) end(t *testing.T, sig syscall.Signal) {
	t.Helper()
	if err := p.cmd.Process.Signal(sig); err != nil {
		t.Fatalf("%v:\n%s", err, p.log)
	}
	err := p.cmd.Wait()
	if sig == syscall.SIGTERM && err != nil {
		t.Fatalf("%v:\n%s", err, p.log)
	}
}

func freePort(t *testing.T) string {
	t.Helper()
	// The program binds it later: an address no other test listens on.
	l, err := net.Listen("tcp", "127.77.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().String()
}

func write(t *testing.T, name string, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

type obj = map[string]any

// The two real programs with their settings and keys, one sender and two
// receivers: killed, started again, stopped, and their files judged as the
// author would.
func TestBothPrograms(t *testing.T) {
	if testing.Short() {
		t.Skip("builds two programs")
	}
	dir := t.TempDir()
	out, err := exec.Command("go", "build", "-o", dir+"/", "unheaded/cmd/audit-receiver", "unheaded/cmd/audit-sender").CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	receiver, sender := dir+"/audit-receiver", dir+"/audit-sender"
	do := func(want int, bin string, args ...string) string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		c := exec.Command(bin, args...)
		c.Stdout, c.Stderr = &stdout, &stderr
		_ = c.Run()
		if code := c.ProcessState.ExitCode(); code != want {
			t.Fatalf("%s %v: exit %d, want %d: %s%s", filepath.Base(bin), args, code, want, stdout.String(), stderr.String())
		}
		return stdout.String()
	}
	for _, d := range []string{"west", "box", "orion", "box/data", "box/state", "orion/data", "orion/state", "west/state", "audit"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	print1 := do(0, sender, "keygen", "--dir", dir+"/west")
	if do(0, receiver, "fingerprint", "--cert", dir+"/west/stream.crt") != print1 {
		t.Error("the two programs do not agree on a fingerprint")
	}
	do(2, sender, "keygen", "--dir", dir+"/west") // nothing is overwritten
	addrs := map[string]string{}
	for name, stream := range map[string]string{"box": "west/full", "orion": "west/zhen"} {
		do(0, receiver, "keygen", "--dir", dir+"/"+name)
		addrs[name] = freePort(t)
		write(t, dir+"/"+name+".json", obj{"name": name, "listen": addrs[name], "data_dir": dir + "/" + name + "/data", "state_dir": dir + "/" + name + "/state",
			"key_file": dir + "/" + name + "/stream.key", "cert_file": dir + "/" + name + "/stream.crt",
			"senders": []obj{{"name": "west", "cert_file": dir + "/west/stream.crt", "streams": []string{stream}}}, "limits": obj{"min_free_bytes": 0, "warn_used_percent": 100}})
	}
	write(t, dir+"/west.json", obj{"sender": "west", "state_dir": dir + "/west/state", "key_file": dir + "/west/stream.key", "cert_file": dir + "/west/stream.crt",
		"full": obj{"address": addrs["box"], "cert_file": dir + "/box/stream.crt"}, "zhen": obj{"address": addrs["orion"], "cert_file": dir + "/orion/stream.crt"},
		"zhen_filter": obj{"sources": []string{"exec"}}, "exec": obj{"dir": dir + "/audit", "file": "audit.log"}, "textfile": dir + "/audit-stream.prom", "beat": "1s"})

	n := 0
	command := func(k int) {
		t.Helper()
		f, err := os.OpenFile(dir+"/audit/audit.log", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		for range k {
			n++
			m := fmt.Sprintf(" msg=audit(1798284873.%03d:%d): ", n, n)
			_, _ = fmt.Fprintf(f, "type=SYSCALL%ssuccess=yes auid=1000\ntype=EXECVE%sargc=1 a0=\"c%d\"\ntype=PROCTITLE%sproctitle=\"x\"\n", m, m, n, m)
		}
	}
	has := func(name string) int {
		files, _ := filepath.Glob(dir + "/" + name + "/data/west/*/*.jsonl")
		k := 0
		for _, f := range files {
			b, _ := os.ReadFile(f)
			k += bytes.Count(b, []byte(`"src":"exec"`))
		}
		return k
	}
	var box, orion, west *proc
	arrive := func() {
		t.Helper()
		for range 6000 {
			if has("box") >= n && has("orion") >= n {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("%d and %d of %d arrived\nbox: %s\norion: %s\nwest: %s", has("box"), has("orion"), n, box.log, orion.log, west.log)
	}
	command(3)
	box, orion = start(t, receiver, "run", "--config", dir+"/box.json"), start(t, receiver, "run", "--config", dir+"/orion.json")
	west = start(t, sender, "run", "--config", dir+"/west.json")
	arrive()
	west.end(t, syscall.SIGKILL)
	command(20)
	box.end(t, syscall.SIGKILL)
	west = start(t, sender, "run", "--config", dir+"/west.json")
	command(20)
	box = start(t, receiver, "run", "--config", dir+"/box.json")
	arrive()
	for range 6000 { // until a beat came with what the other one has
		if run([]string{"heads", "--data", dir + "/orion/data"}, io.Discard, io.Discard) == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	west.end(t, syscall.SIGTERM)
	if b, err := os.ReadFile(dir + "/audit-stream.prom"); err != nil || !strings.Contains(string(b), `audit_stream_backlog_lines{stream="west/full"} 0`) {
		t.Errorf("the metrics: %v\n%s", err, b)
	}
	box.end(t, syscall.SIGTERM)
	orion.end(t, syscall.SIGTERM)
	if has("box") != n || has("orion") != n {
		t.Errorf("%d and %d lines of %d", has("box"), has("orion"), n)
	}

	do(0, receiver, "verify", "--data", dir+"/box/data")
	heads := do(0, receiver, "heads", "--data", dir+"/orion/data")
	if err := os.WriteFile(dir+"/heads.jsonl", []byte(heads), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := do(0, receiver, "verify", "--data", dir+"/box/data", "--heads", dir+"/heads.jsonl"); !strings.Contains(got, `"matched"`) {
		t.Errorf("nothing was compared: %s", got)
	}
	do(2, receiver, "verify", "--data", dir+"/orion/data", "--heads", dir+"/heads.jsonl") // they name nothing that is there
	do(2, receiver, "heads", "--data", dir+"/box/data")
	// A line taken out: each that is left is whole, the chain is not.
	files, _ := filepath.Glob(dir + "/orion/data/west/zhen/*.jsonl")
	b, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	ls := bytes.SplitAfter(b, []byte("\n"))
	if err := os.WriteFile(files[0], bytes.Join(slices.Delete(ls, 3, 4), nil), 0o600); err != nil {
		t.Fatal(err)
	}
	var heard, errs bytes.Buffer
	if code := run([]string{"heads", "--data", dir + "/orion/data"}, &heard, &errs); code != 1 || !strings.Contains(errs.String(), " 0 lines are none") {
		t.Errorf("a chain with a line out of it: %d %s", code, errs.String())
	}

	files, _ = filepath.Glob(dir + "/box/data/west/full/*.jsonl")
	b, err = os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files[0], bytes.Replace(b, []byte(`"c2"`), []byte(`"c9"`), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := do(1, receiver, "verify", "--data", dir+"/box/data"); !strings.Contains(got, "no line of the stream as it was written") {
		t.Errorf("a changed line: %s", got)
	}
}

func TestExample(t *testing.T) {
	if _, err := receive.ReadConfig("../../deploy/audit-receiver/receiver.json.example"); err != nil {
		t.Error(err)
	}
}

func TestUsage(t *testing.T) {
	for _, c := range []struct {
		args []string
		code int
		want string
	}{
		{nil, 2, "a command is missing"}, {[]string{"list"}, 2, "unknown command"}, {[]string{"--help"}, 0, "append"}, {[]string{"--version"}, 0, "(unheaded)"},
		{[]string{"--man"}, 0, ".TH"}, {[]string{"verify"}, 2, "--data"}, {[]string{"keygen"}, 2, "--dir"}, {[]string{"run", "--config", "/nonexistent"}, 2, "no such file"},
		{[]string{"run", "x"}, 2, "x"}, {[]string{"verify", "--help"}, 0, "--heads"},
	} {
		var out, errs bytes.Buffer
		if code := run(c.args, &out, &errs); code != c.code || !strings.Contains(out.String()+errs.String(), c.want) {
			t.Errorf("%v: exit %d, %s%s", c.args, code, out.String(), errs.String())
		}
	}
}
