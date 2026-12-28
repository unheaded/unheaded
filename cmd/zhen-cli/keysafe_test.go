// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestKeySafeURL(t *testing.T) {
	for u, ok := range map[string]bool{
		"http://127.0.0.1:20111": true, "http://[::1]:20111": true, "http://localhost:20111": true,
		"http://[::ffff:127.0.0.1]:20111": true, "https://zhen.example:20111": true,
		"http://zhen.example:20111": false, "http://192.0.2.7:20111": false, "http://localhost.example": false,
		"http://127.0.0.1.example": false, "ftp://127.0.0.1": false, "127.0.0.1:20111": false, "": false,
	} {
		if err := keySafeURL(u); (err == nil) != ok {
			t.Errorf("%q: %v", u, err)
		}
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Both ways to zhen-agentd refuse before anything is sent.
func TestKey_NotSentInTheClear(t *testing.T) {
	var sent atomic.Int32
	s := &session{agentdURL: "http://zhen.example:20111", agentdKey: "k", out: io.Discard, errOut: io.Discard,
		client: &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
			sent.Add(1)
			return nil, io.ErrUnexpectedEOF
		})}}
	_, err := s.agentdJSON(context.Background(), s.client, http.MethodGet, "/api/v1/models", nil, &struct{}{})
	if err == nil || !strings.Contains(err.Error(), "not sent to http://zhen.example") {
		t.Errorf("agentdJSON: %v", err)
	}
	if _, err := s.toolExec("runbook_list", nil); err == nil || !strings.Contains(err.Error(), "not sent to") {
		t.Errorf("toolExec: %v", err)
	}
	if sent.Load() != 0 {
		t.Errorf("%d requests went out", sent.Load())
	}
	// Without a key there is nothing to protect.
	s.agentdKey = ""
	_, _ = s.toolExec("runbook_list", nil)
	if sent.Load() != 1 {
		t.Errorf("without a key: %d requests", sent.Load())
	}
}

func TestKey_DoesNotFollowARedirectToAnotherHost(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		elsewhere.Add(1)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer other.Close()
	var atHome atomic.Value
	home := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/moved" {
			atHome.Store(r.Header.Get("X-API-Key"))
			_, _ = w.Write([]byte(`{}`))
			return
		}
		to := other.URL + r.URL.Path
		if r.URL.Path == "/here" {
			to = "/moved"
		}
		http.Redirect(w, r, to, http.StatusTemporaryRedirect)
	}))
	defer home.Close()
	s := &session{agentdURL: home.URL, agentdKey: "k", client: home.Client(), out: io.Discard, errOut: io.Discard}
	if _, err := s.agentdJSON(context.Background(), s.client, http.MethodGet, "/x", nil, &struct{}{}); err == nil || !strings.Contains(err.Error(), "redirects to") {
		t.Errorf("agentdJSON: %v", err)
	}
	if _, err := s.toolExec("runbook_list", nil); err == nil || !strings.Contains(err.Error(), "redirects to") {
		t.Errorf("toolExec: %v", err)
	}
	if elsewhere.Load() != 0 {
		t.Error("the other host was asked")
	}
	if _, err := s.agentdJSON(context.Background(), s.client, http.MethodGet, "/here", nil, &struct{}{}); err != nil || atHome.Load() != "k" {
		t.Errorf("a redirect on the same host: %v, key %v", err, atHome.Load())
	}
}
