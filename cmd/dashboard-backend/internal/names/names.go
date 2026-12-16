// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package names says what an address is called, from what the dashboard may
// already read (ADR-161): the hosts it is told of, the reverse answers of
// Docker's own resolver, and the services that announce themselves on
// system.discovery. An address none of them names is unknown; a name is never
// derived from a range, a port or the address itself.
//
// Docker passes a reverse question it cannot answer (no container has the
// address) on to the host's DNS servers. So an answer counts only under the
// name of the Docker network the address is on, and a network's first
// address, which is its gateway and no container, is not asked for.
package names

import (
	"container/list"
	"context"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"unheaded/pkg/discovery"
)

// The kinds of endpoint.
const (
	KindHost      = "host"
	KindContainer = "container"
	KindService   = "service"
	KindUnknown   = "unknown"
)

// Name is what one address is called, and which source said so.
type Name struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Source string `json:"source"`
}

// Unknown is the name of an address no source names.
var Unknown = Name{Name: KindUnknown, Kind: KindUnknown}

// Config is the resolver's settings, each an environment key (FromEnv).
type Config struct {
	Max              int            // DASHBOARD_NAMES_MAX: answers kept
	TTL              time.Duration  // DASHBOARD_NAMES_TTL: how long a name is kept
	NegativeTTL      time.Duration  // DASHBOARD_NAMES_NEGATIVE_TTL: how long "no name" is kept
	LookupsPerSecond int            // DASHBOARD_NAMES_LOOKUPS_PER_SEC
	Networks         []netip.Prefix // DASHBOARD_NAMES_NETWORKS: nothing outside them is looked up, or taken from an announcement
	Own              []netip.Prefix // this process's own addresses, each with its network
}

// lookupTimeout ends one reverse lookup. With LookupsPerSecond it bounds how
// many are under way.
const lookupTimeout = 2 * time.Second

// FromEnv reads the settings; a value that is not usable is an error, not a
// default.
func FromEnv() (Config, error) {
	c := Config{Max: 4096, TTL: 10 * time.Minute, NegativeTTL: time.Minute, LookupsPerSecond: 20}
	for _, k := range []struct {
		key      string
		v        *int
		min, max int
	}{
		{"DASHBOARD_NAMES_MAX", &c.Max, 1, 1 << 20},
		{"DASHBOARD_NAMES_LOOKUPS_PER_SEC", &c.LookupsPerSecond, 1, 1000},
	} {
		raw := os.Getenv(k.key)
		if raw == "" {
			continue
		}
		n, err := strconv.Atoi(raw)
		if err != nil || n < k.min || n > k.max {
			return Config{}, fmt.Errorf("%s=%q: want a number from %d to %d", k.key, raw, k.min, k.max)
		}
		*k.v = n
	}
	for _, k := range []struct {
		key string
		v   *time.Duration
	}{{"DASHBOARD_NAMES_TTL", &c.TTL}, {"DASHBOARD_NAMES_NEGATIVE_TTL", &c.NegativeTTL}} {
		raw := os.Getenv(k.key)
		if raw == "" {
			continue
		}
		d, err := time.ParseDuration(raw)
		if err != nil || d < time.Second || d > 24*time.Hour {
			return Config{}, fmt.Errorf("%s=%q: want a duration from 1s to 24h", k.key, raw)
		}
		*k.v = d
	}
	own, err := ownAddresses()
	if err != nil {
		return Config{}, err
	}
	c.Own = own
	if raw := os.Getenv("DASHBOARD_NAMES_NETWORKS"); raw != "" {
		for s := range strings.SplitSeq(raw, ",") {
			p, err := netip.ParsePrefix(strings.TrimSpace(s))
			if err != nil {
				return Config{}, fmt.Errorf("DASHBOARD_NAMES_NETWORKS: %q is not a network", s)
			}
			c.Networks = append(c.Networks, p.Masked())
		}
		return c, nil
	}
	for _, p := range own {
		c.Networks = append(c.Networks, p.Masked())
	}
	return c, nil
}

// ownAddresses are this process's private addresses, each with its network:
// the networks whose containers Docker's resolver can name.
func ownAddresses() ([]netip.Prefix, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, fmt.Errorf("this process's networks: %w", err)
	}
	var out []netip.Prefix
	for _, a := range addrs {
		p, err := netip.ParsePrefix(a.String())
		if err != nil || p.Addr().IsLoopback() || p.Addr().IsLinkLocalUnicast() || !p.Addr().IsPrivate() {
			continue
		}
		out = append(out, p)
	}
	return out, nil
}

// Lookup asks a resolver for an address's names (DockerLookup).
type Lookup func(ctx context.Context, addr netip.Addr) ([]string, error)

// Resolver names addresses.
type Resolver struct {
	cfg      Config
	hosts    map[netip.Addr]string
	hostName map[string]bool // in lower case
	services func() []discovery.ServiceEntry
	lookup   Lookup
	limit    *rate.Limiter
	now      func() time.Time

	mu      sync.Mutex
	cache   map[netip.Addr]*list.Element // of *answer
	order   *list.List                   // the most recently used first
	pending map[netip.Addr]chan struct{}
	docker  map[netip.Prefix]string // own address to the name of its Docker network
}

type answer struct {
	addr  netip.Addr
	name  string // "": there is none
	until time.Time
}

// New makes a resolver. services is the discovery view (nil: none); lookup is
// Docker's resolver (nil: no reverse lookups).
func New(cfg Config, hosts []Host, services func() []discovery.ServiceEntry, lookup Lookup) *Resolver {
	r := &Resolver{
		cfg: cfg, hosts: map[netip.Addr]string{}, hostName: map[string]bool{"localhost": true, KindUnknown: true}, services: services, lookup: lookup, now: time.Now,
		limit: rate.NewLimiter(rate.Limit(cfg.LookupsPerSecond), cfg.LookupsPerSecond),
		cache: map[netip.Addr]*list.Element{}, order: list.New(), pending: map[netip.Addr]chan struct{}{},
		docker: map[netip.Prefix]string{},
	}
	for _, h := range hosts {
		r.hostName[strings.ToLower(h.Name)] = true
		for _, a := range h.Addrs {
			r.hosts[a.Unmap()] = h.Name
		}
	}
	return r
}

// Names names every address in addrs, keyed as given. It waits for lookups
// no longer than ctx; what is not answered by then is unknown this time, and
// known the next.
func (r *Resolver) Names(ctx context.Context, addrs []string) map[string]Name {
	out := make(map[string]Name, len(addrs))
	announced := r.announced()
	waiting := map[string]netip.Addr{}
	var waits []chan struct{}
	for _, s := range addrs {
		if _, done := out[s]; done {
			continue
		}
		out[s] = Unknown
		a, err := netip.ParseAddr(s)
		if err != nil {
			continue
		}
		a = a.Unmap()
		switch {
		case r.hosts[a] != "":
			out[s] = Name{Name: r.hosts[a], Kind: KindHost, Source: "hosts"}
		case a.IsLoopback():
			out[s] = Name{Name: "localhost", Kind: KindHost, Source: "hosts"}
		default:
			name, wait := r.cached(a)
			if wait != nil {
				waiting[s], waits = a, append(waits, wait)
				continue
			}
			out[s] = r.either(name, announced[a])
		}
	}
	for _, w := range waits {
		select {
		case <-w:
		case <-ctx.Done():
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for s, a := range waiting {
		// Not answered yet: unknown, also when somebody announces it. Docker
		// may be about to say that it is another's.
		if e, ok := r.cache[a]; ok {
			out[s] = r.either(e.Value.(*answer).name, announced[a])
		}
	}
	return out
}

// either is the container's name if Docker gave one, else the service's. A
// service announces its address itself, and nothing checks that the address
// is its own.
func (r *Resolver) either(dns, announced string) Name {
	switch {
	case dns != "":
		return Name{Name: dns, Kind: KindContainer, Source: "dns"}
	case announced != "":
		return Name{Name: announced, Kind: KindService, Source: "discovery"}
	}
	return Unknown
}

// announced is each announced address's service, on the networks in use. Two
// services at one address name neither.
func (r *Resolver) announced() map[netip.Addr]string {
	if r.services == nil {
		return nil
	}
	out, twice := map[netip.Addr]string{}, map[netip.Addr]bool{}
	for _, e := range r.services() {
		a, err := netip.ParseAddr(e.Address)
		name := r.usable(cleanName(e.Name))
		if err != nil || name == "" || !r.inside(a.Unmap()) {
			continue
		}
		a = a.Unmap()
		if was, ok := out[a]; ok && was != name {
			twice[a] = true
		}
		out[a] = name
	}
	for a := range twice {
		delete(out, a)
	}
	return out
}

// cached is the kept name of a, "" when there is none. When nothing is known
// it starts a lookup if one is allowed now, and returns what closes when that
// one, or the one already under way, has ended.
func (r *Resolver) cached(a netip.Addr) (string, chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e, ok := r.cache[a]; ok {
		ans := e.Value.(*answer)
		if r.now().Before(ans.until) {
			r.order.MoveToFront(e)
			return ans.name, nil
		}
		r.order.Remove(e)
		delete(r.cache, a)
	}
	if w, ok := r.pending[a]; ok {
		return "", w
	}
	own, ok := r.own(a)
	if r.lookup == nil || !ok || !r.inside(a) || a == own.Masked().Addr().Next() || !r.limit.AllowN(r.now(), 1) {
		return "", nil
	}
	w := make(chan struct{})
	r.pending[a] = w
	go r.ask(a, own, w)
	return "", w
}

// own is this process's own address on the network a is on.
func (r *Resolver) own(a netip.Addr) (netip.Prefix, bool) {
	for _, p := range r.cfg.Own {
		if p.Contains(a) {
			return p, true
		}
	}
	return netip.Prefix{}, false
}

func (r *Resolver) inside(a netip.Addr) bool {
	for _, p := range r.cfg.Networks {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// ask makes one lookup and keeps its answer. It outlives the request that
// started it, not lookupTimeout.
func (r *Resolver) ask(a netip.Addr, own netip.Prefix, done chan struct{}) {
	ctx, cancel := context.WithTimeout(context.Background(), lookupTimeout)
	defer cancel()
	name := ""
	if network := r.networkOf(ctx, own); network != "" {
		got, err := r.lookup(ctx, a)
		if err == nil && len(got) == 1 { // several names: which one is a guess
			name = r.usable(containerName(got[0], network))
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	defer close(done)
	delete(r.pending, a)
	ttl := r.cfg.TTL
	if name == "" {
		ttl = r.cfg.NegativeTTL
	}
	r.cache[a] = r.order.PushFront(&answer{addr: a, name: name, until: r.now().Add(ttl)})
	for len(r.cache) > r.cfg.Max {
		last := r.order.Back()
		r.order.Remove(last)
		delete(r.cache, last.Value.(*answer).addr)
	}
}

// networkOf is what Docker calls the network that own is on. The process's own
// address is a container's, so this question Docker answers itself.
func (r *Resolver) networkOf(ctx context.Context, own netip.Prefix) string {
	r.mu.Lock()
	known := r.docker[own]
	r.mu.Unlock()
	if known != "" {
		return known
	}
	got, err := r.lookup(ctx, own.Addr())
	if err != nil || len(got) != 1 {
		return ""
	}
	s := cleanName(strings.TrimSuffix(got[0], "."))
	i := strings.LastIndexByte(s, '.')
	if i < 0 {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.docker[own] = s[i+1:]
	return s[i+1:]
}

// containerName is the container in Docker's answer, <container>.<network>.
// An answer under another name is not Docker's.
func containerName(ptr, network string) string {
	s, ok := strings.CutSuffix(cleanName(strings.TrimSuffix(ptr, ".")), "."+network)
	if !ok {
		return ""
	}
	return s
}

// usable is name unless it would pass for something else: an address, or one
// of the hosts.
func (r *Resolver) usable(name string) string {
	if isAddr(name) || r.hostName[strings.ToLower(name)] {
		return ""
	}
	return name
}

// cleanName is s when it reads as a DNS name (with the underscore Docker
// allows), else "". What an answer holds ends up on a page.
func cleanName(s string) string {
	if s == "" || len(s) > 253 {
		return ""
	}
	for label := range strings.SplitSeq(s, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return ""
		}
		for _, c := range []byte(label) {
			if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '_' {
				return ""
			}
		}
	}
	return s
}
