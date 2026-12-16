// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"net/http"
	"strconv"
	"sync"
	"time"

	"unheaded/pkg/metrics"
)

// Help texts shared by the host's decoys and the personas, whose counters
// the honeypot re-exports in the same families (persona_relay.go).
const (
	helpConns          = "Connections to a decoy, counted when accepted, before a byte arrives."
	helpRefused        = "Connections closed at once because a limit was reached. Each is also counted as a connection."
	helpPersonaRefused = "Connections to a persona closed at once because a limit was reached. Each is also counted as a connection."
	helpAuth           = "Login attempts against a decoy. The host's decoys let none in; a persona lets in only its bait (ADR-154)."
	helpTaken          = "Logins a persona let in with the credentials it is baited with."
	helpRead           = "Reads of a file a persona plants."
)

// authMethods are the SSH methods counted.
var authMethods = []string{"password", "publickey", "keyboard-interactive"}

var refusals = []string{"max_conns", "max_conns_per_source"}

// meter is the honeypot's metrics. Labels are configuration (decoy names,
// ports) and fixed words: no address and nothing a stranger sent. Every
// series exists at 0 from the start, so the first touch is an increase.
type meter struct {
	reg     *metrics.Registry
	conns   map[string]*metrics.Counter
	bytes   map[string]*metrics.Counter
	auth    map[string]map[string]*metrics.Counter
	refused map[string]*metrics.Counter
	mu      sync.Mutex
	gauges  map[string]bool
}

// sinceName is since when a decoy's counters count. They start at 0 with the
// process, so the alerts can tell an old count after a monitoring gap from
// the same count reached again (monitoring/prometheus/rules/tripwire.yml).
const (
	sinceName = "unheaded_honeypot_counting_since_seconds"
	helpSince = "When the process that counts this decoy's connections started, unix seconds."
)

var processStart = float64(time.Now().Unix())

func newMeter(decoys []Decoy) *meter {
	m := &meter{reg: metrics.NewRegistry(), conns: map[string]*metrics.Counter{}, bytes: map[string]*metrics.Counter{},
		auth: map[string]map[string]*metrics.Counter{}, refused: map[string]*metrics.Counter{}, gauges: map[string]bool{}}
	for _, r := range refusals {
		m.refused[r] = metrics.NewCounter("unheaded_honeypot_refused_total", helpRefused, metrics.Labels{"reason": r})
		m.reg.MustRegister(m.refused[r])
	}
	for _, d := range decoys {
		m.conns[d.Name] = metrics.NewCounter("unheaded_honeypot_connections_total", helpConns, metrics.Labels{"decoy": d.Name})
		m.bytes[d.Name] = metrics.NewCounter("unheaded_honeypot_bytes_total", "Bytes a decoy read.", metrics.Labels{"decoy": d.Name})
		m.reg.MustRegister(m.conns[d.Name])
		m.reg.MustRegister(metrics.NewFuncGauge(sinceName, helpSince, metrics.Labels{"decoy": d.Name}, func() float64 { return processStart }))
		m.reg.MustRegister(m.bytes[d.Name])
		if d.Kind != kindSSH {
			continue
		}
		m.auth[d.Name] = map[string]*metrics.Counter{}
		for _, a := range authMethods {
			m.auth[d.Name][a] = metrics.NewCounter("unheaded_honeypot_auth_attempts_total", helpAuth, metrics.Labels{"decoy": d.Name, "method": a})
			m.reg.MustRegister(m.auth[d.Name][a])
		}
	}
	return m
}

// decoyUp publishes a decoy that listens.
func (m *meter) decoyUp(d Decoy) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.gauges[d.Name] {
		return
	}
	m.gauges[d.Name] = true
	m.reg.MustRegister(metrics.NewFuncGauge("unheaded_honeypot_decoys", "1 per decoy that is listening.",
		metrics.Labels{"decoy": d.Name, "port": strconv.Itoa(d.Port)}, func() float64 { return 1 }))
}

// httpServer serves /metrics and nothing else.
func (m *meter) httpServer() *http.Server {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", m.reg.Handler())
	return &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second,
		IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10}
}
