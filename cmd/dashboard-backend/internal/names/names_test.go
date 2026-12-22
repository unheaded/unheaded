// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package names

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"unheaded/pkg/discovery"
)

type fixture struct {
	*Resolver
	asked   atomic.Int64
	clock   atomic.Int64 // seconds
	mu      sync.Mutex
	answers map[string][]string
	entries []discovery.ServiceEntry
	hang    bool
	broken  bool
}

func (f *fixture) set(addr string, names ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers[addr] = names
}

func (f *fixture) one(t *testing.T, addr string) Name {
	t.Helper()
	got := f.Names(t.Context(), []string{addr})
	if len(got) != 1 {
		t.Fatalf("%d names for one address", len(got))
	}
	return got[addr]
}

func fixed(t *testing.T, change func(*Config)) *fixture {
	t.Helper()
	own := []netip.Prefix{netip.MustParsePrefix("172.28.250.250/16"), netip.MustParsePrefix("fd00:d0c0::250/64")}
	cfg := Config{Max: 100, TTL: 10 * time.Minute, NegativeTTL: time.Minute, LookupsPerSecond: 500, Own: own,
		Networks: []netip.Prefix{own[0].Masked(), own[1].Masked(), netip.MustParsePrefix("10.7.0.0/24")}}
	if change != nil {
		change(&cfg)
	}
	f := &fixture{answers: map[string][]string{}}
	r := New(cfg, []Host{{Name: "east", Addrs: addrs("192.168.13.1", "fd00:dead:beef::2")}, {Name: "west", Addrs: addrs("172.28.1.99")}},
		func() []discovery.ServiceEntry { return f.entries },
		func(ctx context.Context, a netip.Addr) ([]string, error) {
			if a == own[0].Addr() || a == own[1].Addr() { // Docker knows its own container
				return []string{"unheaded-dashboard.net."}, nil
			}
			addr := a.String()
			f.asked.Add(1)
			if f.hang {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if n := f.answers[addr]; n != nil {
				return n, nil
			}
			if f.broken {
				return nil, errors.New("server failure")
			}
			return nil, errNoName
		})
	r.now = func() time.Time { return time.Unix(1_000_000+f.clock.Load(), 0) }
	f.Resolver = r
	return f
}

func addrs(ss ...string) (out []netip.Addr) {
	for _, s := range ss {
		out = append(out, netip.MustParseAddr(s))
	}
	return out
}

func TestTheSourcesInOrder(t *testing.T) {
	f := fixed(t, nil)
	for _, a := range []string{"172.28.1.5", "172.28.1.6", "172.28.1.7", "172.28.1.99"} {
		f.set(a, "unheaded-wotan.net.")
	}
	f.entries = []discovery.ServiceEntry{
		{Name: "timeguru", Address: "172.28.1.6"}, {Name: "akira", Address: "172.28.1.10"}, {Name: "unheaded-kev", Address: "10.7.0.9"},
		{Name: "one", Address: "172.28.1.11"}, {Name: "two", Address: "172.28.1.11"}, {Name: "far", Address: "203.0.113.5"}, {Name: "East", Address: "172.28.1.12"},
		{Name: "someone", Address: "172.28.1.99"}, {Name: "someone", Address: "192.168.13.1"},
		{Name: "one", Address: "172.28.1.7"}, {Name: "two", Address: "172.28.1.7"},
		{Name: "<b>", Address: "172.28.1.8"}, {Name: "x", Address: "not an address"},
	}
	for addr, want := range map[string]Name{
		"192.168.13.1":        {"east", KindHost, "hosts"},
		"::ffff:192.168.13.1": {"east", KindHost, "hosts"},
		"172.28.1.99":         {"west", KindHost, "hosts"}, // over discovery and DNS
		"127.0.0.1":           {"localhost", KindHost, "hosts"},
		"::1":                 {"localhost", KindHost, "hosts"},
		"fd00:dead:beef::2":   {"east", KindHost, "hosts"},
		"172.28.1.6":          {"unheaded-wotan", KindContainer, "dns"},   // whoever announces it
		"172.28.1.10":         {"akira", KindService, "discovery"},        // Docker has no name for it
		"10.7.0.9":            {"unheaded-kev", KindService, "discovery"}, // a network Docker's resolver does not know
		"172.28.1.11":         Unknown,                                    // two announce it: neither
		"172.28.1.12":         Unknown,                                    // a service is not the host it calls itself
		"203.0.113.5":         Unknown,                                    // announced, but of no network in use
		"172.28.1.5":          {"unheaded-wotan", KindContainer, "dns"},
		"172.28.1.7":          {"unheaded-wotan", KindContainer, "dns"},
		"172.28.1.8":          Unknown,
		"172.28.1.9":          Unknown,
		"8.8.8.8":             Unknown,
		"not an address":      Unknown,
		"":                    Unknown,
	} {
		if got := f.one(t, addr); got != want {
			t.Errorf("%q: %+v, want %+v", addr, got, want)
		}
	}
}

// An address of somebody else's network is never sent to a resolver, and its
// owner's PTR record never names it.
func TestOnlyOwnNetworksAreLookedUp(t *testing.T) {
	f := fixed(t, nil)
	// Nor a gateway, which is no container: Docker would ask the host's DNS
	// servers. Nor one of a network this process has no address on.
	for _, a := range []string{"203.0.113.5", "172.28.0.1", "fd00:d0c0::1", "10.7.0.5", "fe80::1", "0.0.0.0"} {
		f.set(a, "unheaded-wotan.net")
		if got := f.one(t, a); got != Unknown || f.asked.Load() != 0 {
			t.Errorf("%s: %+v after %d lookups", a, got, f.asked.Load())
		}
	}
	g := fixed(t, func(c *Config) { c.Networks = c.Networks[1:] })
	g.set("172.28.1.5", "a.net")
	if got := g.one(t, "172.28.1.5"); got != Unknown || g.asked.Load() != 0 {
		t.Errorf("outside DASHBOARD_NAMES_NETWORKS: %+v after %d lookups", got, g.asked.Load())
	}
}

// What Docker passed on to another DNS server does not name a container
// (the review's F5), and no container passes for a host or an address (F9).
func TestWhoseAnswerItIs(t *testing.T) {
	f := fixed(t, nil)
	for i, ptr := range []string{"laptop.lan.", "unheaded-wotan.other_net.", "net.", "8.8.8.8.net.", "east.net.", "WEST.net.", "localhost.net.", "unknown.net.", "wotan.net.evil."} {
		a := fmt.Sprintf("172.28.1.%d", 20+i)
		f.set(a, ptr)
		if got := f.one(t, a); got != Unknown {
			t.Errorf("%s became %+v", ptr, got)
		}
	}
	// While Docker has not answered, an announcement does not stand in.
	f.hang = true
	f.entries = []discovery.ServiceEntry{{Name: "kanban-app", Address: "172.28.1.50"}}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if got := f.Names(ctx, []string{"172.28.1.50"})["172.28.1.50"]; got != Unknown {
		t.Errorf("before Docker's answer: %+v", got)
	}
}

// An announcement counts once Docker has said that the address is nobody's:
// not when it was not asked, and not when it could not say (G3).
func TestAnAnnouncementWaitsForDocker(t *testing.T) {
	liar := []discovery.ServiceEntry{{Name: "kanban-app", Address: "172.28.1.2"}}
	f := fixed(t, func(c *Config) { c.LookupsPerSecond = 1 })
	f.entries = liar
	f.one(t, "172.28.1.3") // spends the second's one lookup
	if got := f.one(t, "172.28.1.2"); got != Unknown || f.asked.Load() != 1 {
		t.Errorf("not asked: %+v", got)
	}
	f = fixed(t, nil)
	f.entries, f.broken = liar, true
	if got := f.one(t, "172.28.1.2"); got != Unknown {
		t.Errorf("Docker could not say: %+v", got)
	}
	f.broken = false
	f.clock.Store(61)
	if got := f.one(t, "172.28.1.2"); got.Name != "kanban-app" || got.Kind != KindService {
		t.Errorf("Docker says it is nobody's: %+v", got)
	}
	// Two names, or one that passes for a host: somebody has the address.
	for _, ptr := range [][]string{{"a.net", "b.net"}, {"east.net"}, {"web-.net."}} {
		f = fixed(t, nil)
		f.entries = liar
		f.set("172.28.1.2", ptr...)
		if got := f.one(t, "172.28.1.2"); got != Unknown {
			t.Errorf("%v: %+v", ptr, got)
		}
	}
	// An answer that came from elsewhere, or an empty one: no container has it.
	for _, ptr := range [][]string{{"laptop.lan."}, {}} {
		f = fixed(t, nil)
		f.entries = liar
		f.set("172.28.1.2", ptr...)
		if got := f.one(t, "172.28.1.2"); got.Name != "kanban-app" {
			t.Errorf("%v: %+v", ptr, got)
		}
	}
	// The gateway is the host's, whoever announces it.
	f = fixed(t, nil)
	f.entries = []discovery.ServiceEntry{{Name: "kanban-app", Address: "172.28.0.1"}}
	if got := f.one(t, "172.28.0.1"); got != Unknown {
		t.Errorf("the gateway: %+v", got)
	}
}

// Each network has its own name, and an answer under the other's is none.
func TestTwoNetworks(t *testing.T) {
	a, b := netip.MustParsePrefix("172.28.1.250/24"), netip.MustParsePrefix("172.28.2.250/24")
	answers := map[string]string{"172.28.1.250": "me.data.", "172.28.2.250": "me.observe.", "172.28.1.5": "wotan.data.", "172.28.2.5": "victoria.observe.", "172.28.2.6": "wotan.data."}
	r := New(Config{Max: 100, TTL: time.Minute, NegativeTTL: time.Minute, LookupsPerSecond: 100, Own: []netip.Prefix{a, b}, Networks: []netip.Prefix{a.Masked(), b.Masked()}}, nil, nil,
		func(_ context.Context, a netip.Addr) ([]string, error) { return []string{answers[a.String()]}, nil })
	got := r.Names(t.Context(), []string{"172.28.1.5", "172.28.2.5", "172.28.2.6"})
	if got["172.28.1.5"].Name != "wotan" || got["172.28.2.5"].Name != "victoria" || got["172.28.2.6"] != Unknown {
		t.Errorf("%+v", got)
	}
}

func TestGateway(t *testing.T) {
	for own, want := range map[string]string{"172.28.1.11/24": "172.28.1.1", "10.0.0.6/30": "10.0.0.5", "fd00::9/64": "fd00::1", "10.0.0.1/31": "invalid IP", "10.0.0.1/32": "invalid IP"} {
		if got := gateway(netip.MustParsePrefix(own)); got.String() != want {
			t.Errorf("%s: %s, want %s", own, got, want)
		}
	}
}

// Many lookups at once ask for the network's name once, and one that cannot
// be learned does not pile them up.
func TestTheNetworkIsLearnedOnce(t *testing.T) {
	own := netip.MustParsePrefix("172.28.1.250/24")
	var self atomic.Int64
	hang := make(chan struct{})
	r := New(Config{Max: 100, TTL: time.Minute, NegativeTTL: time.Minute, LookupsPerSecond: 100, Own: []netip.Prefix{own}, Networks: []netip.Prefix{own.Masked()}}, nil, nil,
		func(_ context.Context, a netip.Addr) ([]string, error) {
			if a == own.Addr() {
				self.Add(1)
				<-hang
				return []string{"me.net."}, nil
			}
			return []string{"c.net."}, nil
		})
	var many []string
	for i := range 20 {
		many = append(many, fmt.Sprintf("172.28.1.%d", i+2))
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	r.Names(ctx, many)
	close(hang)
	for a, n := range r.Names(t.Context(), many) {
		if n.Name != "c" {
			t.Errorf("%s: %+v", a, n)
		}
	}
	if n := self.Load(); n != 1 {
		t.Errorf("asked %d times what the network is called", n)
	}
}

func TestAnswersAreKept(t *testing.T) {
	f := fixed(t, nil)
	f.set("172.28.1.5", "a.net")
	for range 3 {
		f.one(t, "172.28.1.5")
		f.one(t, "172.28.1.6") // no answer, kept too
	}
	if n := f.asked.Load(); n != 2 {
		t.Errorf("%d lookups for two addresses", n)
	}
	f.set("172.28.1.5", "b.net")
	f.set("172.28.1.6", "c.net")
	f.clock.Store(61) // past the negative TTL
	if got := f.one(t, "172.28.1.6"); got.Name != "c" {
		t.Errorf("a miss is kept too long: %+v", got)
	}
	if got := f.one(t, "172.28.1.5"); got.Name != "a" || f.asked.Load() != 3 {
		t.Errorf("a name is dropped with the misses: %+v", got)
	}
	f.clock.Store(601)
	if got := f.one(t, "172.28.1.5"); got.Name != "b" {
		t.Errorf("a name outlives its TTL: %+v", got)
	}
}

func TestAnAnswerThatIsNoName(t *testing.T) {
	for _, ptr := range []string{"a b.net", "<img src=x>.net", "a\x00.net", "a\nb.net", "é.net", strings.Repeat("a.", 130) + "net", strings.Repeat("a", 64) + ".net", "nodot", "", ".", ".net", "a..net", "-a.net"} {
		f := fixed(t, nil)
		f.set("172.28.1.5", ptr)
		if got := f.one(t, "172.28.1.5"); got != Unknown {
			t.Errorf("%q became %+v", ptr, got)
		}
	}
	f := fixed(t, nil)
	f.set("172.28.1.5", "a.net", "b.net")
	if got := f.one(t, "172.28.1.5"); got != Unknown {
		t.Errorf("two answers became %+v", got)
	}
	f.set("172.28.1.6", "my.app_1.net.")
	if got := f.one(t, "172.28.1.6"); got.Name != "my.app_1" {
		t.Errorf("%+v", got)
	}
}

func TestTheCacheIsBounded(t *testing.T) {
	f := fixed(t, nil)
	for i := range 200 {
		f.one(t, fmt.Sprintf("172.28.2.%d", i))
		f.one(t, "172.28.2.0") // used all along: stays
	}
	if len(f.cache) != 100 || f.order.Len() != 100 || len(f.pending) != 0 {
		t.Errorf("%d kept, %d in order, %d pending", len(f.cache), f.order.Len(), len(f.pending))
	}
	if f.asked.Load() != 200 {
		t.Errorf("%d lookups: the one in use was dropped", f.asked.Load())
	}
}

// Past the limit an address is unknown at once; it is not queued.
func TestLookupsAreLimited(t *testing.T) {
	f := fixed(t, func(c *Config) { c.LookupsPerSecond = 5 })
	var addrs []string
	for i := range 250 {
		addrs = append(addrs, fmt.Sprintf("172.28.3.%d", i))
	}
	f.Names(t.Context(), addrs)
	if n := f.asked.Load(); n != 5 || len(f.pending) != 0 {
		t.Errorf("%d lookups in one second, %d pending", n, len(f.pending))
	}
	f.clock.Store(1)
	f.Names(t.Context(), addrs)
	if n := f.asked.Load(); n != 10 {
		t.Errorf("%d lookups after another second", n)
	}
}

// A resolver that does not answer holds no request and is asked once.
func TestASlowResolver(t *testing.T) {
	f := fixed(t, nil)
	f.hang = true
	start := time.Now()
	for range 3 {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		if got := f.Names(ctx, []string{"172.28.1.5", "192.168.13.1"}); got["172.28.1.5"] != Unknown || got["192.168.13.1"].Name != "east" {
			t.Errorf("%+v", got)
		}
		cancel()
	}
	if d := time.Since(start); d > time.Second || f.asked.Load() != 1 {
		t.Errorf("%v, %d lookups", d, f.asked.Load())
	}
	if got := f.one(t, "172.28.1.5"); got != Unknown || time.Since(start) > lookupTimeout+time.Second {
		t.Errorf("%+v after %v", got, time.Since(start))
	}
}

func TestTogether(t *testing.T) {
	f := fixed(t, nil)
	f.set("172.28.1.5", "a.net")
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			if got := f.Names(t.Context(), []string{"172.28.1.5"})["172.28.1.5"]; got.Name != "a" {
				t.Errorf("%+v", got)
			}
		})
	}
	wg.Wait()
	if n := f.asked.Load(); n != 1 {
		t.Errorf("%d lookups for one address", n)
	}
}

func TestFromEnv(t *testing.T) {
	c, err := FromEnv()
	if err != nil || c.Max != 4096 || c.TTL != 10*time.Minute || c.NegativeTTL != time.Minute || c.LookupsPerSecond != 20 {
		t.Fatalf("%+v %v", c, err)
	}
	for _, p := range c.Networks {
		if !p.Addr().IsPrivate() {
			t.Errorf("%s is nobody's own network", p)
		}
	}
	for k, vs := range map[string][]string{
		"DASHBOARD_NAMES_MAX":             {"0", "-1", "many", "99999999"},
		"DASHBOARD_NAMES_LOOKUPS_PER_SEC": {"0", "5000", "1.5"},
		"DASHBOARD_NAMES_TTL":             {"10", "0s", "48h", "-1m"},
		"DASHBOARD_NAMES_NEGATIVE_TTL":    {"x", "1ms"},
		"DASHBOARD_NAMES_NETWORKS":        {"172.28.1.0", "172.28.1.0/24,", "lan"},
	} {
		for _, v := range vs {
			t.Run(k+"="+v, func(t *testing.T) {
				t.Setenv(k, v)
				if _, err := FromEnv(); err == nil || !strings.Contains(err.Error(), k) {
					t.Errorf("%v", err)
				}
			})
		}
	}
	own := c.Networks
	if c.Announced {
		t.Error("announcements are read without being asked for")
	}
	t.Setenv("DASHBOARD_NAMES_NETWORKS", "172.28.1.7/24, fd00::/48")
	if c, err := FromEnv(); err != nil || !c.Announced || fmt.Sprint(c.Networks[len(own):]) != "[172.28.1.0/24 fd00::/48]" || fmt.Sprint(c.Networks[:len(own)]) != fmt.Sprint(own) {
		t.Errorf("%v %v, want the own networks %v too", c.Networks, err, own)
	}
}

func TestHostsFromEnv(t *testing.T) {
	if h, err := HostsFromEnv(); h != nil || err != nil {
		t.Errorf("%v %v", h, err)
	}
	t.Setenv(EnvHosts, "west=192.168.13.2, west=172.28.1.1,east=192.168.13.1,west=fd00:dead:beef::1")
	h, err := HostsFromEnv()
	if err != nil || fmt.Sprint(h) != "[{west [192.168.13.2 172.28.1.1 fd00:dead:beef::1]} {east [192.168.13.1]}]" {
		t.Errorf("%v %v", h, err)
	}
	for _, v := range []string{"west", "west=", "=10.0.0.1", "west=lan", "west=10.0.0.1,", "<b>=10.0.0.1", "10.0.0.9=10.0.0.1", "a=10.0.0.1,b=10.0.0.1", "a=::ffff:10.0.0.1,b=10.0.0.1", "a=0.0.0.0", "a=fe80::1%eth0"} {
		t.Setenv(EnvHosts, v)
		if h, err := HostsFromEnv(); err == nil || !strings.Contains(err.Error(), EnvHosts) {
			t.Errorf("%q: %v %v", v, h, err)
		}
	}
}

func FuzzCleanName(f *testing.F) {
	for _, s := range []string{"unheaded-wotan.net.", "", "a..b", "<script>", "a\x00b", strings.Repeat("a.", 200)} {
		f.Add(s)
	}
	ok := regexp.MustCompile(`^[A-Za-z0-9_]([A-Za-z0-9_-]*[A-Za-z0-9_])?(\.[A-Za-z0-9_]([A-Za-z0-9_-]*[A-Za-z0-9_])?)*$`)
	f.Fuzz(func(t *testing.T, s string) {
		for _, got := range []string{cleanName(s), containerName(s, "net")} {
			if got != "" && (len(got) > 253 || !ok.MatchString(got)) {
				t.Fatalf("%q became %q", s, got)
			}
		}
	})
}

// East's unit has no AF_NETLINK: asking for the own addresses fails, and the
// dashboard starts all the same and names its hosts (2026-12-16).
func TestWithoutNetlink(t *testing.T) {
	real := interfaceAddrs
	t.Cleanup(func() { interfaceAddrs = real })
	interfaceAddrs = func() ([]net.Addr, error) {
		return nil, errors.New("netlinkrib: address family not supported by protocol")
	}
	c, err := FromEnv()
	if err != nil || c.OwnUnknown == nil || len(c.Own) != 0 || len(c.Networks) != 0 {
		t.Fatalf("%+v %v", c, err)
	}
	r := New(c, []Host{{Name: "east", Addrs: addrs("192.168.13.1")}}, nil, nil)
	if got := r.Names(t.Context(), []string{"192.168.13.1", "192.168.13.9"}); got["192.168.13.1"].Name != "east" || got["192.168.13.9"] != Unknown {
		t.Errorf("%+v", got)
	}
}

// The topology reads the same announcements under the same rules: a usable
// name at an address inside the networks in use (ADR-076).
func TestAnnouncedIsTheAdmittedDiscoveryView(t *testing.T) {
	f := fixed(t, nil)
	seen := time.Unix(1_000_000, 0)
	f.entries = []discovery.ServiceEntry{
		{Name: "kanban-app", Address: "172.28.1.2", Port: 20001, Health: "healthy", LastSeen: seen, Metadata: map[string]string{"k": "v"}},
		{Name: "mapped", Address: "::ffff:10.7.0.9", Port: 1},
		{Name: "outside", Address: "203.0.113.7", Port: 1},
		{Name: "by-name", Address: "evil.example", Port: 1},
		{Name: "east", Address: "172.28.1.3", Port: 1},     // passes for a host
		{Name: "10.7.0.1", Address: "172.28.1.4", Port: 1}, // passes for an address
		{Name: "<script>", Address: "172.28.1.5", Port: 1}, // would end up on a page
		{Name: "", Address: "172.28.1.6", Port: 1},
	}
	got, on := f.Announced()
	if !on || len(got) != 2 {
		t.Fatalf("on %v, %+v", on, got)
	}
	if got[0].Name != "kanban-app" || got[0].Address != "172.28.1.2" || got[0].Port != 20001 || got[0].Health != "healthy" || !got[0].LastSeen.Equal(seen) || got[0].Metadata != nil {
		t.Errorf("%+v", got[0])
	}
	if got[1].Name != "mapped" || got[1].Address != "10.7.0.9" {
		t.Errorf("%+v", got[1])
	}
	none := New(Config{Max: 1}, nil, nil, nil)
	if got, on := none.Announced(); on || got != nil {
		t.Errorf("without a discovery view: on %v, %+v", on, got)
	}
}
