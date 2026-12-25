// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"fmt"
	"net/http"
	"os"
	"sync"
	"time"

	"unheaded/cmd/zhen-app/internal/agentd"
	"unheaded/cmd/zhen-app/internal/gate"
	"unheaded/cmd/zhen-app/internal/listen"
	"unheaded/cmd/zhen-app/internal/outbound"
	"unheaded/cmd/zhen-app/internal/web"
	"unheaded/cmd/zhen-app/internal/well"
	"unheaded/pkg/httputil"
	"unheaded/pkg/metrics"
)

// probeLimit is the longest /ready and /metrics wait for anything else. It is
// under the two seconds zhen-ui-front gives them.
const probeLimit = time.Second

// withProbes is the app with /ready and /metrics beside it, and every request
// counted by its route.
//
// The two are for zhen-ui-front's loopback listener, which asks for them
// itself. What the front passes on for a browser carries the browser's
// address (listen.ClientAddrHeader); such a request goes to the app, which
// has no such route.
func withProbes(cfg config, db *well.Store, daemon *agentd.Client, app http.Handler) (http.Handler, error) {
	probes, err := probeHandlers(cfg, db, daemon)
	if err != nil {
		return nil, err
	}
	routes := routeLabels(probes, app)
	return httputil.NewServiceMetrics(serviceName).Instrument(routes, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, passedOn := r.Header[listen.ClientAddrHeader]
		probe := probes[r.URL.Path]
		if passedOn || probe == nil || r.Method != http.MethodGet && r.Method != http.MethodHead {
			app.ServeHTTP(w, r)
			return
		}
		web.Closed(probe).ServeHTTP(w, r)
	})), nil
}

// probeHandlers is /ready and /metrics.
func probeHandlers(cfg config, db *well.Store, daemon *agentd.Client) (map[string]http.Handler, error) {
	tr, err := transport(cfg.VorURL, cfg.InferenceURL, cfg.AgentdURL)
	if err != nil {
		return nil, fmt.Errorf("the services /ready asks: %w", err)
	}
	return map[string]http.Handler{
		"/ready": &readiness{
			probes:   outbound.Probes{Client: &http.Client{Transport: tr, CheckRedirect: outbound.NoRedirect}, Timeout: min(cfg.ProbeTimeout, probeLimit)},
			well:     db.Connected,
			runbooks: cfg.RunbooksDir(),
			names:    []string{"zhen-agentd", "vor", "model"},
			urls:     []string{cfg.AgentdURL + "/health", cfg.VorURL + "/api/health", cfg.InferenceURL + "/health"},
		},
		"/metrics": metrics.HandlerFor(appMetrics(db, daemon), metrics.DefaultRegistry),
	}, nil
}

// routeLabels is the mux the request counter reads its path label from: one
// pattern a route. No request of a client is served through it. The readiness
// gauge is: pkg/httputil asks this mux's own GET /ready, in process, so that
// one pattern has to be the probe. Under the app, which has no such page,
// the gauge said "not ready" for as long as the app ran.
func routeLabels(probes map[string]http.Handler, app http.Handler) *http.ServeMux {
	routes := http.NewServeMux()
	for path, probe := range probes {
		routes.Handle(path, web.Closed(probe))
	}
	known := map[string]bool{}
	for _, r := range gate.Table() {
		if !known[r.Path] {
			known[r.Path] = true
			pattern := r.Path
			if pattern == "/" {
				pattern = "/{$}" // the root alone
			}
			routes.Handle(pattern, app)
		}
	}
	return routes
}

// readiness is /ready.
type readiness struct {
	probes      outbound.Probes
	well        func() bool
	runbooks    string // "": the app has no runbook routes
	names, urls []string
}

// ServeHTTP answers 200 and names what is away: the app serves without each
// of them. It is not ready when it cannot do what it was set up for, which is
// a project root with no runbooks. A page that is missing stops the program
// before it listens.
func (p *readiness) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body := struct {
		Status   string   `json:"status"`
		Degraded []string `json:"degraded"`
		Reason   string   `json:"reason,omitempty"`
	}{Status: "ready", Degraded: []string{}}
	status := http.StatusOK
	if p.runbooks != "" {
		if fi, err := os.Stat(p.runbooks); err != nil || !fi.IsDir() {
			status, body.Status, body.Reason = http.StatusServiceUnavailable, "unavailable", "there is no runbooks directory under ZHEN_PROJECT_ROOT"
		}
	}
	var wellUp bool
	var asked sync.WaitGroup
	asked.Go(func() { wellUp = inTime(p.well) })
	up := p.probes.Up(r.Context(), p.urls...)
	asked.Wait()
	if !wellUp {
		body.Degraded = append(body.Degraded, "well")
	}
	for i, name := range p.names {
		if !up[i] {
			body.Degraded = append(body.Degraded, name)
		}
	}
	httputil.WriteJSON(w, status, body)
}

// inTime is what ask says, or false once probeLimit is over. A silent Well is
// asked for longer than that, and whoever asks next finds the answer.
func inTime(ask func() bool) bool {
	answer := make(chan bool, 1)
	go func() { answer <- ask() }()
	select {
	case ok := <-answer:
		return ok
	case <-time.After(probeLimit):
		return false
	}
}

// appMetrics is what the app counts of itself.
func appMetrics(db *well.Store, daemon *agentd.Client) *metrics.Registry {
	reg := metrics.NewRegistry()
	reg.MustRegister(metrics.NewFuncGauge("unheaded_zhen_app_well_connected",
		"1 while Zhen's database answers. Without it questions are answered and nothing is saved.", nil, func() float64 {
			if inTime(db.Connected) {
				return 1
			}
			return 0
		}))
	reg.MustRegister(metrics.NewFuncCounter("unheaded_zhen_app_gate_unavailable_total",
		"Questions with no answer because zhen-agentd was away, refused or failed.", nil, func() float64 { return float64(daemon.Unavailable()) }))
	for result, n := range map[string]func(well.Saves) uint64{
		"saved":   func(s well.Saves) uint64 { return s.Saved },
		"refused": func(s well.Saves) uint64 { return s.Refused },
		"no_well": func(s well.Saves) uint64 { return s.NoWell },
	} {
		reg.MustRegister(metrics.NewFuncCounter("unheaded_zhen_app_conversations_saved_total",
			"Questions and answers handed to the Well, by what became of each: saved, refused (by the redactor or the server), no_well.",
			metrics.Labels{"result": result}, func() float64 { return float64(n(db.Saves())) }))
	}
	return reg
}
