// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package server

import (
	"context"
	"errors"
	"net/http"
	"os"
	"sort"
	"sync"
	"time"

	"unheaded/pkg/httputil"
)

// /ready proves the dashboard's dependencies; /health stays "the process
// answers", so a database outage does not mark every service dead (Stevie,
// 2026-11-24). It needs no login, so an answer is kept for ReadyCache and
// one caller at a time refreshes it: polling it cannot load the databases,
// and an error's text goes to the log, never to the caller.

const (
	defaultReadyTimeout = time.Second
	defaultReadyCache   = 5 * time.Second
)

// readyCheck is one dependency: its name in the answer and its test. A check
// that is not configured is not in the list.
type readyCheck struct {
	name string
	run  func(context.Context) error
}

// readiness caches the last answer.
type readiness struct {
	mu     sync.Mutex
	at     time.Time
	failed []string
	checks map[string]string
	list   func() []readyCheck // nil: the server's own (tests set it)
}

var errNotConnected = errors.New("not connected")

// readyChecks lists the dependencies this process is configured to use.
func (s *Server) readyChecks() []readyCheck {
	var out []readyCheck
	// The Well is used when a password is set; a connection refused at start
	// (no connection yet) is then an outage, not a missing option.
	switch well := s.well.Load(); {
	case well != nil:
		out = append(out, readyCheck{"well", well.db.PingContext})
	case os.Getenv("WELL_PASSWORD") != "":
		out = append(out, readyCheck{"well", func(context.Context) error { return errNotConnected }})
	}
	if wc := s.config.WotanClient; wc != nil {
		out = append(out, readyCheck{"wotan", func(context.Context) error {
			h := wc.Health()
			if len(h.Streams) == 0 && !h.GRPCHealthy {
				return errors.New("no stream and gRPC is not healthy")
			}
			for topic, up := range h.Streams {
				if !up {
					return errors.New("stream down: " + topic)
				}
			}
			return nil
		}})
	}
	if s.vm != nil {
		out = append(out, readyCheck{"victoriametrics", func(ctx context.Context) error {
			_, err := s.vm.Instant(ctx, "vector(1)")
			return err
		}})
	}
	return out
}

// ready returns the failing dependencies by name and every check's state,
// from the cache when it is fresh.
func (s *Server) ready(now time.Time) (failed []string, checks map[string]string) {
	r := &s.readyState
	r.mu.Lock()
	defer r.mu.Unlock()
	ttl, timeout := s.config.ReadyCache, s.config.ReadyTimeout
	if ttl <= 0 {
		ttl = defaultReadyCache
	}
	if timeout <= 0 {
		timeout = defaultReadyTimeout
	}
	if r.checks != nil && now.Sub(r.at) < ttl {
		return r.failed, r.checks
	}
	list := s.readyChecks()
	if r.list != nil {
		list = r.list()
	}
	errs := make([]error, len(list))
	// Not the request's context: a caller that hangs up would leave a false
	// failure in the cache for the next one.
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var wg sync.WaitGroup
	for i, c := range list {
		wg.Add(1)
		go func() {
			defer wg.Done()
			done := make(chan error, 1)
			go func() { done <- c.run(ctx) }()
			select {
			case errs[i] = <-done:
			case <-ctx.Done(): // a check that ignores its context still ends here
				errs[i] = ctx.Err()
			}
		}()
	}
	wg.Wait()
	r.failed, r.checks, r.at = nil, map[string]string{}, time.Now()
	for i, c := range list {
		r.checks[c.name] = "ok"
		if errs[i] != nil {
			r.checks[c.name] = "down"
			r.failed = append(r.failed, c.name)
			s.log.Warn().Err(errs[i]).Str("dependency", c.name).Msg("not ready")
		}
	}
	sort.Strings(r.failed)
	return r.failed, r.checks
}

// handleReady answers 200 when the server has started and every configured
// dependency answers, else 503 naming the ones that do not.
func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	if !s.started {
		httputil.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{
			"status": "not ready",
			"reason": "starting",
		})
		return
	}
	failed, checks := s.ready(time.Now())
	if len(failed) > 0 {
		httputil.WriteJSON(w, http.StatusServiceUnavailable, map[string]any{
			"status": "not ready",
			"failed": failed,
			"checks": checks,
		})
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"status":         "ready",
		"checks":         checks,
		"ws_connections": s.wsServer.ConnectionCount(),
		"events_count":   s.eventStreamer.EventCount(),
	})
}
