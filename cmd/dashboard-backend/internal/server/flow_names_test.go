// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package server

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"testing"
	"time"

	ebpfPkg "unheaded/cmd/dashboard-backend/internal/ebpf"
	"unheaded/cmd/dashboard-backend/internal/names"
)

type fakeNames struct {
	asked    []string
	deadline time.Duration
}

func (f *fakeNames) Names(ctx context.Context, addrs []string) map[string]names.Name {
	if d, ok := ctx.Deadline(); ok {
		f.deadline = time.Until(d)
	}
	out := map[string]names.Name{}
	for _, a := range addrs {
		out[a] = names.Unknown
	}
	f.asked = slices.Sorted(maps.Keys(out))
	if _, ok := out["192.168.13.1"]; ok {
		out["192.168.13.1"] = names.Name{Name: "east", Kind: names.KindHost, Source: "hosts"}
	}
	return out
}

// GET /api/v1/flows names the endpoints it lists, and nothing else (ADR-161).
func TestFlowsAreNamed(t *testing.T) {
	ing := ebpfPkg.NewIngestor(ebpfPkg.DefaultIngestorConfig(), nil, nil)
	for _, k := range []ebpfPkg.FlowKey{
		{SrcAddr: "192.168.13.1", DstAddr: "172.28.1.5", SrcPort: 45678, DstPort: 18001, Protocol: 6},
		{SrcAddr: "172.28.1.5", DstAddr: "192.168.13.1", SrcPort: 18001, DstPort: 45678, Protocol: 6},
	} {
		ing.FlowGraph().IngestFlow(&ebpfPkg.FlowEvent{FlowKey: k, EventType: ebpfPkg.FlowNew, TimestampNs: uint64(time.Now().UnixNano())})
	}
	f := &fakeNames{}
	s := newTestServer(t)
	s.ebpfIngestor, s.config.Names = ing, f
	var body struct {
		Flows []ebpfPkg.ActiveFlow  `json:"active_flows"`
		Names map[string]names.Name `json:"names"`
		Ports map[string]string     `json:"port_names"`
	}
	get := func() {
		t.Helper()
		rec := httptest.NewRecorder()
		s.handleFlows(rec, httptest.NewRequest(http.MethodGet, "/api/v1/flows", nil))
		body.Names, body.Ports = nil, nil
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != 200 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	}
	get()
	if len(body.Flows) != 2 || len(body.Names) != 2 || body.Names["192.168.13.1"].Name != "east" || body.Names["172.28.1.5"] != names.Unknown {
		t.Errorf("%+v", body)
	}
	if !maps.Equal(body.Ports, map[string]string{"18001": "wotan-grpc"}) {
		t.Errorf("ports: %v", body.Ports)
	}
	if !slices.Equal(f.asked, []string{"172.28.1.5", "192.168.13.1"}) || f.deadline <= 0 || f.deadline > nameWait {
		t.Errorf("asked %v with %v to answer", f.asked, f.deadline)
	}
	s.config.Names = nil
	if get(); body.Names == nil || len(body.Names) != 0 || len(body.Flows) != 2 {
		t.Errorf("without a resolver: %+v", body)
	}
	s.ebpfIngestor = nil
	rec := httptest.NewRecorder()
	if s.handleFlows(rec, httptest.NewRequest(http.MethodGet, "/api/v1/flows", nil)); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("without an ingestor: %d", rec.Code)
	}
}

// The hosts page shows the hosts it is told of, in their order, or this
// machine; no address is in the code.
func TestKingdomHosts(t *testing.T) {
	if got := kingdomHosts(nil); len(got) != 1 || got[0].MetricsURL != "" || got[0].Addr != "" {
		t.Errorf("%+v", got)
	}
	a := netip.MustParseAddr
	got := kingdomHosts([]names.Host{{Name: "west", Addrs: []netip.Addr{a("192.0.2.2"), a("10.0.0.1")}}, {Name: "six", Addrs: []netip.Addr{a("2001:db8::1")}}})
	if len(got) != 2 || got[0].ID != "west" || got[0].MetricsURL != "http://192.0.2.2:9110/host-summary" || got[1].MetricsURL != "http://[2001:db8::1]:9110/host-summary" {
		t.Errorf("%+v", got)
	}
}
