// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

package discovery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	wotanClient "unheaded/pkg/wotan-client"
)

// watchFake is a Wotan client for Watch: it counts streams and delivers
// what the test sends.
type watchFake struct {
	mu      sync.Mutex
	streams int
	joins   int
	ch      chan *wotanClient.Message
}

func newWatchFake() *watchFake { return &watchFake{ch: make(chan *wotanClient.Message, 512)} }

func (f *watchFake) Subscribe(_ context.Context, topic, name string) (*wotanClient.Subscriber, error) {
	f.mu.Lock()
	f.joins++
	f.mu.Unlock()
	return &wotanClient.Subscriber{Topic: topic, DisplayName: name, Status: "approved"}, nil
}

func (f *watchFake) StreamMessages(context.Context, string) (<-chan *wotanClient.Message, error) {
	f.mu.Lock()
	f.streams++
	f.mu.Unlock()
	return f.ch, nil
}

func (f *watchFake) announce(sender, name, addr string, port int) {
	b, _ := json.Marshal(ServiceEntry{Name: name, Address: addr, Port: port, Health: "healthy"})
	f.ch <- &wotanClient.Message{Topic: DiscoveryTopic, Payload: string(b), VerifiedSender: sender, CreatedAt: time.Now()}
}

func refusedCount(t *testing.T, reason string) float64 {
	t.Helper()
	var buf bytes.Buffer
	if err := discoveryRefused.Write(&buf); err != nil {
		t.Fatal(err)
	}
	return seriesIn(t, &buf, `unheaded_discovery_refused_total{reason="`+reason+`"} `)
}

func seriesIn(t *testing.T, r io.Reader, prefix string) float64 {
	t.Helper()
	b, _ := io.ReadAll(r)
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, prefix) {
			v, err := strconv.ParseFloat(strings.TrimPrefix(line, prefix), 64)
			if err != nil {
				t.Fatal(err)
			}
			return v
		}
	}
	return 0
}

func admitLab() Admit {
	return Admit{
		AllowSubnets: []netip.Prefix{netip.MustParsePrefix("10.10.20.0/24")},
		Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
			switch host {
			case "inside":
				return []netip.Addr{netip.MustParseAddr("10.10.20.9")}, nil
			case "outside":
				return []netip.Addr{netip.MustParseAddr("192.0.2.7")}, nil
			}
			return nil, errors.New("no such host")
		},
	}
}

func startWatch(t *testing.T, a Admit) (*Registry, *watchFake) {
	t.Helper()
	f := newWatchFake()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	reg, err := watch(ctx, f, "akira", a, DefaultTTL, ReapInterval)
	if err != nil {
		t.Fatal(err)
	}
	return reg, f
}

func TestWatchAdmitsVerifiedSender(t *testing.T) {
	reg, f := startWatch(t, admitLab())
	before := refusedCount(t, "sender")
	f.announce("sword", "sword", "10.10.20.7", 19011)
	f.announce("sword", "timeguru", "10.10.20.8", 19000) // sword may not announce timeguru
	waitFor(t, "sword admitted", func() bool { _, err := reg.Resolve("sword"); return err == nil })
	waitFor(t, "the forged name refused", func() bool { return refusedCount(t, "sender")-before == 1 })
	if _, err := reg.Resolve("timeguru"); err == nil {
		t.Fatal("a name announced by another sender was admitted")
	}
}

func TestWatchRefusesAddressOutsideSubnets(t *testing.T) {
	reg, f := startWatch(t, admitLab())
	before := refusedCount(t, "address")
	f.announce("sword", "sword", "10.10.20.7", 19011)
	f.announce("timeguru", "timeguru", "192.0.2.1", 19000)
	f.announce("kanban-app", "kanban-app", "outside", 20001)
	f.announce("akira", "akira", "", 19100)
	f.announce("trace-collector", "trace-collector", "inside", 16671)
	waitFor(t, "inside by name", func() bool { _, err := reg.Resolve("trace-collector"); return err == nil })
	waitFor(t, "three refused", func() bool { return refusedCount(t, "address")-before == 3 })
	for _, n := range []string{"timeguru", "kanban-app", "akira"} {
		if _, err := reg.Resolve(n); err == nil {
			t.Errorf("%s admitted from outside the subnets", n)
		}
	}
	e, _ := reg.Resolve("trace-collector")
	if e.Address != "10.10.20.9" {
		t.Errorf("kept address %q, want the checked IP 10.10.20.9", e.Address)
	}
}

func TestWatchBounded(t *testing.T) {
	a := admitLab()
	a.MaxEntries = 3
	reg, f := startWatch(t, a)
	before := refusedCount(t, "full")
	for i := 0; i < 4; i++ {
		n := "svc" + strconv.Itoa(i)
		f.announce(n, n, "10.10.20."+strconv.Itoa(i+1), 19000)
	}
	waitFor(t, "the fourth refused", func() bool { return refusedCount(t, "full")-before == 1 })
	// A full registry still takes news of a service it knows.
	f.announce("svc0", "svc0", "10.10.20.200", 19000)
	waitFor(t, "a known service's new address", func() bool { e, err := reg.Resolve("svc0"); return err == nil && e.Address == "10.10.20.200" })
	if n := len(reg.ResolveAll()); n != 3 {
		t.Fatalf("%d entries, want 3", n)
	}
	if MaxDiscovered != 256 {
		t.Errorf("MaxDiscovered = %d, want 256", MaxDiscovered)
	}
}

func TestWatchReaps(t *testing.T) {
	f := newWatchFake()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reg, err := watch(ctx, f, "akira", admitLab(), 30*time.Millisecond, 5*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	admitted := make(chan struct{}, 1)
	reg.Watch(func(ServiceEntry) { admitted <- struct{}{} })
	f.announce("sword", "sword", "10.10.20.7", 19011)
	<-admitted
	waitFor(t, "an entry nobody announces again dropped", func() bool { _, err := reg.Resolve("sword"); return err != nil })
}

// What an announcement must be to count: a live message with a port a peer
// can dial. History is refused here as in wotanTopics.
func TestWatchIgnoresHistoryAndBadPorts(t *testing.T) {
	reg, f := startWatch(t, admitLab())
	before := refusedCount(t, "decode")
	put := func(name string, port int, change func(*wotanClient.Message)) {
		b, _ := json.Marshal(ServiceEntry{Name: name, Address: "10.10.20.7", Port: port})
		m := &wotanClient.Message{Payload: string(b), VerifiedSender: name, CreatedAt: time.Now()}
		if change != nil {
			change(m)
		}
		f.ch <- m
	}
	put("old", 1, func(m *wotanClient.Message) { m.CreatedAt = time.Now().Add(-time.Hour) })
	put("deleted", 1, func(m *wotanClient.Message) { m.Deleted = true })
	put("port-0", 0, nil)
	put("port-minus", -1, nil)
	put("port-over", 65536, nil)
	put("not-json", 1, func(m *wotanClient.Message) { m.Payload = "x" })
	put("live", 65535, nil)
	waitFor(t, "the live one", func() bool { _, err := reg.Resolve("live"); return err == nil })
	for _, n := range []string{"old", "deleted", "port-0", "port-minus", "port-over", "not-json"} {
		if _, err := reg.Resolve(n); err == nil {
			t.Errorf("%s admitted", n)
		}
	}
	if n := refusedCount(t, "decode") - before; n != 4 {
		t.Errorf("%v counted as decode, want 4", n)
	}
}

// Of a name's addresses the first one inside the subnets is kept, and an IPv4
// address in its IPv6 form is the same address.
func TestCheckedAddr(t *testing.T) {
	a := admitLab()
	a.Resolve = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("192.0.2.7"), netip.MustParseAddr("::ffff:10.10.20.9")}, nil
	}
	for addr, want := range map[string]string{
		"two-addresses":          "10.10.20.9",
		"::ffff:10.10.20.7":      "10.10.20.7",
		"::ffff:192.0.2.7":       "",
		"fd00::7":                "",
		strings.Repeat("a", 254): "",
	} {
		ip, ok := checkedAddr(context.Background(), a, addr)
		if ok != (want != "") || ok && ip.String() != want {
			t.Errorf("%.20s: %v %v, want %q", addr, ip, ok, want)
		}
	}
}

func TestWatchOneStream(t *testing.T) {
	_, f := startWatch(t, admitLab())
	waitFor(t, "the stream", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.streams > 0 })
	time.Sleep(20 * time.Millisecond)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.streams != 1 {
		t.Fatalf("%d StreamMessages calls, want 1", f.streams)
	}
}

func TestNoSubnetsMeansOff(t *testing.T) {
	f := newWatchFake()
	if _, err := Watch(context.Background(), f, "akira", Admit{}); err == nil {
		t.Fatal("Watch with no subnets returned no error")
	}
	if f.joins != 0 || f.streams != 0 {
		t.Fatalf("subscribed with no subnets: joins %d streams %d", f.joins, f.streams)
	}
}

// A stream that ends is joined again, and entries are reaped meanwhile: the
// reader used to stop for good, with every service it knew still listed.
func TestWatchOutlivesItsStream(t *testing.T) {
	f := newWatchFake()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reg, err := watch(ctx, f, "akira", admitLab(), 200*time.Millisecond, 10*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	seen := make(chan string, 8)
	reg.Watch(func(e ServiceEntry) { seen <- e.Name })
	f.announce("sword", "sword", "10.10.20.7", 19011)
	if got := <-seen; got != "sword" {
		t.Fatalf("admitted %q", got)
	}
	f.mu.Lock()
	ended := f.ch
	f.ch = make(chan *wotanClient.Message, 8)
	f.mu.Unlock()
	close(ended)
	waitFor(t, "sword reaped", func() bool { _, err := reg.Resolve("sword"); return err != nil })
	f.announce("timeguru", "timeguru", "10.10.20.8", 19000)
	select {
	case got := <-seen:
		if got != "timeguru" {
			t.Fatalf("admitted %q", got)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("nothing read after the stream ended")
	}
}
