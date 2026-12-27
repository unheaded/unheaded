// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func postAsk(srv *server, stream bool, body map[string]any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	if stream {
		srv.handleAskStream(rec, httptest.NewRequest(http.MethodPost, "/api/v1/agent/ask/stream", bytes.NewReader(b)))
	} else {
		srv.handleAsk(rec, httptest.NewRequest(http.MethodPost, "/api/v1/agent/ask", bytes.NewReader(b)))
	}
	return rec
}

func TestAsk_RefusesMoreThanTheLimits(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for field, limit := range map[string]int{"max_turns": defaultLimitTurns, "max_tokens": defaultLimitTokens, "k": defaultLimitK} {
			srv, _ := askServer(t, nil, false)
			rec := postAsk(srv, stream, map[string]any{"goal": "write a.txt", field: limit + 1})
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), field) {
				t.Errorf("stream=%v %s=%d: %d %s", stream, field, limit+1, rec.Code, rec.Body.String())
			}
			srv, _ = askServer(t, nil, false)
			if rec := postAsk(srv, stream, map[string]any{"goal": "write a.txt", field: limit}); rec.Code != http.StatusOK {
				t.Errorf("stream=%v %s=%d, the limit itself: %d %s", stream, field, limit, rec.Code, rec.Body.String())
			}
		}
	}
}

func TestAskLimits_Apply(t *testing.T) {
	// A default never passes a lower limit, and nothing named stays nothing.
	req := askRequest{MaxTurns: -1}
	if err := (askLimits{turns: 3, tokens: 100, k: 2}).apply(&req); err != nil || req.MaxTurns != 3 || req.MaxTokens != 100 || req.K != 2 {
		t.Fatalf("got %+v, %v", req, err)
	}
	req = askRequest{}
	if err := (askLimits{}).apply(&req); err != nil || req.MaxTurns != defaultMaxTurns || req.MaxTokens != defaultMaxTokens || req.K != defaultK {
		t.Fatalf("got %+v, %v", req, err)
	}
	if err := (askLimits{turns: 1, tokens: 0, k: 1}).check(); err == nil {
		t.Fatal("a limit of 0 was taken")
	}
	if err := (askLimits{turns: 1, tokens: 1, k: 1}).check(); err != nil {
		t.Fatal(err)
	}
}
