// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"unheaded/services/wotan/internal/member"
	"unheaded/services/wotan/internal/room"
	"unheaded/services/wotan/internal/wotan"
)

// A waiting member is held for an hour with what its request carried. With
// up to a megabyte in each, a few hundred requests filled Wotan's 256 MiB
// while -max-members was at 100,000.
func TestJoinAndSubscribe_RefuseWhatIsTooLongToHold(t *testing.T) {
	s := NewServer(room.NewManager(10), member.NewManager(), wotan.NewWotan(), time.Hour)
	long := strings.Repeat("a", 200_000)
	for name, tc := range map[string]struct {
		serve      http.HandlerFunc
		path, body string
	}{
		"join, public key":        {s.JoinRoom, "/api/v1/join", `{"room_id":"ops","name":"alice","public_key":"` + long + `"}`},
		"join, name":              {s.JoinRoom, "/api/v1/join", `{"room_id":"ops","name":"` + long + `"}`},
		"subscribe, display name": {s.SubscribeTopic, "/api/v1/topics/ops/subscribe", `{"display_name":"` + long + `"}`},
	} {
		w := httptest.NewRecorder()
		tc.serve(w, httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body)))
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", name, w.Code)
		}
	}
	if n := s.MemberManager.Count(); n != 0 {
		t.Errorf("%d members held after three refusals", n)
	}

	// An ML-DSA-87 public key (2592 bytes) in base64 still fits.
	w := httptest.NewRecorder()
	body := `{"room_id":"ops","name":"alice","public_key":"` + strings.Repeat("A", 3456) + `"}`
	s.JoinRoom(w, httptest.NewRequest(http.MethodPost, "/api/v1/join", strings.NewReader(body)))
	if w.Code != http.StatusCreated {
		t.Errorf("an ML-DSA-87 key: %d, want 201", w.Code)
	}
}
