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

func TestChat_RoutesByModel(t *testing.T) {
	answer := func(id string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(id))
		}))
	}
	ds, qw, broken := answer(`{"id":"ds"}`), answer(`{"id":"qw"}`), answer(`{`)
	defer ds.Close()
	defer qw.Close()
	defer broken.Close()
	sg := testGateway(ds.URL, "http://127.0.0.1:1")
	sg.qwenAddr = qw.URL
	ask := func(method, body string) (int, string) {
		w := httptest.NewRecorder()
		sg.handleChat(w, httptest.NewRequest(method, "/v1/chat/completions", strings.NewReader(body)))
		return w.Code, w.Body.String()
	}
	for _, tc := range []struct {
		method, model string
		code          int
		want          string
	}{
		{http.MethodPost, "deepseek-r1-7b", 200, `"ds"`},
		{http.MethodPost, "qwen", 200, `"qw"`},
		{http.MethodPost, "gpt", 400, "Unknown model"},
		{http.MethodGet, "qwen", 405, "not allowed"},
	} {
		if code, body := ask(tc.method, `{"model":"`+tc.model+`"}`); code != tc.code || !strings.Contains(body, tc.want) {
			t.Errorf("%s %s: %d %s", tc.method, tc.model, code, body)
		}
	}
	sg.vllmAddr = broken.URL
	if code, _ := ask(http.MethodPost, `{"model":"deepseek"}`); code != 500 {
		t.Errorf("an answer that is not JSON: %d, want 500", code)
	}
	sg.vllmAddr = "http://127.0.0.1:1"
	if code, _ := ask(http.MethodPost, `{"model":"deepseek"}`); code != 503 {
		t.Errorf("no inference service: %d, want 503", code)
	}
}

// All four services are registered, or the gateway is not.
func TestRegisterInSophia(t *testing.T) {
	var names []string
	refuse := ""
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var e SophiaServiceEntry
		if err := json.NewDecoder(r.Body).Decode(&e); err != nil || r.URL.Path != "/api/sophia/register" {
			t.Errorf("%s: %v", r.URL.Path, err)
		}
		if e.Name == refuse {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		names = append(names, e.Name)
		w.WriteHeader(http.StatusCreated)
	}))
	defer api.Close()
	sg := testGateway("", api.URL)
	refuse = "sophia-eye/qdrant"
	if err := sg.registerInSophia(context.Background()); err == nil || sg.registered {
		t.Errorf("one refused: err %v, registered %v", err, sg.registered)
	}
	refuse, names = "", nil
	if err := sg.registerInSophia(context.Background()); err != nil || !sg.registered || len(names) != 4 {
		t.Errorf("err %v, registered %v, %v", err, sg.registered, names)
	}
}
