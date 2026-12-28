// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// lockedBuf is a log sink the test can read while the server writes.
type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

type rig struct {
	s    *server
	log  *lockedBuf
	port map[string]int
}

// start runs a honeypot on loopback and checks no goroutine outlives it.
func start(t *testing.T, limits string, decoys ...string) *rig {
	t.Helper()
	before := runtime.NumGoroutine()
	r := &rig{log: &lockedBuf{}, port: map[string]int{}}
	src := "listen: [\"127.0.0.1\"]\nmetrics_listen: \"\"\nstate_dir: " + t.TempDir() + "\nlimits: {" + limits + "}\ndecoys:\n"
	for _, d := range decoys {
		name, _, _ := strings.Cut(d, ",")
		r.port[name] = freePort(t)
		src += fmt.Sprintf("  - {name: %s, port: %d}\n", d, r.port[name])
	}
	c, err := parseConfig(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	if r.s, err = newServer(c, r.log); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	if err := r.s.listen(ctx); err != nil {
		t.Fatal(err)
	}
	go func() { done <- r.s.serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("serve: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("serve did not stop")
		}
		for range 100 {
			if runtime.NumGoroutine() <= before+1 {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Errorf("%d goroutines, %d before", runtime.NumGoroutine(), before)
	})
	return r
}

func (r *rig) dial(t *testing.T, name string) net.Conn {
	t.Helper()
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", r.port[name]), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	t.Cleanup(func() { c.Close() })
	return c
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 200 {
		if ok() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("never: %s", what)
}

// ended wants c closed by the other side: a read that merely runs into this
// side's own deadline is a connection left open.
func ended(t *testing.T, what string, c net.Conn) {
	t.Helper()
	_, err := io.Copy(io.Discard, c)
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		t.Fatalf("%s: still open", what)
	}
}

func (r *rig) conns(name string) float64 { return r.s.m.conns[name].Value() }

func TestDecoyCountsAtAccept(t *testing.T) {
	r := start(t, "read_timeout: 1s", "t, kind: silent")
	if r.conns("t") != 0 {
		t.Fatal("not zero at the start")
	}
	c := r.dial(t, "t") // not a byte sent
	eventually(t, "counted", func() bool { return r.conns("t") == 1 })
	c.Close()
	want := fmt.Sprintf(`"event":"connection","decoy":"t","port":%d,"src":"%s"`, r.port["t"], c.LocalAddr())
	eventually(t, "logged with who and where", func() bool { return strings.Contains(r.log.String(), want) })
}

func TestDecoyBannerOnceThenReads(t *testing.T) {
	r := start(t, "read_timeout: 2s, log_bytes: 12", `t, kind: banner, banner: "login: "`)
	c := r.dial(t, "t")
	if _, err := io.WriteString(c, "root\r\n\x1b[2J"+strings.Repeat("A", 100)); err != nil {
		t.Fatal(err)
	}
	_ = c.(*net.TCPConn).CloseWrite()
	got, _ := io.ReadAll(c)
	if string(got) != "login: " {
		t.Fatalf("%q", got)
	}
	eventually(t, "logged", func() bool { return strings.Contains(r.log.String(), `root\\x0d\\x0a\\x1b[2JAA"`) })
	if strings.ContainsRune(r.log.String(), 0x1b) || strings.Contains(r.log.String(), "AAA") {
		t.Fatalf("raw or over-long bytes in the log: %q", r.log.String())
	}
}

func TestDecoyStopsAtReadBytes(t *testing.T) {
	r := start(t, "read_timeout: 5s, read_bytes: 100, log_bytes: 10", "t, kind: silent")
	c := r.dial(t, "t")
	_, _ = c.Write(bytes.Repeat([]byte("x"), 5000))
	ended(t, "after read_bytes", c)
	eventually(t, "bytes counted", func() bool { return r.s.m.bytes["t"].Value() == 100 })
}

func TestDecoyDeadline(t *testing.T) {
	r := start(t, "read_timeout: 150ms", "t, kind: silent")
	c := r.dial(t, "t")
	t0 := time.Now()
	if _, err := c.Read(make([]byte, 1)); err == nil || time.Since(t0) > 2*time.Second {
		t.Fatalf("err %v after %v", err, time.Since(t0))
	}
}

// A client that drips a byte at a time does not extend its life.
func TestDecoySlowlorisEnds(t *testing.T) {
	r := start(t, "read_timeout: 300ms", "t, kind: http")
	c := r.dial(t, "t")
	t0 := time.Now()
	for time.Since(t0) < 3*time.Second {
		if _, err := c.Write([]byte("G")); err != nil {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if time.Since(t0) > 2*time.Second {
		t.Fatal("kept open by dripping")
	}
}

func TestDecoyCaps(t *testing.T) {
	r := start(t, "read_timeout: 3s, max_conns: 3, max_conns_per_source: 2", "t, kind: silent", "u, kind: silent")
	r.dial(t, "t")
	r.dial(t, "u")
	eventually(t, "two open", func() bool { return r.conns("t")+r.conns("u") == 2 })
	c := r.dial(t, "t") // third from this address
	ended(t, "over the per-source cap", c)
	if v := r.s.m.refused["max_conns_per_source"].Value(); v != 1 {
		t.Fatalf("refused %v", v)
	}
	if r.conns("t") != 2 {
		t.Fatal("a refused connection is still a touch and must count")
	}
}

func TestDecoyMaxConns(t *testing.T) {
	r := start(t, "read_timeout: 3s, max_conns: 1, max_conns_per_source: 1", "t, kind: silent")
	r.dial(t, "t")
	eventually(t, "one open", func() bool { return r.conns("t") == 1 })
	c := r.dial(t, "t")
	ended(t, "over max_conns", c)
	if r.s.m.refused["max_conns"].Value() != 1 {
		t.Fatal("not counted")
	}
}

func TestDecoySourceFreedOnClose(t *testing.T) {
	r := start(t, "read_timeout: 3s, max_conns: 1, max_conns_per_source: 1", "t, kind: silent")
	for i := range 5 {
		c := r.dial(t, "t")
		eventually(t, "counted", func() bool { return r.conns("t") == float64(i+1) })
		c.Close()
		eventually(t, "freed", func() bool { r.s.mu.Lock(); defer r.s.mu.Unlock(); return r.s.open == 0 && len(r.s.bySource) == 0 })
	}
	if r.s.m.refused["max_conns"].Value() != 0 {
		t.Fatal("a slot leaked")
	}
}

func TestDecoyHTTP(t *testing.T) {
	r := start(t, "read_timeout: 2s", "t, kind: http")
	c := r.dial(t, "t")
	_, _ = io.WriteString(c, "GET /admin HTTP/1.1\r\nHost: x\r\n\r\nGET /again HTTP/1.1\r\n\r\n")
	got, _ := io.ReadAll(c)
	if !strings.HasPrefix(string(got), "HTTP/1.1 401 ") || strings.Count(string(got), "HTTP/1.1") != 1 || !strings.Contains(string(got), "Connection: close") {
		t.Fatalf("%q", got)
	}
}

// A port something else holds is named and never taken; the rest start.
func TestDecoyHeldPort(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	held := l.Addr().(*net.TCPAddr).Port
	c, err := parseConfig(strings.NewReader(fmt.Sprintf("listen: [\"127.0.0.1\"]\nmetrics_listen: \"\"\nstate_dir: %s\ndecoys:\n  - {name: a, kind: silent, port: %d}\n  - {name: b, kind: silent, port: %d}\n",
		t.TempDir(), held, freePort(t))))
	if err != nil {
		t.Fatal(err)
	}
	var log lockedBuf
	s, err := newServer(c, &log)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.listen(context.Background()); err != nil {
		t.Fatalf("one held port must not stop the rest: %v", err)
	}
	defer s.close()
	if !strings.Contains(log.String(), `"decoy":"a"`) || !strings.Contains(log.String(), "in use") {
		t.Fatalf("not named: %s", log.String())
	}
	if len(s.up) != 1 || s.up[0].Name != "b" {
		t.Fatalf("up %+v", s.up)
	}
	var m bytes.Buffer
	_ = s.m.reg.Gather(&m)
	if strings.Contains(m.String(), `decoys{decoy="a"`) || !strings.Contains(m.String(), `decoys{decoy="b"`) {
		t.Fatalf("%s", m.String())
	}
	// With none left it is an error: a honeypot with no decoy is blind.
	c.Decoys = c.Decoys[:1]
	s2, _ := newServer(c, &log)
	if err := s2.listen(context.Background()); err == nil {
		t.Fatal("no decoy up and no error")
	}
}

// A listener's address need not exist yet (wg0 at boot).
func TestDecoyFreebind(t *testing.T) {
	c, err := parseConfig(strings.NewReader(fmt.Sprintf("listen: [\"192.0.2.77\", \"2001:db8::77\"]\nmetrics_listen: \"\"\nstate_dir: %s\ndecoys:\n  - {name: a, kind: silent, port: %d}\n", t.TempDir(), freePort(t))))
	if err != nil {
		t.Fatal(err)
	}
	s, err := newServer(c, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.listen(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer s.close()
	if len(s.listeners) != 2 {
		t.Fatalf("%d listeners", len(s.listeners))
	}
}

func TestEscape(t *testing.T) {
	if got := escape([]byte("a\x00\"\\é\n"), 100); got != `a\x00"\x5c\xc3\xa9\x0a` {
		t.Fatalf("%s", got)
	}
	if got := escape([]byte("abcdef"), 3); got != "abc" {
		t.Fatalf("%s", got)
	}
}

func FuzzEscape(f *testing.F) {
	f.Add([]byte("a\x1b[2J\n"), 5)
	f.Fuzz(func(t *testing.T, b []byte, n int) {
		n &= 0xfff
		s := escape(b, n)
		if len(s) > 4*n {
			t.Fatalf("%d bytes from %d", len(s), n)
		}
		for i := range len(s) {
			if s[i] < 0x20 || s[i] > 0x7e {
				t.Fatalf("%q", s)
			}
		}
	})
}

// --- SSH ---

func sshTry(r *rig, user string, auth ...ssh.AuthMethod) error {
	c, err := ssh.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", r.port["s"]), &ssh.ClientConfig{User: user, Auth: auth,
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 3 * time.Second, ClientVersion: "SSH-2.0-drill"})
	if err == nil {
		c.Close()
		return nil
	}
	return err
}

func TestSSHNeverLetsIn(t *testing.T) {
	r := start(t, "read_timeout: 3s", "s, kind: ssh")
	if r.s.m.auth["s"]["password"].Value() != 0 || r.s.m.auth["s"]["publickey"].Value() != 0 {
		t.Fatal("auth counters must exist at 0")
	}
	const pw = "tripwire-secret-9c1"
	for range 2 {
		if sshTry(r, "ro\x1bot", ssh.Password(pw)) == nil {
			t.Fatal("let in with a password")
		}
	}
	if sshTry(r, "root", ssh.Password(pw+"x")) == nil {
		t.Fatal("let in with a password")
	}
	eventually(t, "three passwords", func() bool { return r.s.m.auth["s"]["password"].Value() == 3 })
	eventually(t, "three lines", func() bool { return strings.Count(r.log.String(), `"event":"connection"`) == 3 })
	log := r.log.String()
	// "9c1" alone also turns up in random HMAC hex (1 run in ~70 failed);
	// "secret-" cannot.
	if strings.Contains(log, pw) || strings.Contains(log, "secret-") {
		t.Fatalf("the password is in the log: %s", log)
	}
	if !strings.Contains(log, `SSH-2.0-drill`) || !strings.Contains(log, `ro\\x1bot`) || !strings.Contains(log, `"pw_len":19`) || strings.ContainsRune(log, 0x1b) {
		t.Fatalf("%s", log)
	}
	// The same password gives the same HMAC, another one another.
	var macs []string
	for _, l := range strings.Split(log, "\n") {
		if _, after, ok := strings.Cut(l, `"pw_hmac":"`); ok {
			macs = append(macs, after[:strings.IndexByte(after, '"')])
		}
	}
	if len(macs) != 3 || macs[0] != macs[1] || macs[1] == macs[2] || len(macs[0]) < 16 {
		t.Fatalf("%v", macs)
	}
}

func TestSSHPublicKeyAndKeyboard(t *testing.T) {
	r := start(t, "read_timeout: 3s", "s, kind: ssh")
	key := testKey(t)
	if sshTry(r, "root", ssh.PublicKeys(key)) == nil {
		t.Fatal("let in with a key")
	}
	eventually(t, "publickey", func() bool { return r.s.m.auth["s"]["publickey"].Value() >= 1 })
	const pw = "typed-at-a-prompt"
	if sshTry(r, "root", ssh.KeyboardInteractive(func(_, _ string, qs []string, _ []bool) ([]string, error) {
		a := make([]string, len(qs))
		for i := range a {
			a[i] = pw
		}
		return a, nil
	})) == nil {
		t.Fatal("let in by keyboard-interactive")
	}
	eventually(t, "keyboard", func() bool { return r.s.m.auth["s"]["keyboard-interactive"].Value() == 1 })
	eventually(t, "logged", func() bool { return strings.Count(r.log.String(), `"event":"connection"`) == 2 })
	if strings.Contains(r.log.String(), pw) {
		t.Fatal("the typed password is in the log")
	}
}

// One connection may try six times; each try is counted, and the log line
// holds every password's HMAC and length. The handshake is longer than
// read_bytes and never kept.
func TestSSHManyTriesOnOneConnection(t *testing.T) {
	r := start(t, "read_timeout: 10s, read_bytes: 100, log_bytes: 100", "s, kind: ssh")
	n := 0
	if sshTry(r, "root", ssh.RetryableAuthMethod(ssh.PasswordCallback(func() (string, error) {
		n++
		return strings.Repeat("p", n), nil
	}), 20)) == nil {
		t.Fatal("let in")
	}
	eventually(t, "logged", func() bool { return strings.Contains(r.log.String(), `"event":"connection"`) })
	if v := r.s.m.auth["s"]["password"].Value(); v != maxAttempts {
		t.Errorf("%v passwords tried on one connection, want %d", v, maxAttempts)
	}
	if l := r.log.String(); !strings.Contains(l, `"pw_lens":[1,2,3,4,5,6]`) || strings.Contains(l, `"data"`) {
		t.Errorf("log: %s", l)
	}
}

func TestSSHStalls(t *testing.T) {
	r := start(t, "read_timeout: 300ms", "s, kind: ssh")
	c := r.dial(t, "s")
	t0 := time.Now()
	_, _ = io.ReadAll(c)
	if time.Since(t0) > 2*time.Second {
		t.Fatal("a silent client was kept")
	}
}

func FuzzSSHPreamble(f *testing.F) {
	f.Add([]byte("SSH-2.0-x\r\n"))
	f.Add([]byte("GET / HTTP/1.0\r\n\r\n"))
	f.Add(append([]byte("SSH-2.0-x\r\n"), 0, 0, 1, 0x14, 5, 20))
	c := defaults()
	c.StateDir = f.TempDir()
	c.Limits.ReadTimeout = 200 * time.Millisecond
	s, err := newServer(c, io.Discard)
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		cl, sv := net.Pipe()
		done := make(chan struct{})
		go func() { s.serveConn(sv, Decoy{Name: "ssh", Kind: kindSSH, Banner: defaultSSHBanner}); close(done) }()
		go func() { _, _ = io.Copy(io.Discard, cl) }()
		_ = cl.SetWriteDeadline(time.Now().Add(time.Second))
		_, _ = cl.Write(b)
		cl.Close()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("outlived its deadline")
		}
	})
}

// --- keys ---

func TestKeysMadeOnceAndKept(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	k1, err := loadKeys(dir)
	if err != nil {
		t.Fatal(err)
	}
	k2, err := loadKeys(dir)
	if err != nil || !bytes.Equal(k1.mac, k2.mac) || !bytes.Equal(k1.host.PublicKey().Marshal(), k2.host.PublicKey().Marshal()) {
		t.Fatalf("not kept: %v", err)
	}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if i, _ := e.Info(); i.Mode().Perm() != 0o600 {
			t.Errorf("%s is %v", e.Name(), i.Mode())
		}
	}
	if len(ents) != 2 {
		t.Fatalf("%d files", len(ents))
	}
	if i, _ := os.Stat(dir); i.Mode().Perm() != 0o700 {
		t.Errorf("dir %v", i.Mode())
	}
}

func TestKeysRefuse(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink("/etc/hostname", filepath.Join(dir, "password-hmac.key")); err != nil {
		t.Fatal(err)
	}
	if _, err := loadKeys(dir); err == nil {
		t.Fatal("a symlink was followed")
	}
	dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "password-hmac.key"), []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadKeys(dir); err == nil {
		t.Fatal("a short key was used")
	}
	dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "password-hmac.key"), bytes.Repeat([]byte{1}, 32), 0o644); err != nil { // #nosec G306 -- the refusal under test
		t.Fatal(err)
	}
	if _, err := loadKeys(dir); err == nil {
		t.Fatal("a key others can read was used")
	}
}

func testKey(t *testing.T) ssh.Signer {
	t.Helper()
	k, err := loadKeys(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return k.host
}

// Another host's key gives another HMAC: the values cannot be looked up.
func TestPasswordMACIsKeyed(t *testing.T) {
	a, err1 := loadKeys(t.TempDir())
	b, err2 := loadKeys(t.TempDir())
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	if a.passwordMAC([]byte("x")) == b.passwordMAC([]byte("x")) || a.passwordMAC([]byte("x")) != a.passwordMAC([]byte("x")) {
		t.Fatal("not keyed")
	}
}
