// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"go/parser"
	"go/token"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// bastionRig serves the bastion persona on a loopback port.
func bastionRig(t *testing.T) (*persona, *lockedBuf, string) {
	t.Helper()
	ps, log := testPersona(t, threePersonas, "bastion")
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go ps.bastion(c)
		}
	}()
	return ps, log, l.Addr().String()
}

func dialSSH(addr, user, pw string) (*ssh.Client, error) {
	return ssh.Dial("tcp", addr, &ssh.ClientConfig{User: user, Auth: []ssh.AuthMethod{ssh.Password(pw)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 5 * time.Second})
}

// root/root is taken on the third try from a source (ADR-154 D5); no other
// pair ever is.
func TestBastionThirdTry(t *testing.T) {
	ps, log, addr := bastionRig(t)
	for _, pair := range [][2]string{{"root", "toor"}, {"admin", "root"}, {"root", "root"}, {"root", "root"}} {
		if c, err := dialSSH(addr, pair[0], pair[1]); err == nil {
			_ = c.Close()
			t.Fatalf("%s/%s let in too early", pair[0], pair[1])
		}
	}
	c, err := dialSSH(addr, "root", "root")
	if err != nil {
		t.Fatalf("the third root/root: %v", err)
	}
	_ = c.Close()
	if ps.m.taken["root-login"].Value() != 1 || ps.m.auth["password"].Value() != 5 {
		t.Fatalf("taken %v, attempts %v", ps.m.taken["root-login"].Value(), ps.m.auth["password"].Value())
	}
	// The password does not change: this source gets in again at once.
	c, err = dialSSH(addr, "root", "root")
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	if c, err := dialSSH(addr, "root", "hunter2-secret"); err == nil {
		_ = c.Close()
		t.Fatal("another password let in")
	}
	if l := log.String(); strings.Contains(l, "hunter2") || strings.Contains(l, `"toor"`) || !strings.Contains(l, `"outcome":"bait_taken"`) {
		t.Fatalf("log: %s", l)
	}
}

func rootSession(t *testing.T, addr string) *ssh.Client {
	t.Helper()
	for i := range 3 {
		c, err := dialSSH(addr, "root", "root")
		if err == nil {
			return c
		}
		if i == 2 {
			t.Fatal(err)
		}
	}
	return nil
}

// Forwarding, agent, X11, sftp, scp and exec are all refused.
func TestBastionRefuses(t *testing.T) {
	_, _, addr := bastionRig(t)
	c := rootSession(t, addr)
	defer func() { _ = c.Close() }()
	if conn, err := c.Dial("tcp", "127.0.0.1:22"); err == nil {
		_ = conn.Close()
		t.Error("direct-tcpip opened")
	}
	if l, err := c.Listen("tcp", "127.0.0.1:0"); err == nil {
		_ = l.Close()
		t.Error("tcpip-forward granted")
	}
	for name, try := range map[string]func(*ssh.Session) error{
		"exec":      func(s *ssh.Session) error { return s.Start("id") },
		"scp":       func(s *ssh.Session) error { return s.Start("scp -t /tmp") },
		"sftp":      func(s *ssh.Session) error { return s.RequestSubsystem("sftp") },
		"x11":       func(s *ssh.Session) error { return requestOK(s, "x11-req") },
		"agent":     func(s *ssh.Session) error { return requestOK(s, "auth-agent-req@openssh.com") },
		"setenv ok": func(s *ssh.Session) error { return nil },
	} {
		s, err := c.NewSession()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := try(s); err == nil && name != "setenv ok" {
			t.Errorf("%s granted", name)
		}
		_ = s.Close()
	}
}

func requestOK(s *ssh.Session, kind string) error {
	ok, err := s.SendRequest(kind, true, nil)
	if err != nil {
		return err
	}
	if !ok {
		return io.ErrUnexpectedEOF
	}
	return nil
}

// The shell answers from its table, logs what is typed escaped, and ends on
// exit.
func TestBastionShell(t *testing.T) {
	ps, log, addr := bastionRig(t)
	c := rootSession(t, addr)
	defer func() { _ = c.Close() }()
	src := `"src":"` + c.LocalAddr().String() + `"`
	s, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RequestPty("xterm", 24, 80, ssh.TerminalModes{}); err != nil {
		t.Fatal(err)
	}
	in, _ := s.StdinPipe()
	var out bytes.Buffer
	s.Stdout = &out
	if err := s.Shell(); err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("A", 300)
	_, _ = io.WriteString(in, "id\rcat .ssh/config\rfoo$(x)\x1b\r"+long+"\rexit\r")
	done := make(chan error, 1)
	go func() { done <- s.Wait() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("exit did not end the session:\n%q", out.String())
	}
	got := out.String()
	for _, want := range []string{"uid=0(root)", "Host web", "10.99.13.3", "foo$(x): command not found", "root@bastion:~# "} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%q", want, got)
		}
	}
	if ps.m.read["ssh-config"].Value() != 1 {
		t.Fatalf("ssh-config read %v", ps.m.read["ssh-config"].Value())
	}
	l := log.String()
	if !strings.Contains(l, `"event":"command",`+src+`,"line":"foo$(x)"`) || !strings.Contains(l, `"event":"bait_read",`+src+`,"bait":"ssh-config"`) || strings.Contains(l, "\x1b") {
		t.Errorf("command log: %s", l)
	}
	if strings.Contains(l, strings.Repeat("A", 257)) || !strings.Contains(l, strings.Repeat("A", 256)) {
		t.Error("a long command is not cut at 256")
	}
}

// The fake shell may import nothing that reaches the host (ADR-154 P1).
func TestFakeShellImports(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "fakeshell.go", nil, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{"fmt": true, "io": true, "net/netip": true, "path": true, "strings": true, "time": true}
	for _, im := range f.Imports {
		p, _ := strconv.Unquote(im.Path.Value)
		if !allowed[p] {
			t.Errorf("fakeshell.go imports %s", p)
		}
	}
}

func mustAddr(s string) netip.Addr { return netip.MustParseAddr(s) }

type rw struct {
	io.Reader
	io.Writer
}

func testShell() (*fakeShell, *[]string, *[]string) {
	var cmds, reads []string
	return &fakeShell{host: "bastion", addr: mustAddr("10.99.13.2"), user: "root",
		peers: []peerInfo{{"router", kindRouter, mustAddr("10.99.13.1")}, {"web", kindWeb, mustAddr("10.99.13.3")}},
		start: time.Now(), now: time.Now,
		onCommand: func(l string) { cmds = append(cmds, l) }, onRead: func(b string) { reads = append(reads, b) }}, &cmds, &reads
}

// D4: each command kept to 256 octets, escaped; at most 200 a session, and
// the session ends there.
func TestSessionLogBounds(t *testing.T) {
	f, cmds, _ := testShell()
	var in strings.Builder
	for i := range 250 {
		in.WriteString("echo " + strconv.Itoa(i) + "\r")
	}
	var out bytes.Buffer
	f.run(rw{strings.NewReader(in.String()), &out})
	if len(*cmds) != maxCommands {
		t.Fatalf("%d commands logged", len(*cmds))
	}
	f, cmds, _ = testShell()
	f.run(rw{strings.NewReader(strings.Repeat("\xc3\xa9", 400) + "\r"), &out})
	if len(*cmds) != 1 || len((*cmds)[0]) > maxCommandLog*4 || strings.ContainsAny((*cmds)[0], "\xc3\xa9") {
		t.Fatalf("%q", *cmds)
	}
}

func TestFakeShellAnswers(t *testing.T) {
	f, _, reads := testShell()
	for cmd, want := range map[string]string{
		"whoami":            "root",
		"hostname":          "bastion",
		"pwd":               "/root",
		"uname -a":          "Linux bastion ",
		"ip a":              "10.99.13.2",
		"ls -la":            ".bash_history",
		"cat .bash_history": "ssh deploy@web",
		"cat /etc/passwd":   "deploy:x:1000",
		"sudo id":           "uid=0(root)",
		"curl http://x.y":   "Could not resolve host",
		"cat /etc/shadow":   "root:!:",
		"nc -e /bin/sh":     "nc: command not found",
	} {
		got, _ := f.answer(cmd)
		if !strings.Contains(got, want) {
			t.Errorf("%q: %q, want %q", cmd, got, want)
		}
	}
	if len(*reads) != 1 || (*reads)[0] != "history" {
		t.Fatalf("reads %v", *reads)
	}
	if _, exit := f.answer("logout"); !exit {
		t.Fatal("logout does not end the session")
	}
}

// Whatever is typed, the shell never panics and answers printable ASCII,
// CR, LF and backspace only, in lines of at most 4 KiB.
func FuzzFakeShell(f *testing.F) {
	f.Add([]byte("id\rls -la\rcat .ssh/config\rexit\r"))
	f.Add([]byte("\x1b[A\x7f\x7f\x03\x04"))
	f.Add([]byte("cat " + strings.Repeat("../", 500) + "\r"))
	f.Fuzz(func(t *testing.T, in []byte) {
		sh, _, _ := testShell()
		var out bytes.Buffer
		sh.run(rw{bytes.NewReader(in), &out})
		for _, line := range strings.Split(out.String(), "\n") {
			if len(line) > 4<<10 {
				t.Fatalf("a line of %d bytes", len(line))
			}
		}
		for _, c := range out.Bytes() {
			if (c < 0x20 && c != '\r' && c != '\n' && c != '\b') || c > 0x7e {
				t.Fatalf("byte %#x out", c)
			}
		}
	})
}
