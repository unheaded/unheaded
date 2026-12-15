// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package names says what an address is called, from what the dashboard may
// already read (ADR-161): the hosts it knows, the services that announce
// themselves on system.discovery, and the reverse answers of Docker's own
// resolver. An address none of them names is unknown; a name is never
// derived from a range, a port or the address itself.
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
	Networks         []netip.Prefix // DASHBOARD_NAMES_NETWORKS: nothing outside them is looked up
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
	nets, err := ownNetworks()
	if err != nil {
		return Config{}, err
	}
	c.Networks = nets
	return c, nil
}

// ownNetworks are the networks this process has an address on: the ones
// whose containers Docker's resolver can name. An address outside them would
// be asked of whatever DNS server the host uses.
func ownNetworks() ([]netip.Prefix, error) {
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
		out = append(out, p.Masked())
	}
	return out, nil
}

// Docker is whether this process asks Docker's embedded resolver, the only
// one whose reverse answers name containers.
func Docker() bool {
	b, err := os.ReadFile("/etc/resolv.conf")
	if err != nil {
		return false
	}
	for line := range strings.Lines(string(b)) {
		if f := strings.Fields(line); len(f) == 2 && f[0] == "nameserver" && f[1] == "127.0.0.11" {
			return true
		}
	}
	return false
}

// Lookup asks a resolver for an address's names (net.Resolver.LookupAddr).
type Lookup func(ctx context.Context, addr string) ([]string, error)

// Resolver names addresses.
type Resolver struct {
	cfg      Config
	hosts    map[netip.Addr]string
	services func() []discovery.ServiceEntry
	lookup   Lookup
	limit    *rate.Limiter
	now      func() time.Time

	mu      sync.Mutex
	cache   map[netip.Addr]*list.Element // of *answer
	order   *list.List                   // the most recently used first
	pending map[netip.Addr]chan struct{}
}

type answer struct {
	addr  netip.Addr
	name  string // "": there is none
	until time.Time
}

// New makes a resolver. hosts maps an address to its host's name; services
// is the discovery view (nil: none); lookup is Docker's resolver (nil: no
// reverse lookups).
func New(cfg Config, hosts map[string]string, services func() []discovery.ServiceEntry, lookup Lookup) (*Resolver, error) {
	r := &Resolver{
		cfg: cfg, hosts: map[netip.Addr]string{}, services: services, lookup: lookup, now: time.Now,
		limit: rate.NewLimiter(rate.Limit(cfg.LookupsPerSecond), cfg.LookupsPerSecond),
		cache: map[netip.Addr]*list.Element{}, order: list.New(), pending: map[netip.Addr]chan struct{}{},
	}
	for addr, name := range hosts {
		a, err := netip.ParseAddr(addr)
		if err != nil {
			return nil, fmt.Errorf("host %s: %q is not an address", name, addr)
		}
		r.hosts[a.Unmap()] = name
	}
	return r, nil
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
		case announced[a] != "":
			out[s] = Name{Name: announced[a], Kind: KindService, Source: "discovery"}
		default:
			name, wait := r.cached(a)
			if name != "" {
				out[s] = container(name)
			}
			if wait != nil {
				waiting[s], waits = a, append(waits, wait)
			}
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
		if e, ok := r.cache[a]; ok && e.Value.(*answer).name != "" {
			out[s] = container(e.Value.(*answer).name)
		}
	}
	return out
}

func container(name string) Name { return Name{Name: name, Kind: KindContainer, Source: "dns"} }

// announced is each announced address's service. Two services at one address
// (a host's, or a spoofed one) name neither.
func (r *Resolver) announced() map[netip.Addr]string {
	if r.services == nil {
		return nil
	}
	out, twice := map[netip.Addr]string{}, map[netip.Addr]bool{}
	for _, e := range r.services() {
		a, err := netip.ParseAddr(e.Address)
		name := cleanName(e.Name)
		if err != nil || name == "" {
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
	if r.lookup == nil || !r.inside(a) || !r.limit.AllowN(r.now(), 1) {
		return "", nil
	}
	w := make(chan struct{})
	r.pending[a] = w
	go r.ask(a, w)
	return "", w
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
func (r *Resolver) ask(a netip.Addr, done chan struct{}) {
	ctx, cancel := context.WithTimeout(context.Background(), lookupTimeout)
	defer cancel()
	got, err := r.lookup(ctx, a.String())
	name := ""
	if err == nil && len(got) == 1 { // several names: which one is a guess
		name = containerName(got[0])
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

// containerName is the container in Docker's answer, <container>.<network>.
func containerName(ptr string) string {
	s := cleanName(strings.TrimSuffix(ptr, "."))
	i := strings.LastIndexByte(s, '.')
	if i < 0 {
		return ""
	}
	return s[:i]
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
