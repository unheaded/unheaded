// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"unheaded/cmd/zhen-app/internal/front"
	"unheaded/cmd/zhen-app/internal/listen"
	"unheaded/cmd/zhen-app/internal/web"
	"unheaded/cmd/zhen-app/internal/well"
	"unheaded/pkg/httputil"
)

// probed is the app with its two probe paths, as run builds it.
func probed(t *testing.T, settings map[string]string) http.Handler {
	t.Helper()
	cfg := mustLoad(t, settings)
	db, err := well.Open(well.Config(cfg.Well), zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	daemon, err := newDaemon(cfg, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	h, err := newRoutes(cfg, db, daemon, front.Person, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	if h, err = withProbes(cfg, db, daemon, h); err != nil {
		t.Fatal(err)
	}
	return h
}

// answersAll is a vor, a daemon and a model that are all up.
func answersAll(t *testing.T) map[string]string {
	t.Helper()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" && r.URL.Path != "/api/health" {
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(up.Close)
	return map[string]string{"VOR_URL": up.URL, "ZHEN_AGENTD_URL": up.URL, "ZHEN_INFERENCE_URL": up.URL}
}

func get(h http.Handler, target string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://localhost"+target, nil))
	return w
}

// TestReadyNamesWhatIsAway: the app serves without each of them, so it is
// ready and says what it is without.
func TestReadyNamesWhatIsAway(t *testing.T) {
	const nobody = "http://127.0.0.1:1"
	for key, want := range map[string][]string{
		"":                   {"well"}, // no password: no Well
		"VOR_URL":            {"well", "vor"},
		"ZHEN_AGENTD_URL":    {"well", "zhen-agentd"},
		"ZHEN_INFERENCE_URL": {"well", "model"},
	} {
		settings := answersAll(t)
		if key != "" {
			settings[key] = nobody
		}
		w := get(probed(t, settings), "/ready")
		var says struct {
			Status   string
			Degraded []string
		}
		if err := json.Unmarshal(w.Body.Bytes(), &says); err != nil {
			t.Fatalf("%s: %s: %v", key, w.Body, err)
		}
		slices.Sort(says.Degraded)
		slices.Sort(want)
		if w.Code != http.StatusOK || says.Status != "ready" || !slices.Equal(says.Degraded, want) {
			t.Errorf("without %s: %d %s, want ready, without %v", key, w.Code, w.Body, want)
		}
		if got := w.Header().Get("Content-Security-Policy"); got != web.ClosedCSP {
			t.Errorf("policy %q", got)
		}
	}
}

// TestNotReadyWithoutTheRunbooks that a setting promised. Unset, the app has
// no runbook routes and is ready.
func TestNotReadyWithoutTheRunbooks(t *testing.T) {
	root := t.TempDir()
	settings := answersAll(t)
	settings["ZHEN_PROJECT_ROOT"] = root
	h := probed(t, settings)
	if w := get(h, "/ready"); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "ZHEN_PROJECT_ROOT") || strings.Contains(w.Body.String(), root) {
		t.Errorf("no runbooks: %d %s", w.Code, w.Body)
	}
	if err := os.WriteFile(filepath.Join(root, "runbooks"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if w := get(h, "/ready"); w.Code != http.StatusServiceUnavailable {
		t.Errorf("a file in their place: %d", w.Code)
	}
	if err := os.Remove(filepath.Join(root, "runbooks")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "runbooks"), 0o700); err != nil {
		t.Fatal(err)
	}
	if w := get(h, "/ready"); w.Code != http.StatusOK {
		t.Errorf("with them: %d %s", w.Code, w.Body)
	}
}

// TestAProbeAnswersInTime: zhen-ui-front gives a probe two seconds, whatever
// the services and the Well do meanwhile.
func TestAProbeAnswersInTime(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0") // accepts, says nothing
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	silent := "http://" + ln.Addr().String()
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	h := probed(t, map[string]string{"VOR_URL": silent, "ZHEN_AGENTD_URL": silent, "ZHEN_INFERENCE_URL": silent, "ZHEN_PROBE_TIMEOUT": "1m",
		"ZHEN_DB_HOST": "127.0.0.1", "ZHEN_DB_PORT": port, "ZHEN_DB_PASSWORD": "p", "ZHEN_DB_SSLMODE": "require", "ZHEN_DB_TIMEOUT": "5s"})
	for target, want := range map[string]string{"/ready": `"well","zhen-agentd","vor","model"`, "/metrics": "unheaded_zhen_app_well_connected 0\n"} {
		began := time.Now()
		w := get(h, target)
		if took := time.Since(began); took > 1700*time.Millisecond {
			t.Errorf("%s took %s", target, took)
		}
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s: %d %.300s", target, w.Code, w.Body)
		}
	}
}

// TestNoBrowserReachesTheProbes: what the front passes on for a browser
// carries the browser's address, whatever is in it. To such a request, and to
// any other spelling or method, the probes are not there.
func TestNoBrowserReachesTheProbes(t *testing.T) {
	h := probed(t, answersAll(t))
	for _, target := range []string{"/ready", "/metrics"} {
		for name, c := range map[string]struct {
			method, target string
			header         []string
			want           int
		}{
			"the front's own probe": {http.MethodGet, target, nil, http.StatusOK},
			"without a body":        {http.MethodHead, target, nil, http.StatusOK},
			"a browser":             {http.MethodGet, target, []string{"203.0.113.7"}, http.StatusNotFound},
			"an empty address":      {http.MethodGet, target, []string{""}, http.StatusNotFound},
			"two of them":           {http.MethodGet, target, []string{"x", "y"}, http.StatusNotFound},
			"another spelling":      {http.MethodGet, "/" + target, nil, http.StatusNotFound},
			"a slash more":          {http.MethodGet, target + "/", nil, http.StatusNotFound},
			"a write":               {http.MethodPost, target, nil, http.StatusNotFound},
		} {
			r := httptest.NewRequest(c.method, "http://localhost/", nil)
			r.URL.Path = c.target
			if c.header != nil {
				r.Header[listen.ClientAddrHeader] = c.header
			}
			// Whoever is logged in.
			r = r.WithContext(listen.NewContext(r.Context(), listen.Request{Scheme: "https", Client: "203.0.113.7", Front: true}))
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != c.want {
				t.Errorf("%s, %s: %d %.100s, want %d", c.target, name, w.Code, w.Body, c.want)
			}
		}
	}
}

// TestTheMetrics: the requests by their route and never by their path, and
// what the app has to say of itself.
func TestTheMetrics(t *testing.T) {
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	defer daemon.Close()
	settings := answersAll(t)
	settings["ZHEN_AGENTD_URL"] = daemon.URL
	h := probed(t, settings)
	const canary = "canary-5519"
	for _, r := range []*http.Request{
		httptest.NewRequest(http.MethodGet, "http://localhost/"+canary, nil),
		httptest.NewRequest(http.MethodGet, "http://localhost/api/v1/runbooks/"+canary, nil),
		httptest.NewRequest(http.MethodGet, "http://localhost/static/chat.js", nil),
		httptest.NewRequest(canary, "http://localhost/", nil),
		asTheFront(http.MethodPost, "http://localhost/api/v1/query", `{"question":"wotan"}`),
	} {
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
	page := get(h, "/metrics").Body.String()
	for _, want := range []string{
		`unheaded_http_requests_total{method="GET",path="unmatched",service="zhen-app",status="404"}`,
		`unheaded_http_requests_total{method="GET",path="/api/v1/runbooks/{name}",service="zhen-app",status="401"}`,
		`unheaded_http_requests_total{method="GET",path="/static/",service="zhen-app",status="200"}`,
		`unheaded_http_requests_total{method="POST",path="/api/v1/query",service="zhen-app",status="503"}`,
		`unheaded_http_request_duration_seconds_count{method="POST",path="/api/v1/query",service="zhen-app"}`,
		"unheaded_zhen_app_well_connected 0\n",
		"unheaded_zhen_app_gate_unavailable_total 1\n",
		`unheaded_zhen_app_conversations_saved_total{result="saved"} 0`,
		`unheaded_zhen_app_conversations_saved_total{result="refused"} 0`,
		`unheaded_zhen_app_conversations_saved_total{result="no_well"} 0`,
		"go_goroutines ",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("no %s", want)
		}
	}
	if strings.Contains(page, canary) {
		t.Error("a word of the caller's is a label")
	}
}

// TestTheProgramHasItsProbes, on the socket. Its services are the test's own:
// by default it would ask this host's.
func TestTheProgramHasItsProbes(t *testing.T) {
	socket := filepath.Join(rundir(t), "app.sock")
	var env []string
	for k, v := range answersAll(t) {
		env = append(env, k+"="+v)
	}
	_, _, resp := start(t, socket, env...)
	_ = resp.Body.Close()
	for target, want := range map[string]string{"/ready": `"degraded":["well"]`, "/metrics": "unheaded_zhen_app_well_connected 0"} {
		resp, err := client(socket).Get("http://localhost" + target)
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK || !strings.Contains(string(b), want) {
			t.Errorf("%s: %d %.200s %v", target, resp.StatusCode, b, err)
		}
	}
}

// TestReadinessGaugeAsksTheProbe: the gauge every service exports
// (unheaded_service_ready, pkg/httputil) is what the label mux's own
// GET /ready answers, asked in process. Here that mux serves no client, and
// its /ready stood under the app, which has no such page: the gauge would
// have said "not ready" for as long as the app ran.
func TestReadinessGaugeAsksTheProbe(t *testing.T) {
	root := t.TempDir()
	settings := answersAll(t)
	settings["ZHEN_PROJECT_ROOT"] = root
	cfg := mustLoad(t, settings)
	db, err := well.Open(well.Config(cfg.Well), zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	daemon, err := newDaemon(cfg, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	app, err := newRoutes(cfg, db, daemon, front.Person, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	probes, err := probeHandlers(cfg, db, daemon)
	if err != nil {
		t.Fatal(err)
	}
	ask := httputil.MuxReady(routeLabels(probes, app))

	if ready, known := ask(context.Background()); ready || !known {
		t.Errorf("no runbooks directory: ready=%v known=%v, want not ready and known", ready, known)
	}
	if err := os.Mkdir(filepath.Join(root, "runbooks"), 0o700); err != nil {
		t.Fatal(err)
	}
	if ready, known := ask(context.Background()); !ready || !known {
		t.Errorf("with the runbooks directory: ready=%v known=%v, want ready: the gauge does not ask the probe", ready, known)
	}
}
