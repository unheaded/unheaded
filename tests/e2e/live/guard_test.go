//go:build live_e2e

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package live

import (
	"bufio"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The guard keeps this test off a live system on the same host. It judges
// three things: what every program is told (checkProgram, before anything
// starts), which docker commands may run (checkDocker, before each one), and
// what every program really holds open while it runs (checkOpen, all the
// time). The third is there because the first knows only the settings of
// today: a program that grows a new one with a live default dials it, and is
// seen.

// livePorts are the ports of a deployment on this host. None is ever chosen,
// and none may appear in a setting.
var livePorts = []int{5432, 8081, 18000, 18001, 19000, 19020, 20000, 20001, 20002, 20003, 20103, 20110, 20111, 20112}

// liveDirs are a deployment's directories.
var liveDirs = []string{"/etc/unheaded", "/var/lib/unheaded", "/var/log/unheaded", "/run/unheaded"}

// bounds is what one run chose: its ports, its directory, and the files of
// the repository a program may read.
type bounds struct {
	ports []int
	dir   string
	files []string
}

// programSpec is one program as it is started: its whole environment (nothing
// is inherited) and its arguments.
type programSpec struct {
	name string
	args []string
	env  map[string]string
	// must are the settings whose defaults name a live address or a live
	// file: leaving one out is as wrong as setting it to the live value.
	must []string
}

func (p programSpec) environ() []string {
	out := make([]string, 0, len(p.env))
	for k, v := range p.env {
		out = append(out, k+"="+v)
	}
	slices.Sort(out)
	return out
}

var (
	// addressRE finds host:port, [v6]:port and :port anywhere in a value.
	addressRE = regexp.MustCompile(`(\[[0-9A-Fa-f:.%]*\]|[A-Za-z0-9_.-]*):([0-9]{1,5})(?:[^0-9A-Za-z]|$)`)
	pathRE    = regexp.MustCompile(`(?:^|[=,:\s])(/[^,:\s]*)`)
	schemeRE  = regexp.MustCompile(`[a-z][a-z0-9+.-]*://`)
)

// checkProgram refuses a program told of an address or a path that is not
// this run's own.
func checkProgram(p programSpec, b bounds) error {
	var errs []error
	bad := func(where, format string, a ...any) {
		errs = append(errs, fmt.Errorf("%s: %s: %s", p.name, where, fmt.Sprintf(format, a...)))
	}
	for _, k := range p.must {
		flag := strings.HasPrefix(k, "-")
		if flag && !slices.Contains(p.args, k) || !flag && p.env[k] == "" {
			bad(k, "not set, and its default is the live system's")
		}
	}
	port := func(where, v string) {
		n, err := strconv.Atoi(v)
		if err != nil || !slices.Contains(b.ports, n) || slices.Contains(livePorts, n) {
			bad(where, "port %q was not chosen by this run", v)
		}
	}
	value := func(where, v string) {
		// Twice over a space, so that two addresses side by side both match.
		for _, m := range addressRE.FindAllStringSubmatch(strings.NewReplacer(",", " , ", ";", " ; ").Replace(v), -1) {
			if m[1] != "" && m[1] != "127.0.0.1" {
				bad(where, "host %q is not 127.0.0.1", m[1])
			}
			port(where, m[2])
		}
		if a, err := netip.ParseAddr(strings.Trim(v, "[]")); err == nil && a.String() != "127.0.0.1" {
			bad(where, "address %s is not 127.0.0.1", a)
		}
		for _, m := range pathRE.FindAllStringSubmatch(schemeRE.ReplaceAllString(v, ""), -1) {
			if err := b.checkPath(m[1]); err != nil {
				bad(where, "%v", err)
			}
		}
	}
	for k, v := range p.env {
		switch {
		case k == "PATH": // names no address; the programs start nothing
		case k == "PORT" || strings.HasSuffix(k, "_PORT"):
			port(k, v)
		case strings.HasSuffix(k, "_HOST"):
			if v != "127.0.0.1" {
				bad(k, "host %q is not 127.0.0.1", v)
			}
		default:
			value(k, v)
		}
	}
	for i, a := range p.args {
		if i > 0 && strings.HasSuffix(p.args[i-1], "-port") {
			port(p.args[i-1], a)
			continue
		}
		value("argument "+strconv.Itoa(i+1), a)
	}
	return errors.Join(errs...)
}

// checkPath takes a path inside the run's directory or one of its files.
func (b bounds) checkPath(p string) error {
	clean := filepath.Clean(p)
	if slices.Contains(b.files, clean) || clean == b.dir || strings.HasPrefix(clean, b.dir+"/") {
		return nil
	}
	return fmt.Errorf("path %s is outside this run's directory", clean)
}

// containerPrefix begins the name of every container of this test.
const containerPrefix = "live-e2e-"

// checkDocker takes only the commands this test needs, each of them naming
// the container of this run and no other.
func checkDocker(args []string, container string, b bounds) error {
	if len(args) == 0 || !strings.HasPrefix(container, containerPrefix) {
		return fmt.Errorf("docker %v for container %q: refused", args, container)
	}
	for _, a := range args {
		if strings.Contains(a, "unheaded-") {
			return fmt.Errorf("docker %s: names %q", args[0], a)
		}
	}
	switch args[0] {
	case "start", "stop", "rm", "logs":
		// The container is the last word, and every word before it a flag or
		// a flag's number.
		for _, a := range args[1 : len(args)-1] {
			if _, err := strconv.Atoi(a); err != nil && !strings.HasPrefix(a, "-") {
				return fmt.Errorf("docker %s: names %q", args[0], a)
			}
		}
		if args[len(args)-1] != container {
			return fmt.Errorf("docker %s %q: not this run's container", args[0], args[len(args)-1])
		}
		return nil
	case "run":
		named, published := false, 0
		for i, a := range args[:len(args)-1] {
			switch a {
			case "--name":
				named = args[i+1] == container
			case "-p":
				host, rest, _ := strings.Cut(args[i+1], ":")
				p, inner, _ := strings.Cut(rest, ":")
				n, err := strconv.Atoi(p)
				if err != nil || host != "127.0.0.1" || inner != "5432" || !slices.Contains(b.ports, n) || slices.Contains(livePorts, n) {
					return fmt.Errorf("docker run -p %s: not a port of this run", args[i+1])
				}
				published++
			case "-v":
				src, _, _ := strings.Cut(args[i+1], ":")
				if err := b.checkPath(src); err != nil {
					return fmt.Errorf("docker run -v: %w", err)
				}
			}
		}
		if !named || published != 1 {
			return errors.New("docker run: want this run's container name and exactly one published port")
		}
		return nil
	}
	return fmt.Errorf("docker %s: not a command of this test", args[0])
}

// checkOpen looks at what process pid holds open now: every TCP connection
// must have one of this run's ports on one end and loopback on the other, every
// listener one of its ports on loopback, no UDP socket may have a peer, and no file may lie in a live directory. A
// process that is gone holds nothing.
func checkOpen(pid int, b bounds) error {
	proc := "/proc/" + strconv.Itoa(pid)
	fds, err := os.ReadDir(proc + "/fd")
	if err != nil {
		return nil // ended, or ending
	}
	mine := map[string]bool{}
	for _, fd := range fds {
		to, err := os.Readlink(proc + "/fd/" + fd.Name())
		if err != nil {
			continue
		}
		if inode, ok := strings.CutPrefix(to, "socket:["); ok {
			mine[strings.TrimSuffix(inode, "]")] = true
		}
		for _, d := range liveDirs {
			if to == d || strings.HasPrefix(to, d+"/") {
				return fmt.Errorf("holds %s open", to)
			}
		}
	}
	for _, table := range []string{"tcp", "tcp6", "udp", "udp6"} {
		f, err := os.Open(proc + "/net/" + table)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			w := strings.Fields(sc.Text())
			if len(w) < 10 || !mine[w[9]] {
				continue
			}
			if err := b.checkSocket(table, w[1], w[2]); err != nil {
				_ = f.Close()
				return err
			}
		}
		_ = f.Close()
	}
	return nil
}

func (b bounds) checkSocket(table, local, remote string) error {
	l, lerr := procAddr(local)
	r, rerr := procAddr(remote)
	if lerr != nil || rerr != nil {
		return fmt.Errorf("%s socket %s %s: cannot be read", table, local, remote)
	}
	what := fmt.Errorf("%s socket %s to %s is not of this run", table, l, r)
	if strings.HasPrefix(table, "udp") {
		if r.Port() != 0 {
			return what
		}
		return nil
	}
	if r.Port() == 0 { // listening (or not connected yet)
		if l.Port() != 0 && !slices.Contains(b.ports, int(l.Port())) {
			return what
		}
		if l.Port() != 0 && !l.Addr().Unmap().IsLoopback() {
			return fmt.Errorf("%s socket %s listens beyond loopback", table, l)
		}
		return nil
	}
	if !r.Addr().Unmap().IsLoopback() ||
		!slices.Contains(b.ports, int(l.Port())) && !slices.Contains(b.ports, int(r.Port())) {
		return what
	}
	return nil
}

// procAddr reads an address of /proc/net/tcp: hexadecimal 32-bit words in the
// host's byte order (little-endian on every host this runs on), then the port.
func procAddr(s string) (netip.AddrPort, error) {
	a, p, _ := strings.Cut(s, ":")
	raw, err := hex.DecodeString(a)
	if err != nil {
		return netip.AddrPort{}, err
	}
	for i := 0; i+3 < len(raw); i += 4 {
		slices.Reverse(raw[i : i+4])
	}
	ip, ok := netip.AddrFromSlice(raw)
	port, err := strconv.ParseUint(p, 16, 16)
	if !ok || err != nil {
		return netip.AddrPort{}, fmt.Errorf("address %q", s)
	}
	return netip.AddrPortFrom(ip, uint16(port)), nil
}

// The guard itself, on settings it must refuse. It starts nothing.
func TestGuard(t *testing.T) {
	b := bounds{ports: []int{27001, 27002, 5432}, dir: "/tmp/run", files: []string{"/repo/configs/wotan.yaml"}}
	good := func() programSpec {
		return programSpec{name: "p", args: []string{"-listen", "127.0.0.1:27001", "--http-port", "27002", "--topic-config", "/repo/configs/wotan.yaml"},
			env: map[string]string{"PORT": "27001", "WELL_HOST": "127.0.0.1", "WELL_PORT": "27002", "WOTAN_ADDR": "127.0.0.1:27002",
				"AUTH_ISSUER_URL": "https://127.0.0.1:27001", "AUTH_KEY_FILE": "/tmp/run/keys/p.key", "AUTH_ANONYMOUS_FROM": "192.0.2.0/24",
				"KANBAN_WELL_POLL_INTERVAL": "500ms", "PATH": "/usr/bin:/bin"},
			must: []string{"WOTAN_ADDR", "-listen"}}
	}
	if err := checkProgram(good(), b); err != nil {
		t.Fatalf("a run's own settings are refused: %v", err)
	}
	for name, spoil := range map[string]func(*programSpec){
		"a live port":                    func(p *programSpec) { p.env["WOTAN_ADDR"] = "127.0.0.1:18000" },
		"a live port, though chosen":     func(p *programSpec) { p.env["WELL_PORT"] = "5432" },
		"a port nobody chose":            func(p *programSpec) { p.env["PORT"] = "27003" },
		"a port nobody chose, in a URL":  func(p *programSpec) { p.env["AUTH_ISSUER_URL"] = "https://127.0.0.1:19020/x" },
		"another host":                   func(p *programSpec) { p.env["WOTAN_ADDR"] = "wotan:27002" },
		"localhost":                      func(p *programSpec) { p.env["WELL_HOST"] = "localhost" },
		"an address with no port":        func(p *programSpec) { p.env["DISCOVERY_ADDR"] = "192.168.13.2" },
		"an IPv6 address":                func(p *programSpec) { p.env["WOTAN_ADDR"] = "[fd00::1]:27002" },
		"the second of two":              func(p *programSpec) { p.env["X"] = "127.0.0.1:27001,127.0.0.1:20001" },
		"a live file":                    func(p *programSpec) { p.env["AUTH_KEY_FILE"] = "/etc/unheaded/keys/p.key" },
		"a path that climbs out":         func(p *programSpec) { p.env["AUTH_KEY_FILE"] = "/tmp/run/../../etc/passwd" },
		"a directory with our beginning": func(p *programSpec) { p.env["AUTH_KEY_FILE"] = "/tmp/run2/key" },
		"a setting left to its default":  func(p *programSpec) { delete(p.env, "WOTAN_ADDR") },
		"a flag left to its default":     func(p *programSpec) { p.args = p.args[2:] },
		"a live port as an argument":     func(p *programSpec) { p.args[3] = "18000" },
		"a listener on a live port":      func(p *programSpec) { p.args[1] = ":20001" },
		"a live file as an argument":     func(p *programSpec) { p.args[5] = "/etc/unheaded/wotan.yaml" },
		"a flag and its value in one":    func(p *programSpec) { p.args = append(p.args, "--x=/etc/unheaded/x") },
	} {
		p := good()
		spoil(&p)
		if err := checkProgram(p, b); err == nil {
			t.Errorf("%s: not refused", name)
		}
	}

	const c = containerPrefix + "1"
	run := []string{"run", "-d", "--name", c, "-p", "127.0.0.1:27001:5432", "-v", "/tmp/run/db:/db:ro", "postgres:16"}
	for _, args := range [][]string{run, {"stop", "-t", "20", c}, {"start", c}, {"rm", "-f", "-v", c}, {"logs", "--tail", "40", c}} {
		if err := checkDocker(args, c, b); err != nil {
			t.Errorf("docker %v: %v", args, err)
		}
	}
	with := func(i int, v string) []string { a := slices.Clone(run); a[i] = v; return a }
	for _, args := range [][]string{
		{"stop", "unheaded-postgres"}, {"stop", "unheaded-postgres", c}, {"stop", "somebody", c}, {"stop", containerPrefix + "2"},
		{"exec", c, "true"}, {"kill", c}, {"system", "prune", "-f"}, {},
		with(3, "unheaded-postgres"), with(3, "other"), with(5, "127.0.0.1:5432:5432"), with(5, "0.0.0.0:27001:5432"),
		with(5, "27001:5432"), with(5, "127.0.0.1:27009:5432"), with(7, "/etc/unheaded:/x"), with(7, "volume:/x"),
	} {
		if err := checkDocker(args, c, b); err == nil {
			t.Errorf("docker %v: not refused", args)
		}
	}

	for _, s := range []struct {
		table, local, remote string
		ok                   bool
	}{
		{"tcp", "0100007F:6979", "00000000:0000", true},                                                   // listens on 27001
		{"tcp", "0100007F:C000", "0100007F:697A", true},                                                   // dials 27002
		{"tcp6", "0000000000000000FFFF00000100007F:6979", "0000000000000000FFFF00000100007F:C000", true},  // accepted on 27001
		{"tcp", "0100007F:C000", "0100007F:4650", false},                                                  // dials 18000
		{"tcp", "00000000:4650", "00000000:0000", false},                                                  // listens on 18000
		{"tcp", "00000000:6979", "00000000:0000", false},                                                  // 27001 on every interface
		{"tcp6", "00000000000000000000000000000000:6979", "00000000000000000000000000000000:0000", false}, // the same over IPv6
		{"tcp", "0100007F:C000", "0200A8C0:697A", false},                                                  // 27002 of another host
		{"udp", "0100007F:C000", "3500007F:0035", false},                                                  // asks a name server
		{"udp", "00000000:C000", "00000000:0000", true},                                                   // no peer
	} {
		if err := b.checkSocket(s.table, s.local, s.remote); (err == nil) != s.ok {
			t.Errorf("socket %s %s %s: %v", s.table, s.local, s.remote, err)
		}
	}

	// The same on a real process: this one, listening and connected.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	c1, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c1.Close() }()
	if err := checkOpen(os.Getpid(), b); err == nil {
		t.Error("a listener and a connection on a port nobody chose are not seen")
	}
	b.ports = append(b.ports, l.Addr().(*net.TCPAddr).Port)
	if err := checkOpen(os.Getpid(), b); err != nil {
		t.Errorf("on a chosen port: %v", err)
	}
}
