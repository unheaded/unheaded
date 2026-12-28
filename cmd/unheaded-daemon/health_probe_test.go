// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeProber records every probe and answers from a function.
type fakeProber struct {
	mu    sync.Mutex
	calls []string // "ip:port path"
	err   func(ip string) error
}

func (p *fakeProber) Probe(_ context.Context, ip string, port int, path string) error {
	p.mu.Lock()
	p.calls = append(p.calls, net.JoinHostPort(ip, strconv.Itoa(port))+" "+path)
	f := p.err
	p.mu.Unlock()
	if f == nil {
		return nil
	}
	return f(ip)
}

func (p *fakeProber) callList() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.calls...)
}

func TestHealthSpec_Validation(t *testing.T) {
	long := "/" + strings.Repeat("a", 256)
	for _, tc := range []struct {
		name string
		h    HealthSpec
		ok   bool
	}{
		{"valid", HealthSpec{Port: 8080, Path: "/health"}, true},
		{"valid root", HealthSpec{Port: 1, Path: "/"}, true},
		{"port 0", HealthSpec{Port: 0, Path: "/health"}, false},
		{"port 65536", HealthSpec{Port: 65536, Path: "/health"}, false},
		{"negative port", HealthSpec{Port: -1, Path: "/health"}, false},
		{"no leading slash", HealthSpec{Port: 8080, Path: "health"}, false},
		{"empty path", HealthSpec{Port: 8080, Path: ""}, false},
		{"dot dot", HealthSpec{Port: 8080, Path: "/a/../admin"}, false},
		{"absolute URL", HealthSpec{Port: 8080, Path: "http://169.254.169.254/latest"}, false},
		{"scheme relative", HealthSpec{Port: 8080, Path: "//evil.example/x"}, false},
		{"query", HealthSpec{Port: 8080, Path: "/health?x=1"}, false},
		{"fragment", HealthSpec{Port: 8080, Path: "/health#x"}, false},
		{"control char", HealthSpec{Port: 8080, Path: "/health\r\nHost: x"}, false},
		{"too long", HealthSpec{Port: 8080, Path: long}, false},
	} {
		err := tc.h.validate()
		if (err == nil) != tc.ok {
			t.Errorf("%s: validate() = %v, want ok=%v", tc.name, err, tc.ok)
		}
	}
}

// A PUT with a bad health spec is refused before anything is stored.
func TestContainerPut_RefusesBadHealthSpec(t *testing.T) {
	d := newTestDaemon(t)
	d.authEnabled = true
	mux := http.NewServeMux()
	d.registerHandlers(mux)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/api/v1/containers/web",
		strings.NewReader(`{"image":"steel-echo-v1","health":{"port":8080,"path":"http://10.0.0.1/"}}`)))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("PUT with an absolute-URL health path: %d, want 400", w.Code)
	}
	if _, ok := d.stateManager.desired["web"]; ok {
		t.Error("refused spec was stored")
	}
}

// countingLXD counts restarts on top of another client.
type countingLXD struct {
	LXDClient
	restarts atomic.Int32
}

func (c *countingLXD) RestartContainer(ctx context.Context, name string) error {
	c.restarts.Add(1)
	return c.LXDClient.RestartContainer(ctx, name)
}

// healthDaemon: enforce mode, one running managed instance "web" at
// 10.10.20.7 desired with a health spec, and a fake prober.
func healthDaemon(t *testing.T, enforce bool) (*Daemon, *MockLXDClient, *fakeProber) {
	t.Helper()
	d, m := safeDaemon(t, enforce, false)
	d.config.ProbeSubnets = []netip.Prefix{netip.MustParsePrefix("10.10.20.0/24")}
	p := &fakeProber{}
	d.prober = p
	m.containers["web"] = &ContainerState{ID: "web", Status: "running", Health: "unknown", Managed: true, IP: "10.10.20.7"}
	d.stateManager.desired["web"] = &ContainerSpec{ID: "web", Image: "steel-echo-v1", Health: &HealthSpec{Port: 8080, Path: "/health"}}
	return d, m, p
}

// The probe goes to the instance IP LXD reported, at the spec's port and
// path: no field of the desired spec names a host.
func TestReconcile_ProbesTheInstanceIP(t *testing.T) {
	d, _, p := healthDaemon(t, false)
	d.reconcile()
	calls := p.callList()
	if len(calls) != 1 || calls[0] != "10.10.20.7:8080 /health" {
		t.Fatalf("probes %v, want one to 10.10.20.7:8080 /health", calls)
	}
	if h := d.stateManager.actual["web"].Health; h != "healthy" {
		t.Errorf("health %q after a passing probe, want healthy", h)
	}
}

func TestReconcile_ThreeFailedProbesMarkUnhealthyAndPlanRestart(t *testing.T) {
	d, m, p := healthDaemon(t, true)
	p.err = func(string) error { return errors.New("connection refused") }
	c := &countingLXD{LXDClient: m}
	d.lxdClient = c
	restarts := &c.restarts

	for i := 1; i <= 2; i++ {
		d.reconcile()
		if h := d.stateManager.actual["web"].Health; h == "unhealthy" {
			t.Fatalf("unhealthy after %d failed probe(s), want 3", i)
		}
	}
	if restarts.Load() != 0 {
		t.Fatal("restarted before the third failure")
	}
	d.stateManager.mu.Lock()
	_ = d.syncActualStateFromLXD(t.Context())
	targets := d.healthTargets()
	d.probeAll(t.Context(), targets)
	d.recordHealth(targets)
	h := d.stateManager.actual["web"].Health
	actions := d.planReconcile()
	d.stateManager.mu.Unlock()
	if h != "unhealthy" {
		t.Fatalf("health %q after 3 failed probes, want unhealthy", h)
	}
	if len(actions) != 1 || actions[0].Action != "restart" || actions[0].ContainerID != "web" {
		t.Fatalf("plan %+v, want one restart of web", actions)
	}

	// One success makes it healthy again.
	p.mu.Lock()
	p.err = nil
	p.mu.Unlock()
	d.reconcile()
	if h := d.stateManager.actual["web"].Health; h != "healthy" {
		t.Errorf("health %q after a passing probe, want healthy", h)
	}
}

// Observe mode probes and reports, but the restart stays planned.
func TestReconcile_UnhealthyInObserveModeIsOnlyPlanned(t *testing.T) {
	d, m, p := healthDaemon(t, false)
	p.err = func(string) error { return errors.New("500") }
	c := &countingLXD{LXDClient: m}
	d.lxdClient = c
	restarts := &c.restarts
	for range 4 {
		d.reconcile()
	}
	if restarts.Load() != 0 {
		t.Error("observe mode restarted an unhealthy instance")
	}
}

// Without a health spec Cuirass does not probe and does not invent health.
func TestReconcile_NoHealthSpecStaysUnknown(t *testing.T) {
	f := newFakeLXD()
	f.instances["web"] = instance("web", "Running", map[string]string{ManagedLabel: "true"})
	d := newTestDaemon(t)
	d.lxdClient = unixLXD(t, f, "")
	p := &fakeProber{}
	d.prober = p
	d.stateManager.desired["web"] = &ContainerSpec{ID: "web", Image: "x"}
	d.reconcile()
	if len(p.callList()) != 0 {
		t.Errorf("probed %v with no health spec", p.callList())
	}
	if h := d.stateManager.actual["web"].Health; h != "unknown" {
		t.Errorf("health %q, want unknown", h)
	}
}

// An instance whose reported address is loopback, link-local, unspecified
// or multicast is not probed (a container picks its own addresses; this
// keeps the probe off the host's own services): the check fails instead.
func TestReconcile_RefusesToProbeNonInstanceAddresses(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "::1", "169.254.169.254", "fe80::1", "0.0.0.0", "224.0.0.1", "not-an-ip"} {
		d, m, p := healthDaemon(t, false)
		m.containers["web"].IP = ip
		for range 3 {
			d.reconcile()
		}
		if calls := p.callList(); len(calls) != 0 {
			t.Errorf("ip %s: probed %v", ip, calls)
		}
		if h := d.stateManager.actual["web"].Health; h != "unhealthy" {
			t.Errorf("ip %s: health %q after 3 refusals, want unhealthy", ip, h)
		}
	}
}

// S-CLEAN-SLATE M-039: an instance-reported address outside the probe
// subnets (CUIRASS_PROBE_SUBNETS; the fixture is west's lxdbr0,
// 10.10.20.0/24) is never probed and counts as a failed check.
func TestReconcile_ProbesOnlyInsideTheProbeSubnets(t *testing.T) {
	for _, ip := range []string{"192.168.13.1", "10.10.21.7", "10.10.10.7", "fd00::7"} {
		d, m, p := healthDaemon(t, false)
		m.containers["web"].IP = ip
		for range 3 {
			d.reconcile()
		}
		if calls := p.callList(); len(calls) != 0 {
			t.Errorf("ip %s: probed %v", ip, calls)
		}
		if h := d.stateManager.actual["web"].Health; h != "unhealthy" {
			t.Errorf("ip %s: health %q after 3 refusals, want unhealthy", ip, h)
		}
	}
}

// Unset, the probe subnets default to scripts/setup-host.sh's lxdbr0; a bad
// list stops Cuirass at startup rather than probing without a limit.
func TestLoadConfig_ProbeSubnets(t *testing.T) {
	t.Setenv("CUIRASS_PROBE_SUBNETS", "")
	if got := loadConfig("").ProbeSubnets; len(got) != 1 || got[0].String() != "10.10.10.0/24" {
		t.Errorf("default probe subnets %v, want [10.10.10.0/24]", got)
	}
	t.Setenv("CUIRASS_PROBE_SUBNETS", "10.10.20.0/24, fd42:474b:622d:259d::/64")
	if got := loadConfig("").ProbeSubnets; len(got) != 2 || got[0].String() != "10.10.20.0/24" {
		t.Errorf("probe subnets %v, want [10.10.20.0/24 fd42:474b:622d:259d::/64]", got)
	}
	for _, bad := range []string{"0.0.0.0/0", "10.0.0.0/8", "lxdbr0"} {
		if _, err := probeSubnetsFromEnv(bad); err == nil {
			t.Errorf("CUIRASS_PROBE_SUBNETS=%q accepted", bad)
		}
	}
}

// A sync that runs out of time stops probing and counts nothing against the
// instances it did not reach: with many health specs the 30 s reconcile
// deadline would otherwise mark the tail unhealthy and restart it.
func TestReconcile_ExpiredSyncCountsNoFailures(t *testing.T) {
	d, _, p := healthDaemon(t, true)
	p.err = func(string) error { return context.DeadlineExceeded }
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	d.stateManager.mu.Lock()
	if err := d.syncActualStateFromLXD(context.Background()); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		targets := d.healthTargets()
		if len(targets) != 1 {
			t.Fatalf("%d probes to make, want 1", len(targets))
		}
		d.probeAll(ctx, targets)
		d.recordHealth(targets)
	}
	rec := d.health["web"]
	d.stateManager.mu.Unlock()
	if rec != nil && rec.fails != 0 {
		t.Errorf("%d failures counted from an expired sync, want 0", rec.fails)
	}
	if len(p.callList()) != 0 {
		t.Errorf("probed %v after the sync's deadline", p.callList())
	}
}

// The real prober: 2xx is healthy; a redirect is not followed; anything
// else, or no answer within the timeout, fails; HTTP_PROXY is ignored.
func TestHTTPProber(t *testing.T) {
	var otherHit atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { otherHit.Store(true) }))
	t.Cleanup(other.Close)
	mux := http.NewServeMux()
	mux.HandleFunc("/ok", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })
	mux.HandleFunc("/big", func(w http.ResponseWriter, r *http.Request) {
		chunk := make([]byte, 64<<10)
		for i := 0; i < 160; i++ { // 10 MiB
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	})
	mux.HandleFunc("/redirect", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL+"/x", http.StatusFound) })
	mux.HandleFunc("/500", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) })
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	host, portStr, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	port, _ := strconv.Atoi(portStr)

	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("http_proxy", "http://127.0.0.1:1")
	p := newHTTPProber(300 * time.Millisecond)
	ctx := context.Background()

	if err := p.Probe(ctx, host, port, "/ok"); err != nil {
		t.Errorf("/ok: %v (HTTP_PROXY must not be used)", err)
	}
	if err := p.Probe(ctx, host, port, "/big"); err != nil {
		t.Errorf("/big: %v (the body is discarded after 4 KiB, not read to the end)", err)
	}
	if err := p.Probe(ctx, host, port, "/redirect"); err == nil || otherHit.Load() {
		t.Errorf("/redirect: err=%v, other server hit=%v; want failure and no follow", err, otherHit.Load())
	}
	if err := p.Probe(ctx, host, port, "/500"); err == nil {
		t.Error("/500 counted as healthy")
	}
	start := time.Now()
	if err := p.Probe(ctx, host, port, "/slow"); err == nil {
		t.Error("/slow counted as healthy")
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("/slow took %v, want the timeout", took)
	}
}

// A stopped instance has no verdict: the gauge used to go on saying what the
// last probe before the stop had found.
func TestReconcile_AStoppedInstanceHasNoVerdict(t *testing.T) {
	d, m, _ := healthDaemon(t, false)
	d.reconcile()
	if body := scrape(t, d); !strings.Contains(body, `cuirass_container_health{id="web"} 1`) {
		t.Fatalf("a running instance that answers is not 1:\n%s", body)
	}
	m.containers["web"].Status = "stopped"
	d.reconcile()
	if body := scrape(t, d); !strings.Contains(body, `cuirass_container_health{id="web"} -1`) {
		t.Errorf("a stopped instance is not -1:\n%s", body)
	}
}

// While a probe waits for its instance, the API answers and the desired state
// can be written: the probes used to run under the state lock.
func TestReconcile_ProbesHoldNoLock(t *testing.T) {
	d, _, p := healthDaemon(t, false)
	began, answer := make(chan struct{}), make(chan struct{})
	p.err = func(string) error {
		close(began)
		<-answer
		return nil
	}
	reconciled := make(chan struct{})
	go func() { d.reconcile(); close(reconciled) }()
	<-began
	read := make(chan struct{})
	go func() {
		w := httptest.NewRecorder()
		d.handleMetrics(w, httptest.NewRequest(http.MethodGet, "/metrics", http.NoBody))
		d.stateManager.mu.Lock()
		d.stateManager.desired["other"] = &ContainerSpec{ID: "other", Image: "x"}
		d.stateManager.mu.Unlock()
		close(read)
	}()
	select {
	case <-read:
	case <-time.After(5 * time.Second):
		t.Error("a read and a write waited for the probe")
	}
	close(answer)
	<-reconciled
	d.stateManager.mu.RLock()
	defer d.stateManager.mu.RUnlock()
	if h := d.stateManager.actual["web"].Health; h != "healthy" {
		t.Errorf("health %q after the answer, want healthy", h)
	}
}

// The third failure in a row restarts an instance, unless the instance is no
// longer the one that was asked.
func TestReconcile_DropsTheResultOfAChangedInstance(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(d *Daemon, m *MockLXDClient)
		drop   bool
	}{
		{"nothing changed", func(*Daemon, *MockLXDClient) {}, false},
		{"restarted", func(_ *Daemon, m *MockLXDClient) { _ = m.RestartContainer(context.Background(), "web") }, true},
		{"another address", func(_ *Daemon, m *MockLXDClient) {
			m.mu.Lock()
			m.containers["web"].IP = "10.10.20.8"
			m.mu.Unlock()
		}, true},
		{"another check", func(d *Daemon, _ *MockLXDClient) {
			d.stateManager.mu.Lock()
			d.stateManager.desired["web"] = &ContainerSpec{ID: "web", Image: "steel-echo-v1", Health: &HealthSpec{Port: 8081, Path: "/health"}}
			d.stateManager.mu.Unlock()
		}, true},
		{"no longer desired", func(d *Daemon, _ *MockLXDClient) {
			d.stateManager.mu.Lock()
			delete(d.stateManager.desired, "web")
			d.stateManager.mu.Unlock()
		}, true},
		{"gone", func(_ *Daemon, m *MockLXDClient) {
			m.mu.Lock()
			delete(m.containers, "web")
			m.mu.Unlock()
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, m, p := healthDaemon(t, true)
			c := &countingLXD{LXDClient: m}
			d.lxdClient = c
			probes := 0
			p.err = func(string) error {
				if probes++; probes == 3 {
					tc.change(d, m)
				}
				return errors.New("connection refused")
			}
			for range 3 {
				d.reconcile()
			}
			want := int32(1)
			if tc.drop {
				want = 0
			}
			if got := c.restarts.Load(); got != want {
				t.Errorf("%d restarts, want %d", got, want)
			}
			if rec := d.health["web"]; tc.drop && rec != nil && rec.fails != 0 {
				t.Errorf("%d failures kept, want a fresh start", rec.fails)
			}
		})
	}
}

// LXD says which process an instance is; without it a restart that keeps the
// address could not be told.
func TestLXDInstance_CarriesItsPid(t *testing.T) {
	var in lxdInstance
	if err := json.Unmarshal([]byte(`{"name":"web","status":"Running","state":{"pid":7281}}`), &in); err != nil {
		t.Fatal(err)
	}
	if got := in.toState().pid; got != 7281 {
		t.Errorf("pid %d, want 7281", got)
	}
}

// Instances that do not answer are probed side by side: twelve at 100 ms each
// need two rounds of eight, not twelve.
func TestProbeAll_SideBySideAndBounded(t *testing.T) {
	d, _, p := healthDaemon(t, false)
	var now, most atomic.Int32
	p.err = func(string) error {
		n := now.Add(1)
		for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
		}
		time.Sleep(100 * time.Millisecond)
		now.Add(-1)
		return nil
	}
	targets := make([]healthTarget, 12)
	for i := range targets {
		targets[i] = healthTarget{id: strconv.Itoa(i), ip: "10.10.20.7", check: HealthSpec{Port: 80, Path: "/"}}
	}
	d.probeAll(t.Context(), targets)
	if m := most.Load(); m < 2 || m > healthProbesAtOnce {
		t.Errorf("%d probes at once, want 2 to %d", m, healthProbesAtOnce)
	}
	for _, tg := range targets {
		if !tg.done || tg.err != nil {
			t.Errorf("probe %s: done %v, %v", tg.id, tg.done, tg.err)
		}
	}
}

// A probe the sync's deadline cut short is not the instance's failure.
func TestProbeAll_ACutShortProbeIsNoFailure(t *testing.T) {
	d, _, p := healthDaemon(t, false)
	ctx, cancel := context.WithCancel(t.Context())
	p.err = func(string) error { cancel(); return context.Canceled }
	if err := d.syncActualStateFromLXD(t.Context()); err != nil {
		t.Fatal(err)
	}
	targets := d.healthTargets()
	d.probeAll(ctx, targets)
	d.recordHealth(targets)
	if rec := d.health["web"]; len(p.callList()) != 1 || rec != nil && rec.fails != 0 {
		t.Errorf("%d probes, record %+v; want one probe and no failure", len(p.callList()), rec)
	}
}
