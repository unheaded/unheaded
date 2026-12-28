// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/rs/zerolog"

	"unheaded/pkg/httputil"
)

// server is the running honeypot.
type server struct {
	c         Config
	k         keys
	m         *meter
	log       zerolog.Logger
	listeners []listener
	up        []Decoy
	// personaDir is where each persona writes its counters (personaRunDir).
	personaDir string

	mu       sync.Mutex
	open     int
	bySource map[netip.Addr]int
	conns    map[net.Conn]struct{}
	wg       sync.WaitGroup
}

type listener struct {
	net.Listener
	d Decoy
}

func newServer(c Config, log io.Writer) (*server, error) {
	k, err := loadKeys(c.StateDir)
	if err != nil {
		return nil, fmt.Errorf("state_dir: %w", err)
	}
	m := newMeter(c.active())
	m.relayPersonas(c, personaRunDir)
	return &server{c: c, k: k, m: m, personaDir: personaRunDir, bySource: map[netip.Addr]int{}, conns: map[net.Conn]struct{}{},
		log: zerolog.New(log).With().Timestamp().Str("service", "honeypot").Logger()}, nil
}

// freebind lets a listener take an address the host does not have yet: wg0
// comes up after the honeypot at boot. It needs no capability.
func freebind(network, _ string, rc syscall.RawConn) error {
	var err error
	if cerr := rc.Control(func(fd uintptr) {
		if network == "tcp6" {
			err = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IPV6, 78 /* IPV6_FREEBIND */, 1)
			return
		}
		err = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_FREEBIND, 1)
	}); cerr != nil {
		return cerr
	}
	return err
}

// listen opens every decoy it can. One whose port is held is named in the
// log and left out; none at all is an error.
func (s *server) listen(ctx context.Context) error {
	lc := net.ListenConfig{Control: freebind, KeepAlive: -1}
	type at struct{ network, host string }
	var ats []at
	if len(s.c.Listen) == 0 {
		ats = []at{{"tcp4", ""}, {"tcp6", ""}}
	}
	for _, a := range s.c.Listen {
		n := "tcp6"
		if netip.MustParseAddr(a).Unmap().Is4() {
			n = "tcp4"
		}
		ats = append(ats, at{n, a})
	}
	for _, d := range s.c.active() {
		ok := false
		for _, a := range ats {
			l, err := lc.Listen(ctx, a.network, net.JoinHostPort(a.host, strconv.Itoa(s.c.bindPort(d.Port))))
			if err != nil {
				s.log.Error().Str("event", "decoy_not_listening").Str("decoy", d.Name).Int("port", d.Port).Str("address", a.host).Err(err).Send()
				continue
			}
			s.listeners = append(s.listeners, listener{l, d})
			ok = true
		}
		if ok {
			s.up = append(s.up, d)
			s.m.decoyUp(d)
		}
	}
	if len(s.up) == 0 && len(s.c.active()) == 0 {
		// Every decoy on this host's own address is off (ADR-154 D3): /metrics
		// still carries the personas' counters.
		s.log.Info().Str("event", "no_decoys").Msg("no decoy is switched on; serving /metrics only")
		return nil
	}
	if len(s.up) == 0 {
		return errors.New("no decoy could listen")
	}
	return nil
}

// personaStale is how old a persona's metrics file may be before the persona
// counts as not writing: four of its periods.
const personaStale = 4 * personaMetricsEvery

// ready reports whether the honeypot does what its configuration says: every
// decoy that is switched on listens, and every persona that is on has written
// its counters lately. A decoy whose port was held at start is left out with
// a log line; a persona that is gone is re-exported as zeros. Both look like
// a quiet day, and this is what says they are not. Called after listen.
func (s *server) ready(now time.Time) bool {
	if len(s.up) != len(s.c.active()) {
		return false
	}
	var dir *os.Root // opened for the first persona that is on; nothing below can leave it
	for _, p := range s.c.Personas {
		if !p.on() {
			continue
		}
		if dir == nil {
			var err error
			if dir, err = os.OpenRoot(s.personaDir); err != nil {
				return false
			}
			defer func() { _ = dir.Close() }()
		}
		// Lstat: the file is a persona's word, and a link is not followed.
		st, err := dir.Lstat(filepath.Join(p.Name, "metrics.prom"))
		if err != nil || !st.Mode().IsRegular() || now.Sub(st.ModTime()) > personaStale {
			return false
		}
	}
	return true
}

// watchReady starts the honeypot's readiness gauge on its own registry
// (ADR-116): the honeypot serves no /ready and is outside the shared
// middleware, so it gives the check its own answer.
func (s *server) watchReady(ctx context.Context) error {
	return httputil.WatchReady(ctx, "honeypot", s.m.reg, func(context.Context) (bool, bool) {
		return s.ready(time.Now()), true
	})
}

func (s *server) close() {
	for _, l := range s.listeners {
		_ = l.Close()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.conns {
		_ = c.Close()
	}
}

// serve accepts until ctx ends, then closes everything and waits.
func (s *server) serve(ctx context.Context) error {
	stop := context.AfterFunc(ctx, s.close)
	defer stop()
	var lw sync.WaitGroup
	for _, l := range s.listeners {
		lw.Add(1)
		go func() {
			defer lw.Done()
			s.accept(ctx, l)
		}()
	}
	lw.Wait()
	if len(s.listeners) == 0 { // no decoy on (ADR-154 D3): /metrics alone, until stopped
		<-ctx.Done()
	}
	s.close()
	s.wg.Wait()
	return ctx.Err()
}

func (s *server) accept(ctx context.Context, l listener) {
	for {
		c, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			// Out of descriptors, or a connection gone before it was taken.
			select {
			case <-ctx.Done():
				return
			case <-time.After(50 * time.Millisecond):
			}
			continue
		}
		// The touch counts before anything else can go wrong.
		s.m.conns[l.d.Name].Inc()
		src := source(c)
		if why := s.admit(c, src); why != "" {
			s.m.refused[why].Inc()
			_ = c.Close()
			continue
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer s.release(c, src)
			s.serveConn(c, l.d)
		}()
	}
}

func source(c net.Conn) netip.Addr {
	if ap, err := netip.ParseAddrPort(c.RemoteAddr().String()); err == nil {
		return ap.Addr().Unmap().WithZone("")
	}
	return netip.Addr{}
}

// admit takes a slot, or says which limit is reached.
func (s *server) admit(c net.Conn, src netip.Addr) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.open >= s.c.Limits.MaxConns:
		return "max_conns"
	case s.bySource[src] >= s.c.Limits.MaxConnsPerSource:
		return "max_conns_per_source"
	}
	s.open++
	s.bySource[src]++
	s.conns[c] = struct{}{}
	return ""
}

func (s *server) release(c net.Conn, src netip.Addr) {
	_ = c.Close()
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.conns, c)
	s.open--
	if s.bySource[src]--; s.bySource[src] <= 0 {
		delete(s.bySource, src)
	}
}

// capture reads through a connection, counting every byte and keeping the
// first few for the log. It ends at the read limit. n is read while an ssh
// connection's own reader may still be in Read.
type capture struct {
	net.Conn
	left int
	keep int
	n    atomic.Int64
	head []byte
}

func (c *capture) Read(p []byte) (int, error) {
	if c.left <= 0 {
		return 0, io.EOF
	}
	n, err := c.Conn.Read(p[:min(len(p), c.left)])
	c.left -= n
	c.n.Add(int64(n))
	if room := c.keep - len(c.head); room > 0 {
		c.head = append(c.head, p[:min(n, room)]...)
	}
	return n, err
}

const httpReply = "HTTP/1.1 401 Unauthorized\r\nServer: nginx\r\nWWW-Authenticate: Basic realm=\"Restricted\"\r\nContent-Type: text/plain\r\nContent-Length: 13\r\nConnection: close\r\n\r\nUnauthorized\n"

// serveConn plays one decoy to one connection, for read_timeout at most,
// and logs one line.
func (s *server) serveConn(nc net.Conn, d Decoy) {
	t0 := time.Now()
	defer func() { _ = nc.Close() }()
	if err := nc.SetDeadline(t0.Add(s.c.Limits.ReadTimeout)); err != nil {
		return
	}
	c := &capture{Conn: nc, left: s.c.Limits.ReadBytes, keep: s.c.Limits.LogBytes}
	ev := s.log.Warn().Str("event", "connection").Str("decoy", d.Name).Int("port", d.Port).Str("src", nc.RemoteAddr().String())
	switch d.Kind {
	case kindSSH:
		// A handshake is longer than read_bytes and is not worth keeping:
		// what it says is logged by name.
		c.left, c.keep = max(c.left, 64<<10), 0
		s.ssh(c, d, ev)
	case kindHTTP:
		s.http(c)
	default:
		if d.Banner != "" {
			_, _ = io.WriteString(c, d.Banner)
		}
		_, _ = io.Copy(io.Discard, c)
	}
	read := c.n.Load()
	s.m.bytes[d.Name].Add(float64(read))
	ev.Int64("bytes", read).Dur("duration_ms", time.Since(t0))
	if len(c.head) > 0 {
		ev.Str("data", escape(c.head, s.c.Limits.LogBytes))
	}
	ev.Send()
}

// http reads up to the end of a request head and answers it once.
func (s *server) http(c *capture) {
	buf := make([]byte, 1024)
	var tail []byte
	for {
		n, err := c.Read(buf)
		tail = append(tail, buf[:n]...)
		if i := len(tail) - n - 3; i > 0 {
			tail = tail[i:]
		}
		if containsHeadEnd(tail) {
			break
		}
		if err != nil {
			return
		}
	}
	_, _ = io.WriteString(c, httpReply)
	// Let the reply out before a close with unread input resets it.
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
	_, _ = io.Copy(io.Discard, c)
}

func containsHeadEnd(b []byte) bool {
	for i := 0; i+3 < len(b); i++ {
		if b[i] == '\r' && b[i+1] == '\n' && b[i+2] == '\r' && b[i+3] == '\n' {
			return true
		}
	}
	return false
}
