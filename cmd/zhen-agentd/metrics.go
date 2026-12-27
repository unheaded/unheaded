// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2025-2026 Stevie Bellis. All rights reserved.

package main

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"

	"unheaded/pkg/champion"
	"unheaded/pkg/metrics/auto"
	"unheaded/pkg/metrics/prom"
)

// Prometheus metrics for zhen-agentd. promauto handles registration so
// the /metrics endpoint sees these without additional plumbing.
var (
	httpRequests = auto.NewCounterVec(
		prom.CounterOpts{
			Namespace: "zhen_agentd",
			Name:      "http_requests_total",
			Help:      "Total HTTP requests by endpoint and status code.",
		},
		[]string{"endpoint", "status"},
	)

	httpRequestDuration = auto.NewHistogramVec(
		prom.HistogramOpts{
			Namespace: "zhen_agentd",
			Name:      "http_request_duration_seconds",
			Help:      "HTTP request duration by endpoint.",
			Buckets:   prom.DefBuckets,
		},
		[]string{"endpoint"},
	)

	agentRunsTotal = auto.NewCounterVec(
		prom.CounterOpts{
			Namespace: "zhen_agentd",
			Name:      "agent_runs_total",
			Help:      "Agent loop completions by outcome (answer, budget_hit).",
		},
		[]string{"outcome"},
	)

	agentTurns = auto.NewHistogram(
		prom.HistogramOpts{
			Namespace: "zhen_agentd",
			Name:      "agent_turns_used",
			Help:      "Number of turns consumed per agent run.",
			Buckets:   []float64{1, 2, 3, 4, 5, 6, 7, 8, 12, 16},
		},
	)

	championActionsTotal = auto.NewCounterVec(
		prom.CounterOpts{
			Namespace: "zhen_agentd",
			Name:      "champion_actions_total",
			Help:      "Champion ActionStore writes by action_type and final status (gate outcome).",
		},
		[]string{"action_type", "status"},
	)

	confirmTokensIssued = auto.NewCounter(
		prom.CounterOpts{
			Namespace: "zhen_agentd",
			Name:      "confirm_tokens_issued_total",
			Help:      "Pending-confirmation tokens issued.",
		},
	)

	confirmQueued = auto.NewCounter(
		prom.CounterOpts{
			Namespace: "zhen_agentd",
			Name:      "confirm_queued_total",
			Help:      "Agent-loop writes queued in the Well for out-of-band approval (no token issued).",
		},
	)

	executorCalls = auto.NewCounterVec(
		prom.CounterOpts{
			Namespace: "zhen_agentd",
			Name:      "confirm_executed_total",
			Help:      "Signed approvals the executor handled (-confirm-execute), by outcome (executed, failed, refused; untrusted: a poll whose keys or settings could not be read).",
		},
		[]string{"outcome"},
	)

	confirmTokensRedeemed = auto.NewCounterVec(
		prom.CounterOpts{
			Namespace: "zhen_agentd",
			Name:      "confirm_tokens_redeemed_total",
			Help:      "Pending-confirmation tokens redeemed by outcome (ok, expired, unknown, used, denied).",
		},
		[]string{"outcome"},
	)

	agentWorkerRuns = auto.NewCounterVec(
		prom.CounterOpts{
			Namespace: "zhen_agentd",
			Name:      "worker_runs_total",
			Help:      "Kanban cards the -worker finished, by outcome (succeeded, failed, cancelled).",
		},
		[]string{"outcome"},
	)

	retrievalBackendTotal = auto.NewCounterVec(
		prom.CounterOpts{
			Namespace: "zhen_agentd",
			Name:      "retrieval_backend_total",
			Help:      "Retrieval calls by backend (vor, code, grimoire) and outcome (ok, timeout, error).",
		},
		[]string{"backend", "outcome"},
	)

	rateLimitedRequests = auto.NewCounter(
		prom.CounterOpts{
			Namespace: "zhen_agentd",
			Name:      "rate_limited_requests_total",
			Help:      "Requests rejected by the per-IP rate limiter (HTTP 429).",
		},
	)
)

// instrument wraps an http.Handler with metrics — request counter +
// duration histogram, labeled by route. Status code is captured via
// a small ResponseWriter shim. A handler that panics has answered too, with 500
// where it had written nothing; the panic goes on to net/http.
func instrument(route string, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		shim := &statusShim{ResponseWriter: w, status: http.StatusOK}
		returned := false
		defer func() {
			if !returned && !shim.wroteHeader {
				shim.status = http.StatusInternalServerError
			}
			httpRequests.WithLabelValues(route, strconv.Itoa(shim.status)).Inc()
			httpRequestDuration.WithLabelValues(route).Observe(time.Since(start).Seconds())
		}()
		h.ServeHTTP(shim, r)
		returned = true
	})
}

type statusShim struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (s *statusShim) WriteHeader(code int) {
	// 100 to 199 but 101 come before the answer and are not it.
	if code < http.StatusOK && code != http.StatusSwitchingProtocols {
		s.ResponseWriter.WriteHeader(code)
		return
	}
	if !s.wroteHeader {
		s.status = code
		s.wroteHeader = true
		s.ResponseWriter.WriteHeader(code)
	}
}

func (s *statusShim) Write(b []byte) (int, error) {
	if !s.wroteHeader {
		s.status = http.StatusOK
		s.wroteHeader = true
	}
	return s.ResponseWriter.Write(b)
}

// Flush delegates to the underlying ResponseWriter when it supports
// http.Flusher. Required for SSE handlers that wrap the writer with
// instrument() — without this passthrough, the type assertion to
// http.Flusher in /api/v1/agent/ask/stream fails. Most stdlib
// ResponseWriters implement Flusher.
func (s *statusShim) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// metricsActionStore decorates a champion.ActionStore — every
// UpdateAction increments the championActionsTotal counter labeled
// by action_type and final status. The action_type is captured at
// LogAction time and stashed in a small per-id map; UpdateAction
// looks it up to label correctly.
type metricsActionStore struct {
	inner champion.ActionStore

	// types maps action.ID → ActionType so UpdateAction can label
	// without rereading the row. Capped to bound memory growth in
	// long-running daemons; eldest-first eviction is good enough. One store
	// serves every Champion, so mu guards it: two writes at once end the
	// process, and the audit records still queued with it.
	mu          sync.Mutex
	types       map[int64]string
	maxRecorded int
}

func newMetricsActionStore(inner champion.ActionStore) *metricsActionStore {
	return &metricsActionStore{
		inner:       inner,
		types:       make(map[int64]string),
		maxRecorded: 4096,
	}
}

func (m *metricsActionStore) LogAction(ctx context.Context, action *champion.Action) (int64, error) {
	id, err := m.inner.LogAction(ctx, action)
	if err == nil && id > 0 {
		m.mu.Lock()
		defer m.mu.Unlock()
		// Bound memory: evict roughly half when the cache fills up.
		if len(m.types) >= m.maxRecorded {
			i := 0
			for k := range m.types {
				if i > m.maxRecorded/2 {
					break
				}
				delete(m.types, k)
				i++
			}
		}
		m.types[id] = action.ActionType
	}
	return id, err
}

func (m *metricsActionStore) UpdateAction(ctx context.Context, id int64, status, result, errMsg string, elapsedMs int) error {
	err := m.inner.UpdateAction(ctx, id, status, result, errMsg, elapsedMs)
	m.mu.Lock()
	at, ok := m.types[id]
	delete(m.types, id) // Don't grow the map indefinitely.
	m.mu.Unlock()
	if !ok {
		at = "unknown"
	}
	championActionsTotal.WithLabelValues(at, status).Inc()
	return err
}

func (m *metricsActionStore) GetActions(ctx context.Context, sessionID string, limit int) ([]champion.Action, error) {
	return m.inner.GetActions(ctx, sessionID, limit)
}
