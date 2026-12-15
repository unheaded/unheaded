// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package names

import (
	"context"
	"errors"
	"fmt"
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
	cfg := Config{Max: 100, TTL: 10 * time.Minute, NegativeTTL: time.Minute, LookupsPerSecond: 500,
		Networks: []netip.Prefix{netip.MustParsePrefix("172.28.0.0/16"), netip.MustParsePrefix("fd00:d0c0::/32")}}
	if change != nil {
		change(&cfg)
	}
	f := &fixture{answers: map[string][]string{}}
	r, err := New(cfg, map[string]string{"192.168.13.1": "east", "172.28.1.99": "west"},
		func() []discovery.ServiceEntry { return f.entries },
		func(ctx context.Context, addr string) ([]string, error) {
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
			return nil, errors.New("no such host")
		})
	if err != nil {
		t.Fatal(err)
	}
	r.now = func() time.Time { return time.Unix(1_000_000+f.clock.Load(), 0) }
	f.Resolver = r
	return f
}

func TestTheSourcesInOrder(t *testing.T) {
	f := fixed(t, nil)
	for _, a := range []string{"172.28.1.5", "172.28.1.6", "172.28.1.7", "172.28.1.99"} {
		f.set(a, "unheaded-wotan.unheaded-dev_data.")
	}
	f.entries = []discovery.ServiceEntry{
		{Name: "timeguru", Address: "172.28.1.6"}, {Name: "someone", Address: "172.28.1.99"}, {Name: "someone", Address: "192.168.13.1"},
		{Name: "one", Address: "172.28.1.7"}, {Name: "two", Address: "172.28.1.7"},
		{Name: "<b>", Address: "172.28.1.8"}, {Name: "x", Address: "not an address"},
	}
	for addr, want := range map[string]Name{
		"192.168.13.1":        {"east", KindHost, "hosts"},
		"::ffff:192.168.13.1": {"east", KindHost, "hosts"},
		"172.28.1.99":         {"west", KindHost, "hosts"}, // over discovery and DNS
		"127.0.0.1":           {"localhost", KindHost, "hosts"},
		"::1":                 {"localhost", KindHost, "hosts"},
		"172.28.1.6":          {"timeguru", KindService, "discovery"}, // over DNS
		"172.28.1.5":          {"unheaded-wotan", KindContainer, "dns"},
		"172.28.1.7":          {"unheaded-wotan", KindContainer, "dns"}, // two announce it: neither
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
	f.set("203.0.113.5", "unheaded-wotan.unheaded-dev_data")
	if got := f.one(t, "203.0.113.5"); got != Unknown || f.asked.Load() != 0 {
		t.Errorf("%+v after %d lookups", got, f.asked.Load())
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
	f.set("172.28.1.6", "my.app_1.unheaded-dev_data.")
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
	t.Setenv("DASHBOARD_NAMES_NETWORKS", "172.28.1.7/24, fd00::/48")
	if c, err := FromEnv(); err != nil || fmt.Sprint(c.Networks) != "[172.28.1.0/24 fd00::/48]" {
		t.Errorf("%v %v", c.Networks, err)
	}
	if _, err := New(Config{}, map[string]string{"east": "east"}, nil, nil); err == nil {
		t.Error("a host without an address was taken")
	}
}

func FuzzCleanName(f *testing.F) {
	for _, s := range []string{"unheaded-wotan.unheaded-dev_data.", "", "a..b", "<script>", "a\x00b", strings.Repeat("a.", 200)} {
		f.Add(s)
	}
	ok := regexp.MustCompile(`^[A-Za-z0-9_]([A-Za-z0-9_-]*[A-Za-z0-9_])?(\.[A-Za-z0-9_]([A-Za-z0-9_-]*[A-Za-z0-9_])?)*$`)
	f.Fuzz(func(t *testing.T, s string) {
		for _, got := range []string{cleanName(s), containerName(s)} {
			if got != "" && (len(got) > 253 || !ok.MatchString(got)) {
				t.Fatalf("%q became %q", s, got)
			}
		}
	})
}
