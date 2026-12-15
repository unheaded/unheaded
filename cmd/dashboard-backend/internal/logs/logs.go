// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// Package logs serves the dashboard's log viewer from the log store
// (ADR-164):
//
//	GET /api/v1/logs           lines of a filter, oldest first
//	GET /api/v1/logs/services  what has logged in the last day
//	GET /ws/logs               new lines as they become readable (SSE)
//
// Who may call them is the dashboard's role table (dashboardRBAC): logs carry
// names and addresses of people, so only an admin or an operator.
package logs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"unheaded/cmd/dashboard-backend/internal/logsource"
	"unheaded/pkg/httputil"
)

// Settings are the live tail's.
type Settings struct {
	// TailInterval is how often the store is asked for new lines.
	TailInterval time.Duration
	// TailOverlap is how far back each look goes. Lines become readable late
	// and not in order of their time (Vector sends a batch every 30 s, each
	// host its own), so a look that began where the last one ended would
	// lose them.
	TailOverlap time.Duration
	// Keepalive is the longest silence on a stream.
	Keepalive time.Duration
	// StreamLife ends a stream so that the page opens another: a login is
	// checked when a stream opens, and one that lived as long as its page
	// would outlive a login that has ended.
	StreamLife time.Duration
	// MaxStreams is how many tails run at once, each asking the store.
	MaxStreams int
}

// DefaultSettings returns the settings without an environment.
func DefaultSettings() Settings {
	return Settings{TailInterval: 2 * time.Second, TailOverlap: 90 * time.Second, Keepalive: 15 * time.Second, StreamLife: 5 * time.Minute, MaxStreams: 32}
}

// SettingsFromEnv reads DASHBOARD_LOG_TAIL_INTERVAL, _TAIL_OVERLAP,
// _KEEPALIVE, _STREAM_LIFE (durations) and _MAX_STREAMS. A value that does
// not parse, or is out of its range, is an error.
func SettingsFromEnv() (Settings, error) {
	s := DefaultSettings()
	for _, d := range []struct {
		key      string
		to       *time.Duration
		min, max time.Duration
	}{
		{"DASHBOARD_LOG_TAIL_INTERVAL", &s.TailInterval, time.Second, time.Minute},
		{"DASHBOARD_LOG_TAIL_OVERLAP", &s.TailOverlap, 10 * time.Second, 10 * time.Minute},
		{"DASHBOARD_LOG_KEEPALIVE", &s.Keepalive, time.Second, time.Minute},
		{"DASHBOARD_LOG_STREAM_LIFE", &s.StreamLife, 30 * time.Second, 15 * time.Minute},
	} {
		v := os.Getenv(d.key)
		if v == "" {
			continue
		}
		got, err := time.ParseDuration(v)
		if err != nil || got < d.min || got > d.max {
			return Settings{}, fmt.Errorf("%s=%q: want a duration from %s to %s", d.key, v, d.min, d.max)
		}
		*d.to = got
	}
	if v := os.Getenv("DASHBOARD_LOG_MAX_STREAMS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 1000 {
			return Settings{}, fmt.Errorf("DASHBOARD_LOG_MAX_STREAMS=%q: want a number from 1 to 1000", v)
		}
		s.MaxStreams = n
	}
	return s, nil
}

// Viewer serves the three endpoints from one Source; a nil Source is a
// dashboard without a log store, and every endpoint says so.
type Viewer struct {
	src      logsource.Source
	set      Settings
	streams  chan struct{}
	closed   chan struct{}
	closeOne sync.Once
	now      func() time.Time
}

// New returns a Viewer of src.
func New(src logsource.Source, set Settings) *Viewer {
	return &Viewer{src: src, set: set, streams: make(chan struct{}, set.MaxStreams), closed: make(chan struct{}), now: time.Now}
}

// Close ends every stream: http.Server.Shutdown waits for them otherwise.
func (v *Viewer) Close() { v.closeOne.Do(func() { close(v.closed) }) }

// fail answers a read that did not work, in words for the page.
func fail(w http.ResponseWriter, err error) {
	status, text := http.StatusServiceUnavailable, logsource.ErrUnavailable.Error()
	switch {
	case errors.Is(err, context.Canceled):
		return // nobody is listening
	case errors.Is(err, logsource.ErrFilter):
		status, text = http.StatusBadRequest, err.Error()
	case errors.Is(err, logsource.ErrNotConfigured), errors.Is(err, errTooMany):
		text = err.Error()
	default:
		log.Warn().Err(err).Msg("logs: read failed")
	}
	httputil.WriteJSON(w, status, map[string]string{"error": text})
}

func get(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return false
	}
	return true
}

// History serves GET /api/v1/logs: the newest lines of a filter
// (logsource.ParseFilter), oldest first.
func (v *Viewer) History(w http.ResponseWriter, r *http.Request) {
	if !get(w, r) {
		return
	}
	if v.src == nil {
		fail(w, logsource.ErrNotConfigured)
		return
	}
	f, err := logsource.ParseFilter(r.URL.Query(), v.now())
	if err != nil {
		fail(w, err)
		return
	}
	lines, err := v.src.Query(r.Context(), f)
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httputil.WriteJSON(w, http.StatusOK, lines)
}

// Services serves GET /api/v1/logs/services.
func (v *Viewer) Services(w http.ResponseWriter, r *http.Request) {
	if !get(w, r) {
		return
	}
	if v.src == nil {
		fail(w, logsource.ErrNotConfigured)
		return
	}
	names, err := v.src.Services(r.Context(), v.now().Add(-24*time.Hour))
	if err != nil {
		fail(w, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, names)
}
