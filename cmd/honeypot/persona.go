// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/netip"
	"path/filepath"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"unheaded/pkg/metrics"
)

// persona is one decoy machine (ADR-154), run by `honeypot persona serve
// NAME` as its own account in its own network namespace. Nothing it does
// reads or writes a file outside its state directory, and nothing a
// stranger sends reaches a log but through escape.
type persona struct {
	p      Persona
	state  string // persona_state_dir/<name>
	canary string // web only: the planted uhk_ key
	addr   Addrs
	peers  []peerInfo
	lim    Limits
	k      keys
	m      *pmeter
	log    zerolog.Logger
	start  time.Time
	now    func() time.Time

	mu       sync.Mutex
	sessions map[string]time.Time // router: logged-in cookies and when they end
	tries    map[string]int       // bastion: root/root tries per source address
	open     int
	bySource map[netip.Addr]int
}

// peerInfo is another persona, as the router's DHCP table and the bastion's
// files name it.
type peerInfo struct {
	Name, Kind string
	V4         netip.Addr
}

const (
	maxSessions = 64
	sessionLife = 15 * time.Minute
)

func newPersona(c Config, name string, log io.Writer) (*persona, error) {
	addrs, err := c.PersonaNet.Assign(c.Personas)
	if err != nil {
		return nil, err
	}
	var me *Persona
	var peers []peerInfo
	for i := range c.Personas {
		p := c.Personas[i]
		if p.Name == name {
			me = &c.Personas[i]
			continue
		}
		if p.on() {
			peers = append(peers, peerInfo{p.Name, p.Kind, addrs[p.Name].V4})
		}
	}
	if me == nil {
		return nil, fmt.Errorf("no persona named %q", name)
	}
	if !me.on() {
		return nil, fmt.Errorf("persona %s is switched off", name)
	}
	state := filepath.Join(c.PersonaStateDir, name)
	k, err := loadKeys(state)
	if err != nil {
		return nil, fmt.Errorf("persona_state_dir: %w", err)
	}
	canary := ""
	if me.Kind == kindWeb {
		if canary, err = loadCanary(state); err != nil {
			return nil, fmt.Errorf("canary: %w", err)
		}
	}
	return &persona{p: *me, state: state, canary: canary, addr: addrs[name], peers: peers, lim: c.Limits, k: k, m: newPMeter(*me),
		log:   zerolog.New(log).With().Timestamp().Str("service", "honeypot").Str("persona", name).Logger(),
		start: time.Now(), now: time.Now, sessions: map[string]time.Time{}, tries: map[string]int{}, bySource: map[netip.Addr]int{}}, nil
}

// admit takes a connection slot, or says which limit is reached.
func (ps *persona) admit(src netip.Addr) string {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	switch {
	case ps.open >= ps.lim.MaxConns:
		return "max_conns"
	case ps.bySource[src] >= ps.lim.MaxConnsPerSource:
		return "max_conns_per_source"
	}
	ps.open++
	ps.bySource[src]++
	return ""
}

func (ps *persona) release(src netip.Addr) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	ps.open--
	if ps.bySource[src]--; ps.bySource[src] <= 0 {
		delete(ps.bySource, src)
	}
}

// gated is a listener that counts every connection and closes at once the
// ones over a limit.
type gated struct {
	net.Listener
	ps *persona
}

func (g gated) Accept() (net.Conn, error) {
	for {
		c, err := g.Listener.Accept()
		if err != nil {
			return nil, err
		}
		g.ps.m.conns.Inc()
		src := source(c)
		if why := g.ps.admit(src); why != "" {
			g.ps.m.refused[why].Inc()
			_ = c.Close()
			continue
		}
		return &gatedConn{Conn: c, release: sync.OnceFunc(func() { g.ps.release(src) })}, nil
	}
}

type gatedConn struct {
	net.Conn
	release func()
}

func (c *gatedConn) Close() error {
	c.release()
	return c.Conn.Close()
}

// newSession makes a login cookie value; the oldest goes when there are too
// many.
func (ps *persona) newSession() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	id := hex.EncodeToString(b)
	ps.mu.Lock()
	defer ps.mu.Unlock()
	now := ps.now()
	for k, end := range ps.sessions {
		if !now.Before(end) {
			delete(ps.sessions, k)
		}
	}
	for len(ps.sessions) >= maxSessions {
		oldest, at := "", time.Time{}
		for k, end := range ps.sessions {
			if oldest == "" || end.Before(at) {
				oldest, at = k, end
			}
		}
		delete(ps.sessions, oldest)
	}
	ps.sessions[id] = now.Add(sessionLife)
	return id, nil
}

func (ps *persona) session(id string) bool {
	if len(id) != 32 {
		return false
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()
	end, ok := ps.sessions[id]
	return ok && ps.now().Before(end)
}

// pmeter is one persona's metrics. Labels are the persona's name and fixed
// words; every series exists at 0 from the start.
type pmeter struct {
	reg     *metrics.Registry
	conns   *metrics.Counter
	refused map[string]*metrics.Counter
	auth    map[string]*metrics.Counter // by method
	taken   map[string]*metrics.Counter // by bait: a default login let in
	read    map[string]*metrics.Counter // by bait: a planted file read
}

var personaMethods = map[string][]string{
	kindRouter:  {"http-form", "telnet"},
	kindBastion: {"password", "publickey", "keyboard-interactive"},
	kindWeb:     {},
}

var personaBaitsTaken = map[string][]string{
	kindRouter:  {"default-login"},
	kindBastion: {"root-login"},
	kindWeb:     {},
}

var personaBaitsRead = map[string][]string{
	kindRouter:  {},
	kindBastion: {"history", "ssh-config"},
	kindWeb:     {"env", "history", "ssh-config", "passwd"},
}

// seriesSpec is one counter a persona keeps.
type seriesSpec struct {
	name, help, role, key string // role: conns, refused, auth, taken, read; key: its label value
	labels                metrics.Labels
}

// personaSeries lists every counter a persona of this kind keeps: the
// persona's own meter and the honeypot's relay are built from it.
func personaSeries(p Persona) []seriesSpec {
	out := []seriesSpec{{"unheaded_honeypot_connections_total", helpConns, "conns", "", metrics.Labels{"decoy": p.Name}}}
	for _, r := range refusals {
		out = append(out, seriesSpec{"unheaded_honeypot_persona_refused_total", helpPersonaRefused, "refused", r, metrics.Labels{"decoy": p.Name, "reason": r}})
	}
	for _, a := range personaMethods[p.Kind] {
		out = append(out, seriesSpec{"unheaded_honeypot_auth_attempts_total", helpAuth, "auth", a, metrics.Labels{"decoy": p.Name, "method": a}})
	}
	for _, b := range personaBaitsTaken[p.Kind] {
		out = append(out, seriesSpec{"unheaded_honeypot_bait_taken_total", helpTaken, "taken", b, metrics.Labels{"decoy": p.Name, "bait": b}})
	}
	for _, b := range personaBaitsRead[p.Kind] {
		out = append(out, seriesSpec{"unheaded_honeypot_bait_read_total", helpRead, "read", b, metrics.Labels{"decoy": p.Name, "bait": b}})
	}
	return out
}

func newPMeter(p Persona) *pmeter {
	m := &pmeter{reg: metrics.NewRegistry(), refused: map[string]*metrics.Counter{}, auth: map[string]*metrics.Counter{},
		taken: map[string]*metrics.Counter{}, read: map[string]*metrics.Counter{}}
	m.reg.MustRegister(metrics.NewFuncGauge(sinceName, helpSince, metrics.Labels{"decoy": p.Name}, func() float64 { return processStart }))
	for _, sp := range personaSeries(p) {
		c := metrics.NewCounter(sp.name, sp.help, sp.labels)
		m.reg.MustRegister(c)
		switch sp.role {
		case "conns":
			m.conns = c
		case "refused":
			m.refused[sp.key] = c
		case "auth":
			m.auth[sp.key] = c
		case "taken":
			m.taken[sp.key] = c
		case "read":
			m.read[sp.key] = c
		}
	}
	return m
}
