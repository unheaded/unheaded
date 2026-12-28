// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

package cuirassdriver

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"unheaded/pkg/deploy/strategy"
)

// front serves f behind h, which may answer a request itself (true).
func front(t *testing.T, f *fakeCuirass, h func(http.ResponseWriter, *http.Request) bool) *Driver {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h == nil || !h(w, r) {
			f.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	d, err := New(Config{URL: srv.URL, APIKey: testKey, PollInterval: time.Millisecond, Timeout: 200 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func wantErr(t *testing.T, what string, err error, part string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), part) {
		t.Errorf("%s: %v, want an error with %q", what, err, part)
	}
}

// The key goes to Cuirass and nowhere it points to.
func TestDriver_DoesNotFollowRedirects(t *testing.T) {
	var hits atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer other.Close()
	f, _ := newFakeCuirass(t)
	d := front(t, f, func(w http.ResponseWriter, r *http.Request) bool {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
		return true
	})
	wantErr(t, "remove", d.remove(context.Background(), "steel-echo-v1-0"), "307")
	if hits.Load() != 0 {
		t.Error("the request went on to another host")
	}
}

func TestDriver_ReconcileIsAskedAgainAfter429(t *testing.T) {
	f, _ := newFakeCuirass(t)
	var asked atomic.Int32
	d := front(t, f, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/api/v1/reconcile" && asked.Add(1) == 1 {
			http.Error(w, "slow down", http.StatusTooManyRequests)
			return true
		}
		return false
	})
	d.reconcileNow(context.Background())
	if asked.Load() != 2 {
		t.Errorf("asked %d times", asked.Load())
	}
}

func TestDriver_InstanceLimits(t *testing.T) {
	f, _ := newFakeCuirass(t)
	d := front(t, f, nil)
	for i := range maxInstancesScanned {
		f.seed(containerSpec{ID: fmt.Sprintf("steel-echo-v2-%d", i), Labels: map[string]string{"svc": "steel-echo", "ver": "v2"}})
	}
	_, err := callbacks(t, d, "v2").OnInstanceCreate(context.Background(), &strategy.InstanceParams{Version: "v2"})
	wantErr(t, "every name taken", err, "no free instance name")
	f.seed(containerSpec{ID: "one-more"})
	_, err = d.Instances(context.Background(), "steel-echo")
	wantErr(t, "one more than is read", err, "more than this driver reads")
}

func TestDriver_CreateSaysWhatItLeftBehind(t *testing.T) {
	f, _ := newFakeCuirass(t)
	f.healthyAfter = -1
	d := front(t, f, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodDelete {
			http.Error(w, "no", http.StatusInternalServerError)
			return true
		}
		return false
	})
	_, err := callbacks(t, d, "v2").OnInstanceCreate(context.Background(), &strategy.InstanceParams{Version: "v2"})
	wantErr(t, "create", err, "removing it again failed")
}

func TestDriver_CreateKeepsItsOwnLabels(t *testing.T) {
	f, _ := newFakeCuirass(t)
	cb := callbacks(t, front(t, f, nil), "v2")
	in, err := cb.OnInstanceCreate(context.Background(), &strategy.InstanceParams{Version: "v2",
		Labels: map[string]string{"svc": "other", "ver": "v9", "version": "v9", "Bad Key": "x", "role": "canary"}})
	if err != nil {
		t.Fatal(err)
	}
	l := f.desired[in.ID].Labels
	if l["svc"] != "steel-echo" || l["ver"] != "v2" || l["version"] != "" || l["Bad Key"] != "" || l["role"] != "canary" {
		t.Errorf("labels %v", l)
	}
	_, err = cb.OnInstanceCreate(context.Background(), &strategy.InstanceParams{ServiceName: "other", Version: "v2"})
	wantErr(t, "another service", err, `create for "other"`)
}

func TestDriver_DeleteEndsWhenTheInstanceIsGone(t *testing.T) {
	f, _ := newFakeCuirass(t)
	seedTwo(f)
	// Someone else was faster: 404 is what was wanted.
	d := front(t, f, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodDelete {
			f.ServeHTTP(httptest.NewRecorder(), r.Clone(r.Context()))
		}
		return false
	})
	if err := callbacks(t, d, "v2").OnInstanceDelete(context.Background(), "steel-echo-v2-0"); err != nil {
		t.Errorf("already gone: %v", err)
	}

	f.seed(containerSpec{ID: "steel-echo-v2-0", Labels: map[string]string{"svc": "steel-echo", "ver": "v2"}})
	f.onTick = func(f *fakeCuirass) {
		f.actual["steel-echo-v2-0"] = &containerState{ID: "steel-echo-v2-0", Status: "running"}
	}
	wantErr(t, "it never goes", callbacks(t, front(t, f, nil), "v2").OnInstanceDelete(context.Background(), "steel-echo-v2-0"), "removed")
}

// A switch is done when Cuirass shows the endpoint on its new holder and off
// the old one.
func TestDriver_ShiftWaitsForBothSides(t *testing.T) {
	for name, tick := range map[string]func(*fakeCuirass){
		"never on the new":  func(f *fakeCuirass) { f.actual["steel-echo-v2-0"].Proxy = nil },
		"never off the old": func(f *fakeCuirass) { f.actual["steel-echo-v1-0"].Proxy = testProxy },
	} {
		f, _ := newFakeCuirass(t)
		seedTwo(f)
		f.onTick = tick
		err := callbacks(t, front(t, f, nil), "v2").OnTrafficShift(context.Background(), &strategy.TrafficShiftParams{NewVersion: "v2", Weight: 100})
		wantErr(t, name, err, "proxy on steel-echo-v2-0")
	}
}

func TestDriver_ShiftNeedsAHealthyInstance(t *testing.T) {
	f, _ := newFakeCuirass(t)
	seedTwo(f)
	f.onTick = func(f *fakeCuirass) { f.actual["steel-echo-v2-0"].Health = "unhealthy" }
	d := front(t, f, nil)
	err := callbacks(t, d, "v2").OnTrafficShift(context.Background(), &strategy.TrafficShiftParams{NewVersion: "v2", Weight: 100})
	wantErr(t, "shift", err, "no healthy steel-echo instance")

	// In a rollback there is nothing to move it to yet: the Updater makes it.
	s := &Shifter{Driver: d, Specs: func(string) (ServiceSpec, error) { return testSpec(), nil }}
	if err := s.Shift(context.Background(), "steel-echo", "v1", "v2", 100); err != nil {
		t.Errorf("rollback shift: %v", err)
	}
	if got := f.proxyHolders(); len(got) != 1 || got[0] != "steel-echo-v1-0" {
		t.Errorf("proxy holders %v", got)
	}
}

func TestDriver_ALostEndpointIsSaid(t *testing.T) {
	f, _ := newFakeCuirass(t)
	seedTwo(f)
	var puts atomic.Int32
	d := front(t, f, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPut && puts.Add(1) > 1 {
			http.Error(w, "no", http.StatusInternalServerError)
			return true
		}
		return false
	})
	err := callbacks(t, d, "v2").OnTrafficShift(context.Background(), &strategy.TrafficShiftParams{NewVersion: "v2", Weight: 100})
	wantErr(t, "shift", err, "no stable endpoint now")
}

// The endpoint goes to a healthy instance first, to the target version next.
func TestDriver_WhoTakesTheEndpoint(t *testing.T) {
	f, _ := newFakeCuirass(t)
	for i, id := range []string{"steel-echo-v1-0", "steel-echo-v1-1", "steel-echo-v2-0", "steel-echo-v2-1"} {
		s := containerSpec{ID: id, Labels: map[string]string{"svc": "steel-echo", "ver": id[11:13]}}
		if i == 0 {
			s.Proxy = testProxy
		}
		f.seed(s)
	}
	f.onTick = func(f *fakeCuirass) { f.actual["steel-echo-v2-0"].Health = "unhealthy" }
	if err := callbacks(t, front(t, f, nil), "v2").OnInstanceDelete(context.Background(), "steel-echo-v1-0"); err != nil {
		t.Fatal(err)
	}
	if got := f.proxyHolders(); len(got) != 1 || got[0] != "steel-echo-v2-1" {
		t.Errorf("proxy holders %v", got)
	}
}

func TestDriver_AnUnmanagedInstanceIsNotHealthy(t *testing.T) {
	f, _ := newFakeCuirass(t)
	seedTwo(f)
	f.onTick = func(f *fakeCuirass) { f.actual["steel-echo-v2-0"].Managed = false }
	if ok, err := callbacks(t, front(t, f, nil), "v2").OnHealthCheck(context.Background(), "steel-echo-v2-0"); ok || err != nil {
		t.Errorf("healthy %v, %v", ok, err)
	}
}

// What Cuirass would refuse at the first create is refused before a recreate
// deletes anything.
func TestCallbacks_RefuseABadSpec(t *testing.T) {
	f, _ := newFakeCuirass(t)
	d := front(t, f, nil)
	for name, c := range map[string]struct {
		change func(*ServiceSpec)
		part   string
	}{
		"port 0":            {func(s *ServiceSpec) { s.Health = &HealthSpec{Path: "/health"} }, "port"},
		"port 65536":        {func(s *ServiceSpec) { s.Health = &HealthSpec{Port: 65536, Path: "/health"} }, "port"},
		"relative path":     {func(s *ServiceSpec) { s.Health = &HealthSpec{Port: 80, Path: "health"} }, "path"},
		"udp proxy":         {func(s *ServiceSpec) { s.Proxy = &ProxySpec{Listen: "udp:127.0.0.1:1", Connect: "tcp:127.0.0.1:1"} }, "proxy"},
		"unix proxy target": {func(s *ServiceSpec) { s.Proxy = &ProxySpec{Listen: "tcp:127.0.0.1:1", Connect: "unix:/x"} }, "proxy"},
		"the driver's":      {func(s *ServiceSpec) { s.Labels = map[string]string{"ver": "v1"} }, "is the driver's"},
		"label key":         {func(s *ServiceSpec) { s.Labels = map[string]string{"Bad Key": "x"} }, "not allowed"},
		"label value":       {func(s *ServiceSpec) { s.Labels = map[string]string{"a": "x y"} }, "not allowed"},
	} {
		s := testSpec()
		c.change(&s)
		_, err := d.Callbacks(s, "d", "v2")
		wantErr(t, name, err, c.part)
	}
}

func TestUpdater_NeedsAReplica(t *testing.T) {
	f, _ := newFakeCuirass(t)
	seedTwo(f)
	u := &Updater{Driver: front(t, f, nil), Specs: func(string) (ServiceSpec, error) { return testSpec(), nil }}
	wantErr(t, "rollback to nothing", u.Update(context.Background(), "steel-echo", "v1", "", 0), "0 replicas")
	if ids := f.desiredIDs(); len(ids) != 2 {
		t.Errorf("desired %v", ids)
	}
}
