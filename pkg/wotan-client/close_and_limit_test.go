// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package wotanClient

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// limitedWotan answers a join, empty polls, and a publish for as long as
// allow is above zero; past it, what Wotan's rate limiter answers.
type limitedWotan struct {
	mu        sync.Mutex
	allow     int
	delivered []string
}

func (l *limitedWotan) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasSuffix(r.URL.Path, "/subscribe"):
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"subscriber":{"subscriber_id":"00000000-0000-0000-0000-000000000001","status":"approved"}}`))
	case strings.HasSuffix(r.URL.Path, "/publish"):
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.allow == 0 {
			http.Error(w, `{"error":"rate_limit_exceeded","message":"Too many requests"}`, http.StatusTooManyRequests)
			return
		}
		l.allow--
		l.delivered = append(l.delivered, r.URL.Path)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{}`))
	default:
		_, _ = w.Write([]byte(`{"messages":[],"last_seq":0}`))
	}
}

// A backlog larger than Wotan's burst is flushed over several passes. The
// limiter's refusal was taken for a verdict on the message, so everything
// past the burst was dropped the moment Wotan came back.
func TestFallback_ARateLimitedFlushKeepsTheRest(t *testing.T) {
	wotan := &limitedWotan{allow: 2}
	srv := httptest.NewServer(wotan)
	t.Cleanup(srv.Close)
	c, err := NewClient(strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	c.fallbackEvery = time.Hour // only this test flushes
	ctx := context.Background()
	if _, err := c.Subscribe(ctx, "logs.x", "svc"); err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		c.enqueueFallback("logs.x", fmt.Appendf(nil, "m%d", i))
	}

	n, err := c.FlushFallbackQueue(ctx)
	if n != 2 || err == nil {
		t.Errorf("first pass delivered %d (%v), want 2 and the limiter's error", n, err)
	}
	if st := c.FallbackStats(); st.Dropped != 0 || st.Pending != 3 {
		t.Fatalf("after the limiter: dropped %d pending %d, want 0 and 3", st.Dropped, st.Pending)
	}
	wotan.mu.Lock()
	wotan.allow = 10
	wotan.mu.Unlock()
	if n, err := c.FlushFallbackQueue(ctx); n != 3 || err != nil {
		t.Errorf("second pass delivered %d (%v), want the other 3", n, err)
	}
}

// Close ends every stream the client opened: also the first of two on one
// topic, which the second displaced, and one opened after Close.
func TestClient_CloseEndsDisplacedAndLateStreams(t *testing.T) {
	srv := httptest.NewServer(&limitedWotan{})
	t.Cleanup(srv.Close)
	c, err := NewClient(strings.TrimPrefix(srv.URL, "http://"), WithHTTPPollStreams())
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if _, err := c.Subscribe(ctx, "logs.x", "svc"); err != nil {
		t.Fatal(err)
	}
	streams := map[string]<-chan *Message{}
	for _, name := range []string{"first", "second"} {
		if streams[name], err = c.StreamMessages(ctx, "logs.x"); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if ch, err := c.StreamMessages(ctx, "logs.x"); err == nil {
		streams["after Close"] = ch
	}
	deadline := time.After(20 * time.Second)
	for name, ch := range streams {
		select {
		case _, open := <-ch:
			if open {
				t.Errorf("%s: a message from an empty topic", name)
			}
		case <-deadline:
			t.Fatalf("%s: still open 20 s after Close", name)
		}
	}
}
