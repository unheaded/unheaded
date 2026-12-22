// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"unheaded/cmd/dashboard-backend/internal/server"
	"unheaded/pkg/metrics"
	"unheaded/pkg/transport"
)

// With DASHBOARD_WOTAN=absent no client is built, whatever the addresses
// would be; without it one is, to an address that does not answer too.
func TestNoClientIsBuiltForAnAbsentBus(t *testing.T) {
	cfg := transport.DefaultConfig()
	cfg.WotanHTTPAddr, cfg.WotanGRPCAddr = "http://127.0.0.1:1", "127.0.0.1:1"
	wc, err := wotanClientFor(true, cfg)
	if err != nil || wc != nil {
		t.Fatalf("absent: client %v, err %v; want neither", wc, err)
	}
	wc, err = wotanClientFor(false, cfg)
	if err != nil || wc == nil {
		t.Fatalf("present: client %v, err %v; want a client that retries", wc, err)
	}
	_ = wc.Close()
}

// The setting beside an address is a contradiction and stops the start; an
// address alone, or none, is a host with a bus.
func TestAbsentBesideAnAddressIsRefused(t *testing.T) {
	env := func(kv ...string) func(string) string {
		return func(k string) string {
			for i := 0; i+1 < len(kv); i += 2 {
				if kv[i] == k {
					return kv[i+1]
				}
			}
			return ""
		}
	}
	for _, c := range []struct {
		name          string
		absent        bool
		flag, grpc    string
		env           func(string) string
		refusedNaming string
	}{
		{"absent alone", true, "", "", env(), ""},
		{"present with everything", false, "wotan:18000", "wotan:18001", env("WOTAN_ADDR", "wotan:18000"), ""},
		{"absent with --wotan", true, "wotan:18000", "", env(), "--wotan"},
		{"absent with --wotan-grpc-addr", true, "", "wotan:18001", env(), "--wotan-grpc-addr"},
		{"absent with WOTAN_ADDR", true, "", "", env("WOTAN_ADDR", "wotan:18000"), "WOTAN_ADDR"},
		{"absent with WOTAN_HTTP_ADDR", true, "", "", env("WOTAN_HTTP_ADDR", "http://wotan:18000"), "WOTAN_HTTP_ADDR"},
		{"absent with WOTAN_GRPC_ADDR", true, "", "", env("WOTAN_GRPC_ADDR", "wotan:18001"), "WOTAN_GRPC_ADDR"},
		{"absent with an empty WOTAN_ADDR", true, "", "", env("WOTAN_ADDR", ""), ""},
	} {
		err := absentConflict(c.absent, c.flag, c.grpc, c.env)
		switch {
		case c.refusedNaming == "" && err != nil:
			t.Errorf("%s: refused: %v", c.name, err)
		case c.refusedNaming != "" && (err == nil || !strings.Contains(err.Error(), c.refusedNaming) || !strings.Contains(err.Error(), server.EnvWotan)):
			t.Errorf("%s: err %v, want a refusal naming %s and %s", c.name, err, c.refusedNaming, server.EnvWotan)
		}
	}
}

// On a host without a bus the process joins nothing, and claims nothing
// about critical alerts nobody could send it: no
// unheaded_critical_alerts_state series, where a process with a bus exports
// one from its start.
func TestAnAbsentBusClaimsNoCriticalAlertState(t *testing.T) {
	page := func() string {
		rec := httptest.NewRecorder()
		metrics.HandlerFor(metrics.DefaultRegistry).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		return rec.Body.String()
	}
	joinBus(t.Context(), true, nil, ":20000")
	if strings.Contains(page(), "unheaded_critical_alerts_state{") {
		t.Fatal("a host without a bus exports a critical-alert state")
	}
	joinBus(t.Context(), false, nil, ":20000") // no client: tracked, never firing
	if !strings.Contains(page(), `unheaded_critical_alerts_state{state="ok"} 1`) {
		t.Fatal("a host with a bus exports no critical-alert state")
	}
}
