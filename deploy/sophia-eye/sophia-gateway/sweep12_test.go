// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"unheaded/pkg/metrics/prom"
)

func testGateway(upstream, api string) *SophiaGateway {
	return &SophiaGateway{
		vllmAddr:           upstream,
		protocolAPI:        api,
		wotanAddr:          "127.0.0.1:1",
		gatewayBind:        "127.0.0.1",
		gatewayPort:        "0",
		metricsPort:        "0",
		requestsTotal:      prom.NewCounter(prom.CounterOpts{Name: "r12"}),
		inferenceErrors:    prom.NewCounter(prom.CounterOpts{Name: "e12"}),
		tokensGenerated:    prom.NewCounter(prom.CounterOpts{Name: "g12"}),
		tokensPrompted:     prom.NewCounter(prom.CounterOpts{Name: "p12"}),
		inferenceLatency:   prom.NewHistogram(prom.HistogramOpts{Name: "l12"}),
		registrationStatus: prom.NewGauge(prom.GaugeOpts{Name: "s12"}),
	}
}

// A port that is taken ends the start with an error; the process used to log
// it and wait, serving nothing.
func TestStartReturnsTheListenError(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	for _, which := range []string{"gateway", "metrics"} {
		sg := testGateway("", "http://127.0.0.1:1")
		if which == "gateway" {
			sg.gatewayPort = port
		} else {
			sg.metricsPort = port
		}
		if err := sg.Start(context.Background()); err == nil || !strings.Contains(err.Error(), which) {
			t.Errorf("%s port taken: err = %v", which, err)
		}
	}
}

func TestChat_UpstreamErrorAndTemperature(t *testing.T) {
	records := make(chan InferenceRecord, 1)
	api := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		var rec InferenceRecord
		_ = json.NewDecoder(r.Body).Decode(&rec)
		records <- rec
	}))
	defer api.Close()
	status, sent := 0, ""
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		sent = string(b)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error":"x"}`))
	}))
	defer upstream.Close()
	sg := testGateway(upstream.URL, api.URL)
	for _, tc := range []struct {
		status            int
		body, want, field string
	}{
		{http.StatusTooManyRequests, `{"model":"deepseek","messages":[],"temperature":0}`, "error", `"temperature":0`},
		{http.StatusOK, `{"model":"deepseek","messages":[]}`, "success", ""},
	} {
		status = tc.status
		w := httptest.NewRecorder()
		sg.handleChat(w, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(tc.body)))
		if w.Code != tc.status {
			t.Errorf("answered %d, the service %d", w.Code, tc.status)
		}
		if rec := <-records; rec.Status != tc.want {
			t.Errorf("a %d was recorded as %q", tc.status, rec.Status)
		}
		if tc.field != "" && !strings.Contains(sent, tc.field) || tc.field == "" && strings.Contains(sent, "temperature") {
			t.Errorf("sent on: %s", sent)
		}
	}
}

func TestHealthSaysRegistered(t *testing.T) {
	sg := testGateway("", "")
	sg.registered = true
	w := httptest.NewRecorder()
	sg.handleHealth(w, httptest.NewRequest(http.MethodGet, "/health", nil))
	if !strings.Contains(w.Body.String(), `"registered":true`) {
		t.Errorf("health: %s", w.Body)
	}
}
