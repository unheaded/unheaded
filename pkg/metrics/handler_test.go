// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package metrics

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type brokenCollector struct{}

func (brokenCollector) Describe() *Desc {
	return NewDesc("zz_broken", "breaks", TypeGauge, nil, nil)
}
func (brokenCollector) Write(io.Writer) error { return errors.New("no reading") }

// A collector that fails is a 500, never the first half of a page under 200:
// a scraper takes such a half for the whole.
func TestHandler_AFailedCollectorIsNoHalfPage(t *testing.T) {
	r := NewRegistry()
	r.MustRegister(NewGauge("aa_first", "first", nil))
	r.MustRegister(brokenCollector{})
	w := httptest.NewRecorder()
	r.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if w.Code != http.StatusInternalServerError {
		t.Errorf("status %d, want 500", w.Code)
	}
	if strings.Contains(w.Body.String(), "aa_first") {
		t.Errorf("half a page was served: %q", w.Body.String())
	}
}

// stuckWriter is a scraper that has stopped reading.
type stuckWriter struct {
	http.ResponseWriter
	in, release chan struct{}
}

func (s *stuckWriter) Write(b []byte) (int, error) {
	select {
	case s.in <- struct{}{}:
	default:
	}
	<-s.release
	return len(b), nil
}

// A scraper that stops reading must not hold the registry's lock.
func TestHandler_ASlowScraperDoesNotHoldTheRegistry(t *testing.T) {
	r := NewRegistry()
	r.MustRegister(NewGauge("aa_first", "first", nil))
	sw := &stuckWriter{ResponseWriter: httptest.NewRecorder(), in: make(chan struct{}, 1), release: make(chan struct{})}
	served := make(chan struct{})
	go func() {
		defer close(served)
		r.Handler().ServeHTTP(sw, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	}()
	<-sw.in
	done := make(chan error, 1)
	go func() { done <- r.Register(NewGauge("bb_second", "second", nil)) }()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(20 * time.Second):
		t.Error("Register waits for a scraper that does not read")
	}
	close(sw.release)
	<-served
}
