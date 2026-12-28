// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"golang.org/x/crypto/ssh"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// The unit's ExecStop runs after an operator has switched the persona off or
// taken it out of the file; its namespace stayed on the host.
func TestPersonaNet_DownNeedsNoPersonaThatIsOn(t *testing.T) {
	for name, src := range map[string]string{
		"switched off": "personas:\n  - {name: web, kind: web, enabled: false}\n",
		"gone":         "personas: []\n",
		"host_subnet":  "persona_net: {mode: host_subnet, v4: \"10.10.20.200-10.10.20.207\", v6: \"\", parent: enp5s0}\npersonas:\n  - {name: web, kind: web}\n",
	} {
		c, err := parseConfig(strings.NewReader(src))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		down, err := renderDown(c, "web", hostNet{})
		if err != nil || !strings.Contains(text(down), "netns del hp-web") {
			t.Errorf("%s: down = %q, %v", name, text(down), err)
		}
	}
	if _, err := renderDown(Config{PersonaNet: defaultPersonaNet()}, "../x", hostNet{}); err == nil {
		t.Error("a name that is no persona's was taken")
	}
}

// In host_subnet mode down was refused for want of a prefix that only up
// reads. Without root the furthest it comes is the word that it needs root.
func TestPersonaNet_DownInHostSubnetComesToItsSteps(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("as root this would run the steps")
	}
	path := filepath.Join(t.TempDir(), "h.yaml")
	src := "persona_net: {mode: host_subnet, v4: \"10.10.20.200-10.10.20.207\", v6: \"\", parent: enp5s0}\npersonas:\n  - {name: web, kind: web}\n"
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errw bytes.Buffer
	if code := run([]string{"persona-net", "down", "-config", path, "web"}, &out, &errw); code != 1 || !strings.Contains(errw.String(), "need root") {
		t.Errorf("exit %d: %s", code, errw.String())
	}
}

// failingListener fails n times, then is closed.
type failingListener struct{ n int }

func (l *failingListener) Accept() (net.Conn, error) {
	if l.n--; l.n < 0 {
		return nil, net.ErrClosed
	}
	return nil, errors.New("accept4: too many open files")
}
func (*failingListener) Close() error   { return nil }
func (*failingListener) Addr() net.Addr { return &net.TCPAddr{} }

// A stranger who takes the last descriptor made the persona spin.
func TestPersona_AFailedAcceptWaits(t *testing.T) {
	ps := &persona{p: Persona{Name: "web", Kind: kindWeb}}
	start := time.Now()
	ps.accept(gated{Listener: &failingListener{n: 3}, ps: ps}, 80)
	if took := time.Since(start); took < 3*acceptPause {
		t.Errorf("three failed accepts in %v, want at least %v", took, 3*acceptPause)
	}
}

// A second up of a running persona fails at its first step, and the undo then
// took the running persona's namespace away.
func TestUpOrUndo_UndoesOnlyWhatItMade(t *testing.T) {
	yes, no := step{argv: []string{"/bin/true"}}, step{argv: []string{"/bin/false"}}
	for name, tc := range map[string]struct {
		up     []step
		undone bool
	}{
		"the namespace is there already": {[]step{no, yes}, false},
		"a later step fails":             {[]step{yes, no}, true},
	} {
		mark := filepath.Join(t.TempDir(), "undone")
		if err := upOrUndo(tc.up, []step{{argv: []string{"/bin/touch", mark}}}, &bytes.Buffer{}); err == nil {
			t.Errorf("%s: no error", name)
		}
		if _, err := os.Stat(mark); (err == nil) != tc.undone {
			t.Errorf("%s: undone = %v, want %v", name, err == nil, tc.undone)
		}
	}
}

// Only check compared the pool with the host's networks; up, as root, set the
// routes whatever they covered.
func TestPersonaNet_UpRefusesAPoolOverTheHostsNetwork(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("as root this would run the steps")
	}
	path := filepath.Join(t.TempDir(), "h.yaml")
	if err := os.WriteFile(path, []byte("personas:\n  - {name: web, kind: web}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := hostAddrs
	defer func() { hostAddrs = old }()
	for _, tc := range []struct {
		host []netip.Prefix
		err  error
		code int
	}{
		{[]netip.Prefix{netip.MustParsePrefix("10.99.13.9/24")}, nil, 2},
		{nil, errors.New("netlink"), 2},
		{[]netip.Prefix{netip.MustParsePrefix("192.0.2.1/24")}, nil, 1}, // on to "need root"
	} {
		hostAddrs = func() ([]netip.Prefix, error) { return tc.host, tc.err }
		var out, errw bytes.Buffer
		if code := run([]string{"persona-net", "up", "-config", path, "web"}, &out, &errw); code != tc.code {
			t.Errorf("host %v, %v: exit %d, want %d: %s", tc.host, tc.err, code, tc.code, errw.String())
		}
	}
}

// servePersona serves one persona on a loopback port as if it were port.
func servePersona(t *testing.T, name string, port uint16, lim string) (*persona, *lockedBuf, func() net.Conn) {
	t.Helper()
	ps, log := testPersona(t, "limits: {"+lim+"}\n"+threePersonas, name)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go ps.accept(gated{Listener: l, ps: ps}, port)
	return ps, log, func() net.Conn {
		c, err := net.Dial("tcp", l.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		_ = c.SetDeadline(time.Now().Add(20 * time.Second))
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
}

// A visitor who looks and leaves, asking for no login and no page, was a
// count and no address: the journal has each touch.
func TestPersona_EveryTouchSaysWhoItWas(t *testing.T) {
	for _, tc := range []struct {
		name string
		port uint16
	}{{"router", 80}, {"router", 23}, {"bastion", 22}, {"web", 80}} {
		ps, log, dial := servePersona(t, tc.name, tc.port, "")
		c := dial()
		_ = c.Close()
		want := fmt.Sprintf(`"event":"connection","port":%d,"src":"%s"`, tc.port, c.LocalAddr())
		eventually(t, "a line for "+tc.name+" with "+want, func() bool { return strings.Contains(log.String(), want) })
		if ps.m.conns.Value() != 1 {
			t.Errorf("%s: %v connections counted", tc.name, ps.m.conns.Value())
		}
	}
}

// A persona holds so many connections, so many of one address, and closes and
// counts the rest; one that ends gives its place back.
func TestPersona_Limits(t *testing.T) {
	for reason, lim := range map[string]string{
		"max_conns":            "max_conns: 2, max_conns_per_source: 2, read_timeout: 1m",
		"max_conns_per_source": "max_conns: 9, max_conns_per_source: 2, read_timeout: 1m",
	} {
		ps, _, dial := servePersona(t, "web", 80, lim)
		a, b := dial(), dial()
		eventually(t, "two open", func() bool { return ps.m.conns.Value() == 2 })
		ended(t, reason, dial())
		if ps.m.refused[reason].Value() != 1 || ps.m.conns.Value() != 3 {
			t.Errorf("%s: %v refused, %v counted", reason, ps.m.refused[reason].Value(), ps.m.conns.Value())
		}
		_, _ = a.Close(), b.Close()
		eventually(t, "the places given back", func() bool { ps.mu.Lock(); defer ps.mu.Unlock(); return ps.open == 0 && len(ps.bySource) == 0 })
	}
}

// Each port of each kind, and what answers there.
func TestPersona_Ports(t *testing.T) {
	for kind, want := range map[string][]uint16{kindRouter: {80, 23}, kindBastion: {22}, kindWeb: {80}} {
		if got := personaPorts(kind); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", kind, got, want)
		}
	}
	for name, server := range map[string]string{"router": "Server: " + routerServer, "web": "Server: " + webServer} {
		_, _, dial := servePersona(t, name, 80, "")
		c := dial()
		_, _ = io.WriteString(c, get("/"))
		if out, _ := io.ReadAll(c); !strings.Contains(string(out), server+"\r\n") {
			t.Errorf("%s: %q", name, out)
		}
	}
}

func TestPersona_ServeWritesItsCountersAtOnce(t *testing.T) {
	ps, _ := testPersona(t, threePersonas, "web")
	ps.addr = Addrs{} // nothing to listen on: the file alone
	file := filepath.Join(t.TempDir(), "metrics.prom")
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- ps.serve(ctx, file) }()
	eventually(t, "the file", func() bool { _, err := os.Stat(file); return err == nil })
	stop()
	if err := <-done; err != nil {
		t.Error(err)
	}
}

func TestNewPersona_SwitchedOffOrUnknown(t *testing.T) {
	c := mustConfig(t, "persona_state_dir: "+t.TempDir()+"\n"+threePersonas)
	for _, name := range []string{"spare", "nobody"} {
		if _, err := newPersona(c, name, io.Discard); err == nil {
			t.Errorf("%s runs", name)
		}
	}
}

// deadlined remembers the deadlines set on it.
type deadlined struct {
	net.Conn
	mu  sync.Mutex
	set []time.Time
}

func (d *deadlined) SetDeadline(t time.Time) error {
	d.mu.Lock()
	d.set = append(d.set, t)
	d.mu.Unlock()
	return d.Conn.SetDeadline(t)
}

// Nobody holds a persona for longer than read_timeout, or five minutes once
// let in to the shell.
func TestPersona_Deadlines(t *testing.T) {
	at := time.Now()
	for name, serve := range map[string]func(*persona, net.Conn){"web": (*persona).web, "router": (*persona).routerWeb, "bastion": (*persona).bastion, "telnet": (*persona).telnet} {
		kind := name
		if name == "telnet" {
			kind = "router"
		}
		ps, _ := testPersona(t, "limits: {read_timeout: 7s}\n"+threePersonas, kind)
		ps.now = func() time.Time { return at }
		a, b := net.Pipe()
		_ = a.Close()
		d := &deadlined{Conn: b}
		serve(ps, d)
		if len(d.set) != 1 || !d.set[0].Equal(at.Add(7*time.Second)) {
			t.Errorf("%s: deadlines %v, want %v", name, d.set, at.Add(7*time.Second))
		}
	}

	ps, _ := testPersona(t, threePersonas, "bastion")
	ps.now = func() time.Time { return at }
	ps.tries["127.0.0.1"] = bastionTries
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	got := make(chan *deadlined, 1)
	go func() {
		if c, err := l.Accept(); err == nil {
			d := &deadlined{Conn: c}
			got <- d
			ps.bastion(d)
		}
	}()
	c, err := dialSSH(l.Addr().String(), "root", "root")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	d := <-got
	eventually(t, "the session's own deadline", func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		return len(d.set) == 2 && d.set[1].Equal(at.Add(bastionSession))
	})
}

// A visitor who types without end is cut off, and has ten channels at most.
func TestBastion_Bounds(t *testing.T) {
	_, _, addr := bastionRig(t)
	c := rootSession(t, addr)
	defer func() { _ = c.Close() }()
	for i := range maxChannels {
		if _, err := c.NewSession(); err != nil {
			t.Fatalf("channel %d: %v", i+1, err)
		}
	}
	if _, err := c.NewSession(); err == nil {
		t.Errorf("more than %d channels", maxChannels)
	}
	c = rootSession(t, addr)
	defer func() { _ = c.Close() }()
	s, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	in, _ := s.StdinPipe()
	if err := s.Shell(); err != nil {
		t.Fatal(err)
	}
	gone := make(chan struct{})
	go func() { _ = c.Wait(); close(gone) }()
	go func() { _, _ = io.WriteString(in, strings.Repeat("\x01", 4*bastionInput)) }()
	select {
	case <-gone:
	case <-time.After(20 * time.Second):
		t.Error("four times the limit typed and still open")
	}
}

// The third try is the third of one address, and the table of addresses is
// bounded.
func TestBastion_TriesAreCountedByAddress(t *testing.T) {
	ps, _ := testPersona(t, threePersonas, "bastion")
	for i, src := range []string{"192.0.2.1", "192.0.2.2", "192.0.2.1", "192.0.2.2"} {
		if ps.rootTry(src) {
			t.Fatalf("try %d, by %s, let in", i+1, src)
		}
	}
	if !ps.rootTry("192.0.2.1") {
		t.Error("the third try of an address is not let in")
	}
	for i := range maxTrySources + 50 {
		ps.rootTry(fmt.Sprint("x", i))
	}
	if n := len(ps.tries); n > maxTrySources {
		t.Errorf("%d addresses kept", n)
	}
}

// A key and a typed answer are tries too, each with its line.
func TestBastion_OtherMethodsAreRefusedAndSaid(t *testing.T) {
	ps, log, addr := bastionRig(t)
	for method, auth := range map[string]ssh.AuthMethod{
		"publickey": ssh.PublicKeys(testKey(t)),
		"keyboard-interactive": ssh.KeyboardInteractive(func(_, _ string, q []string, _ []bool) ([]string, error) {
			return make([]string, len(q)), nil
		}),
	} {
		c, err := ssh.Dial("tcp", addr, &ssh.ClientConfig{User: "root", Auth: []ssh.AuthMethod{auth}, HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 10 * time.Second})
		if err == nil {
			_ = c.Close()
			t.Errorf("%s: let in", method)
		}
		if ps.m.auth[method].Value() != 1 || !strings.Contains(log.String(), `"event":"login","method":"`+method+`","src":"127.0.0.1:`) {
			t.Errorf("%s: counted %v, log %s", method, ps.m.auth[method].Value(), log.String())
		}
	}
}

func TestWeb_WhatIsCountedAndSaid(t *testing.T) {
	ps, log := testPersona(t, threePersonas, "web")
	const home = "/icons/.%2e/%2e%2e/%2e%2e/%2e%2e/home/deploy/"
	r := webDo(t, ps, get(home+".ssh/config"))
	if status(r) != 200 || ps.m.read["ssh-config"].Value() != 1 {
		t.Errorf("%d, ssh-config read %v", status(r), ps.m.read["ssh-config"].Value())
	}
	r = webDo(t, ps, "POST "+home+".env HTTP/1.1\r\nHost: x\r\n\r\n")
	if status(r) != 405 || strings.Contains(r, canaryPrefix) || ps.m.read["env"].Value() != 0 {
		t.Errorf("POST: %q, env read %v", r, ps.m.read["env"].Value())
	}
	r = webDo(t, ps, "GET "+home+".env HTTP/1.1\r\nX: "+strings.Repeat("a", 5000))
	if status(r) != 400 || strings.Contains(r, canaryPrefix) {
		t.Errorf("a head over read_bytes: %q", r)
	}
	if l := log.String(); strings.Count(l, `"event":"request","src":"`) != 3 || !strings.Contains(l, `"bait":"ssh-config"`) {
		t.Errorf("log: %s", l)
	}
}

// The telnet login keeps 64 octets of a line and reads read_bytes in all.
func TestTelnet_Bounds(t *testing.T) {
	ps, log := testPersona(t, "limits: {read_bytes: 200, log_bytes: 10}\n"+threePersonas, "router")
	c := &memConn{in: strings.NewReader(strings.Repeat("u", 100) + "\n" + strings.Repeat("p", 80) + "\nsecond\nsecond\n" + strings.Repeat("x", 100) + "\nx\n")}
	ps.telnet(c)
	if v := ps.m.auth["telnet"].Value(); v != 2 {
		t.Errorf("%v logins read from 200 octets, want 2", v)
	}
	if l := log.String(); !strings.Contains(l, `"src":"`) || strings.Contains(l, strings.Repeat("u", maxLine+1)) || !strings.Contains(l, `"pw_len":64`) {
		t.Errorf("log: %s", l)
	}
}

func TestRouter_LoginSaysWho(t *testing.T) {
	ps, log := testPersona(t, threePersonas, "router")
	c := &memConn{in: strings.NewReader(post("/login", "username=a&password=b", ""))}
	ps.routerWeb(c)
	if !strings.Contains(log.String(), `"src":"`+c.RemoteAddr().String()+`"`) {
		t.Errorf("log: %s", log.String())
	}
}

// from is a connection from an address.
type from struct {
	net.Conn
	ip   string
	zone string
}

func (f from) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.ParseIP(f.ip), Zone: f.zone, Port: 9}
}

// One address is one source, however the socket writes it.
func TestSource(t *testing.T) {
	for _, tc := range []struct {
		c    net.Conn
		want string
	}{{from{ip: "192.0.2.1"}, "192.0.2.1"}, {from{ip: "::ffff:192.0.2.1"}, "192.0.2.1"}, {from{ip: "fe80::1", zone: "wg0"}, "fe80::1"}} {
		if got := source(tc.c); got.String() != tc.want {
			t.Errorf("%v: %v", tc.c.RemoteAddr(), got)
		}
	}
	mapped, _ := net.Pipe()
	defer mapped.Close()
	if got := source(rawAddr{mapped, "[::ffff:192.0.2.1]:9"}); got.String() != "192.0.2.1" {
		t.Errorf("mapped: %v", got)
	}
}

type rawAddr struct {
	net.Conn
	s string
}

func (r rawAddr) RemoteAddr() net.Addr { return r }
func (r rawAddr) Network() string      { return "tcp" }
func (r rawAddr) String() string       { return r.s }

// A persona's file is read at most so far and so often, and a FIFO in its
// place does not hold the scrape.
func TestRelay_Bounds(t *testing.T) {
	c := mustConfig(t, "persona_state_dir: "+t.TempDir()+"\npersonas:\n  - {name: web, kind: web}\n")
	run := t.TempDir()
	m := newMeter(nil)
	r := m.relayPersonas(c, run)
	if err := os.Mkdir(filepath.Join(run, "web"), 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(run, "web", "metrics.prom")
	page := func() string {
		var b bytes.Buffer
		if err := m.reg.Gather(&b); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	const line = `unheaded_honeypot_connections_total{decoy="web"} `
	write := func(s string) {
		if err := os.WriteFile(file, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(line + "1\n")
	if p := page(); !strings.Contains(p, line+"1\n") {
		t.Fatal(p)
	}
	write(line + "2\n")
	if p := page(); !strings.Contains(p, line+"1\n") {
		t.Errorf("read again within %v:\n%s", relayMaxAge, p)
	}
	r.read["web"] = time.Time{}
	write(strings.Repeat("# HELP x\n", relayMaxBytes/9+1) + line + "3\n")
	if p := page(); strings.Contains(p, line+"3\n") {
		t.Errorf("read past %d bytes", relayMaxBytes)
	}
	r.read["web"] = time.Time{}
	if err := errors.Join(os.Remove(file), syscall.Mkfifo(file, 0o644)); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	before := r.rejected.Value()
	go func() { page(); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("a FIFO holds the scrape")
	}
	if r.rejected.Value() != before+1 {
		t.Error("a file that is none is not counted as rejected")
	}
}
