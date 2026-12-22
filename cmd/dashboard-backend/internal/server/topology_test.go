// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"unheaded/cmd/dashboard-backend/internal/logsource"
	"unheaded/cmd/dashboard-backend/internal/names"
	"unheaded/pkg/discovery"
)

// placer is a log store for the topology: it knows which unit logged where,
// and what it was asked.
type placer struct {
	oneLine
	rows  []logsource.Placement
	err   error
	calls atomic.Int32
	since time.Time
	limit int
}

func (p *placer) Placements(_ context.Context, since time.Time, limit int) ([]logsource.Placement, error) {
	p.calls.Add(1)
	p.since, p.limit = since, limit
	if p.err != nil {
		return nil, p.err
	}
	return p.rows[:min(limit, len(p.rows))], nil
}

// announced is the Names of a server with a discovery view.
type announced struct {
	fakeNames
	entries []discovery.ServiceEntry
	off     bool
}

func (a *announced) Announced() ([]discovery.ServiceEntry, bool) {
	if a.off {
		return nil, false
	}
	return a.entries, true
}

type topologyBody struct {
	GeneratedAt   time.Time `json:"generated_at"`
	WindowSeconds int       `json:"window_seconds"`
	Hosts         []struct {
		Name    string   `json:"name"`
		Addrs   []string `json:"addrs"`
		Sources []string `json:"sources"`
	} `json:"hosts"`
	Services []struct {
		Name    string   `json:"name"`
		Sources []string `json:"sources"`
	} `json:"services"`
	Links []struct {
		Service  string    `json:"service"`
		Host     string    `json:"host"`
		Source   string    `json:"source"`
		Unit     string    `json:"unit"`
		Lines    uint64    `json:"lines"`
		Address  string    `json:"address"`
		Port     int       `json:"port"`
		Health   string    `json:"health"`
		LastSeen time.Time `json:"last_seen"`
	} `json:"links"`
	Sources map[string]struct {
		State  string `json:"state"`
		Detail string `json:"detail"`
	} `json:"sources"`
	Wotan     string `json:"wotan"`
	Truncated bool   `json:"truncated"`
}

func getTopology(t *testing.T, s *Server) (topologyBody, string) {
	t.Helper()
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, topologyPath, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET %s = %d %s", topologyPath, w.Code, w.Body)
	}
	var body topologyBody
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("%v: %s", err, w.Body)
	}
	return body, w.Body.String()
}

func twoHosts() []names.Host {
	return []names.Host{
		{Name: "west", Addrs: []netip.Addr{netip.MustParseAddr("192.168.13.2"), netip.MustParseAddr("172.28.1.1")}},
		{Name: "east", Addrs: []netip.Addr{netip.MustParseAddr("192.168.13.1")}},
	}
}

var topoSeen = time.Date(2026, 12, 22, 20, 0, 0, 0, time.UTC)

func topologyServer(t *testing.T, mod func(*Config)) *Server {
	t.Helper()
	cfg := DefaultConfig()
	cfg.WotanAddr = "localhost:19999"
	if mod != nil {
		mod(cfg)
	}
	s, err := NewServer(cfg, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// The topology is for whoever may read the log store it is drawn from
// (ADR-164 G4): an admin or an operator, with a login.
func TestWhoMayReadTheTopology(t *testing.T) {
	p := &placer{rows: []logsource.Placement{{Host: "west", Unit: "unheaded-wotan", Lines: 3, Last: topoSeen}}}
	e := newBFFEnv(t, func(c *Config) { c.LogSource, c.Hosts = p, twoHosts() })
	people := map[string]*http.Cookie{}
	for _, role := range []string{"admin", "operator", "observer", "viewer"} {
		people[role] = e.login(t, role, role)
	}
	for _, target := range []string{topologyPath, topologyPath + "/", topologyPath + "?x=1", "/api/v1/../v1/topology", "//api/v1/topology", "/api/v1/%74opology"} {
		for role, may := range map[string]bool{"admin": true, "operator": true, "observer": false, "viewer": false} {
			rec := e.do(http.MethodGet, target, "", nil, people[role])
			if !may && (rec.Code < 300 || strings.Contains(rec.Body.String(), "wotan")) {
				t.Errorf("%s at %s: %d %s", role, target, rec.Code, rec.Body)
			}
			if may && rec.Code == http.StatusForbidden {
				t.Errorf("%s at %s: refused", role, target)
			}
		}
		if rec := e.do(http.MethodGet, target, "", nil); rec.Code < 300 || strings.Contains(rec.Body.String(), "west") {
			t.Errorf("nobody at %s: %d %s", target, rec.Code, rec.Body)
		}
	}
	if rec := e.do(http.MethodGet, topologyPath, "", nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("nobody: %d, want 401", rec.Code)
	}
	for _, role := range []string{"observer", "viewer"} {
		if rec := e.do(http.MethodGet, topologyPath, "", nil, people[role]); rec.Code != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", role, rec.Code)
		}
	}
	svc := map[string]string{"Authorization": e.f.Bearer("unheaded-cli", "dashboard-backend")}
	if rec := e.do(http.MethodGet, topologyPath, "", svc); rec.Code != http.StatusForbidden {
		t.Errorf("a service token: %d, want 403", rec.Code)
	}
	for _, role := range []string{"admin", "operator"} {
		rec := e.do(http.MethodGet, topologyPath, "", nil, people[role])
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"service":"wotan"`) {
			t.Errorf("%s: %d %s", role, rec.Code, rec.Body)
		}
	}
	// Read-only: no method writes.
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		if rec := e.do(m, topologyPath, "{}", xrw, people["admin"]); rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s as admin: %d, want 405", m, rec.Code)
		}
	}
}

func TestTopologyShape(t *testing.T) {
	p := &placer{rows: []logsource.Placement{
		{Host: "east", Unit: "unheaded-dashboard.service", Lines: 7, Last: topoSeen},
		{Host: "north", Unit: "sshd", Lines: 1, Last: topoSeen},
		{Host: "west", Unit: "unheaded-wotan", Lines: 120, Last: topoSeen},
		{Host: "west", Unit: "unheaded-wotan.service", Lines: 2, Last: topoSeen.Add(-time.Minute)},
	}}
	an := &announced{entries: []discovery.ServiceEntry{
		{Name: "wotan", Address: "192.168.13.2", Port: 18000, Health: "healthy", LastSeen: topoSeen},
		{Name: "kanban-app", Address: "172.28.1.9", Port: 20001, Health: "healthy", LastSeen: topoSeen},
	}}
	s := topologyServer(t, func(c *Config) { c.LogSource, c.Names, c.Hosts = p, an, twoHosts() })
	at := topoSeen.Add(time.Minute)
	s.topology.now = func() time.Time { return at }
	body, raw := getTopology(t, s)

	if !body.GeneratedAt.Equal(at) || body.WindowSeconds != 900 || body.Truncated || body.Wotan != "" {
		t.Errorf("head: %+v", body)
	}
	if !p.since.Equal(at.Add(-15*time.Minute)) || p.limit != 501 {
		t.Errorf("the log store was asked since %s for %d rows; want the window and the maximum and one", p.since, p.limit)
	}
	if body.Sources["logs"].State != "ok" || body.Sources["discovery"].State != "ok" || len(body.Sources) != 2 {
		t.Errorf("sources: %+v", body.Sources)
	}
	hosts := map[string]string{}
	for _, h := range body.Hosts {
		hosts[h.Name] = strings.Join(h.Addrs, ",") + " " + strings.Join(h.Sources, ",")
	}
	if len(body.Hosts) != 3 || hosts["west"] != "192.168.13.2,172.28.1.1 configured,logs" || hosts["east"] != "192.168.13.1 configured,logs" || hosts["north"] != " logs" {
		t.Errorf("hosts: %v", hosts)
	}
	if body.Hosts[0].Name != "east" || body.Hosts[2].Name != "west" {
		t.Errorf("hosts are not in order: %+v", body.Hosts)
	}
	services := map[string]string{}
	var order []string
	for _, sv := range body.Services {
		services[sv.Name] = strings.Join(sv.Sources, ",")
		order = append(order, sv.Name)
	}
	if strings.Join(order, " ") != "dashboard kanban-app sshd wotan" || services["wotan"] != "discovery,logs" || services["kanban-app"] != "discovery" || services["dashboard"] != "logs" {
		t.Errorf("services: %v %v", order, services)
	}
	var links []string
	for _, l := range body.Links {
		links = append(links, fmt.Sprintf("%s@%s/%s unit=%s lines=%d addr=%s:%d %s", l.Service, l.Host, l.Source, l.Unit, l.Lines, l.Address, l.Port, l.Health))
		if l.LastSeen.IsZero() {
			t.Errorf("a link without a time: %+v", l)
		}
	}
	want := []string{
		"dashboard@east/logs unit=unheaded-dashboard.service lines=7 addr=:0 ",
		"kanban-app@/discovery unit= lines=0 addr=172.28.1.9:20001 healthy",
		"sshd@north/logs unit=sshd lines=1 addr=:0 ",
		"wotan@west/discovery unit= lines=0 addr=192.168.13.2:18000 healthy",
		"wotan@west/logs unit=unheaded-wotan lines=120 addr=:0 ",
		"wotan@west/logs unit=unheaded-wotan.service lines=2 addr=:0 ",
	}
	if strings.Join(links, "\n") != strings.Join(want, "\n") {
		t.Errorf("links:\n%s\nwant:\n%s", strings.Join(links, "\n"), strings.Join(want, "\n"))
	}
	// A link from the log store has no address fields, one from an
	// announcement no unit: absent, not zero.
	if strings.Contains(raw, `"port":0`) || strings.Contains(raw, `"unit":""`) || strings.Contains(raw, `"lines":0`) {
		t.Errorf("zero fields in the answer: %s", raw)
	}
}

// With nothing configured the answer is empty lists and the reason for each
// source, never null and never an error.
func TestTopologyEmptyState(t *testing.T) {
	s := topologyServer(t, nil)
	body, raw := getTopology(t, s)
	if body.Hosts == nil || body.Services == nil || body.Links == nil || len(body.Hosts)+len(body.Services)+len(body.Links) != 0 {
		t.Errorf("not three empty lists: %s", raw)
	}
	if strings.Contains(raw, "null") {
		t.Errorf("null in the answer: %s", raw)
	}
	if l := body.Sources["logs"]; l.State != "not configured" || !strings.Contains(l.Detail, logsource.EnvURL) {
		t.Errorf("logs: %+v", l)
	}
	if d := body.Sources["discovery"]; d.State != "off" || !strings.Contains(d.Detail, "DASHBOARD_NAMES_NETWORKS") {
		t.Errorf("discovery: %+v", d)
	}
	// A discovery view that is switched off, and a log store that cannot
	// place units, say so too.
	s = topologyServer(t, func(c *Config) { c.Names, c.LogSource = &announced{off: true}, oneLine{} })
	body, _ = getTopology(t, s)
	if body.Sources["discovery"].State != "off" || body.Sources["logs"].State != "unsupported" {
		t.Errorf("sources: %+v", body.Sources)
	}
	// The hosts the dashboard is told of are known without any source.
	s = topologyServer(t, func(c *Config) { c.Hosts = twoHosts() })
	body, _ = getTopology(t, s)
	if len(body.Hosts) != 2 || strings.Join(body.Hosts[0].Sources, ",") != "configured" {
		t.Errorf("hosts: %+v", body.Hosts)
	}
}

// A host that says it has no bus (item 1): discovery is absent by
// configuration, even with a view at hand; the log store's part stands.
func TestTopologyOnAHostWithoutABus(t *testing.T) {
	p := &placer{rows: []logsource.Placement{{Host: "east", Unit: "unheaded-dashboard.service", Lines: 7, Last: topoSeen}}}
	an := &announced{entries: []discovery.ServiceEntry{{Name: "wotan", Address: "192.168.13.2", Port: 18000, Health: "healthy", LastSeen: topoSeen}}}
	cfg := absentConfig()
	cfg.LogSource, cfg.Names, cfg.Hosts = p, an, twoHosts()
	s, err := NewServer(cfg, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	body, _ := getTopology(t, s)
	if body.Wotan != "absent" {
		t.Errorf("wotan = %q, want absent", body.Wotan)
	}
	if d := body.Sources["discovery"]; d.State != "absent" || !strings.Contains(d.Detail, EnvWotan) {
		t.Errorf("discovery: %+v", d)
	}
	if body.Sources["logs"].State != "ok" || len(body.Links) != 1 || body.Links[0].Source != "logs" || len(body.Services) != 1 || body.Services[0].Name != "dashboard" {
		t.Errorf("the log store's part: %+v", body)
	}
}

func TestTopologyWhenTheLogStoreDoesNotAnswer(t *testing.T) {
	p := &placer{err: fmt.Errorf("%w: status 500, code 396 secret-text", logsource.ErrUnavailable)}
	an := &announced{entries: []discovery.ServiceEntry{{Name: "wotan", Address: "192.168.13.2", Port: 18000, Health: "healthy", LastSeen: topoSeen}}}
	s := topologyServer(t, func(c *Config) { c.LogSource, c.Names, c.Hosts = p, an, twoHosts() })
	body, raw := getTopology(t, s)
	if l := body.Sources["logs"]; l.State != "unavailable" {
		t.Errorf("logs: %+v", l)
	}
	if strings.Contains(raw, "secret-text") || strings.Contains(raw, "396") {
		t.Errorf("the store's error reached the caller: %s", raw)
	}
	if len(body.Links) != 1 || body.Links[0].Source != "discovery" || body.Links[0].Host != "west" {
		t.Errorf("the announcements' part: %+v", body.Links)
	}
}

// The answer is bounded whatever the sources hold, and what a journal field
// or an announcement carries is cut and cleaned.
func TestTopologyIsBounded(t *testing.T) {
	t.Setenv(EnvTopologyMax, "3")
	p := &placer{}
	for i := range 10 {
		p.rows = append(p.rows, logsource.Placement{Host: "west", Unit: fmt.Sprintf("unit-%02d", i), Lines: 1, Last: topoSeen})
	}
	an := &announced{}
	for i := range 10 {
		an.entries = append(an.entries, discovery.ServiceEntry{Name: fmt.Sprintf("svc-%02d", 9-i), Address: "172.28.1.9", Port: 1000 + i, LastSeen: topoSeen})
	}
	s := topologyServer(t, func(c *Config) { c.LogSource, c.Names = p, an })
	body, _ := getTopology(t, s)
	if p.limit != 4 || !body.Truncated || len(body.Links) != 6 || len(body.Services) != 6 {
		t.Errorf("asked for %d rows; truncated %v, %d links, %d services; want 4, true, 6, 6", p.limit, body.Truncated, len(body.Links), len(body.Services))
	}
	for _, l := range body.Links {
		if l.Source == "discovery" && l.Service > "svc-02" {
			t.Errorf("the announcements kept are not the first by name: %s", l.Service)
		}
	}

	t.Setenv(EnvTopologyMax, "")
	long := strings.Repeat("u", 400)
	p = &placer{rows: []logsource.Placement{
		{Host: "we\x00st\x1b[31m", Unit: long, Lines: 1, Last: topoSeen},
		{Host: "west", Unit: "\x07\x08", Lines: 1, Last: topoSeen},
		{Host: "\xff\xfe", Unit: "bad-utf8", Lines: 1, Last: topoSeen},
	}}
	an = &announced{entries: []discovery.ServiceEntry{
		{Name: "no-address", Address: "evil.example", Port: 1, LastSeen: topoSeen},
		{Name: "bad-port", Address: "172.28.1.9", Port: 70000, LastSeen: topoSeen},
		{Name: "ok", Address: "172.28.1.9", Port: 20001, Health: strings.Repeat("h", 400), LastSeen: topoSeen},
	}}
	s = topologyServer(t, func(c *Config) { c.LogSource, c.Names = p, an })
	body, raw := getTopology(t, s)
	if len(body.Links) != 2 {
		t.Fatalf("links: %s", raw)
	}
	for _, l := range body.Links {
		switch l.Source {
		case "logs":
			if l.Host != "west[31m" || len(l.Unit) != topologyLabelMax || len(l.Service) != topologyLabelMax {
				t.Errorf("a log row was not cleaned and cut: host %q, unit %d bytes", l.Host, len(l.Unit))
			}
		case "discovery":
			if l.Service != "ok" || len(l.Health) != topologyLabelMax {
				t.Errorf("an announcement was not checked: %+v", l)
			}
		}
	}
	if strings.ContainsAny(raw, "\x00\x1b\x07") || strings.Contains(raw, `\u0000`) || strings.Contains(raw, `\u001b`) {
		t.Errorf("control characters in the answer: %q", raw)
	}
}

// No login, however often it asks, makes the log store work more than once
// in a cache period; an answer that failed is kept as long.
func TestTopologyAsksTheLogStoreOncePerCachePeriod(t *testing.T) {
	p := &placer{rows: []logsource.Placement{{Host: "west", Unit: "a", Lines: 1, Last: topoSeen}}}
	s := topologyServer(t, func(c *Config) { c.LogSource = p })
	at := topoSeen
	s.topology.now = func() time.Time { return at }
	for range 50 {
		getTopology(t, s)
	}
	if n := p.calls.Load(); n != 1 {
		t.Fatalf("the log store was asked %d times for 50 reads, want 1", n)
	}
	at = at.Add(14 * time.Second)
	getTopology(t, s)
	if n := p.calls.Load(); n != 1 {
		t.Fatalf("asked again after 14 s of a 15 s cache (%d)", n)
	}
	at = at.Add(2 * time.Second)
	p.err = logsource.ErrUnavailable
	if body, _ := getTopology(t, s); p.calls.Load() != 2 || body.Sources["logs"].State != "unavailable" {
		t.Fatalf("after the cache ended: %d calls, %+v", p.calls.Load(), body.Sources)
	}
	for range 20 {
		getTopology(t, s)
	}
	if n := p.calls.Load(); n != 2 {
		t.Fatalf("a store that is down was asked %d times, want 2", n)
	}
}

func TestTopologyAnswersAGetOnly(t *testing.T) {
	s := topologyServer(t, nil)
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		w := httptest.NewRecorder()
		s.mux.ServeHTTP(w, httptest.NewRequest(m, topologyPath, nil))
		if w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s = %d, want 405", m, w.Code)
		}
	}
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, topologyPath, nil))
	if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q", cc)
	}
}

func TestTopologySettingsFromEnv(t *testing.T) {
	set, err := topologySettingsFromEnv()
	if err != nil || set.Window != 15*time.Minute || set.Max != 500 || set.Cache != 15*time.Second {
		t.Fatalf("defaults: %+v %v", set, err)
	}
	t.Setenv(EnvTopologyWindow, "1h")
	t.Setenv(EnvTopologyMax, "999")
	t.Setenv(EnvTopologyCache, "1m")
	if set, err = topologySettingsFromEnv(); err != nil || set.Window != time.Hour || set.Max != 999 || set.Cache != time.Minute {
		t.Fatalf("set: %+v %v", set, err)
	}
	p := &placer{}
	s := topologyServer(t, func(c *Config) { c.LogSource = p })
	if body, _ := getTopology(t, s); body.WindowSeconds != 3600 || p.limit != 1000 {
		t.Errorf("the settings did not reach the server: window %d, limit %d", body.WindowSeconds, p.limit)
	}
	for key, bad := range map[string][]string{
		EnvTopologyWindow: {"0", "10s", "25h", "soon", "-1m"},
		EnvTopologyMax:    {"0", "-1", "1000", "many", "1.5"},
		EnvTopologyCache:  {"0", "500ms", "11m", "x"},
	} {
		for _, v := range bad {
			t.Setenv(EnvTopologyWindow, "")
			t.Setenv(EnvTopologyMax, "")
			t.Setenv(EnvTopologyCache, "")
			t.Setenv(key, v)
			if _, err := topologySettingsFromEnv(); err == nil || !strings.Contains(err.Error(), key) {
				t.Errorf("%s=%q: %v, want a refusal naming the key", key, v, err)
			}
			cfg := DefaultConfig()
			cfg.WotanAddr = "localhost:19999"
			if _, err := NewServer(cfg, testLogger()); err == nil {
				t.Errorf("%s=%q: the server started", key, v)
			}
		}
	}
}
