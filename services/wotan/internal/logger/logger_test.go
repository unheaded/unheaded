// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package logger

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// lines are the log lines written to buf.
func lines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for l := range strings.Lines(buf.String()) {
		m := map[string]any{}
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("%q: %v", l, err)
		}
		out = append(out, m)
	}
	return out
}

func TestInitialize_Levels(t *testing.T) {
	all := []string{"debug", "info", "warn", "error"}
	for level, first := range map[string]int{"debug": 0, "info": 1, "warn": 2, "error": 3, "": 1, "loud": 1} {
		var buf bytes.Buffer
		Initialize(Config{Level: level, Output: &buf})
		ctx := context.Background()
		Debug(ctx, "m")
		Info(ctx, "m")
		Warn(ctx, "m")
		Error(ctx, errors.New("why"), "m")

		got := lines(t, &buf)
		if len(got) != len(all)-first {
			t.Errorf("level %q: %d lines, want %d", level, len(got), len(all)-first)
			continue
		}
		for i, l := range got {
			if l["level"] != all[first+i] || l["message"] != "m" || l["service"] != "wotan" || l["time"] == nil {
				t.Errorf("level %q: line %v, want one of level %s", level, l, all[first+i])
			}
		}
		if last := got[len(got)-1]; last["error"] != "why" {
			t.Errorf("the error line carries %v", last["error"])
		}
	}
}

func TestInitialize_PrettyAndCaller(t *testing.T) {
	var buf bytes.Buffer
	Initialize(Config{Level: "info", Pretty: true, Output: &buf})
	Info(context.Background(), "for a person")
	if out := buf.String(); !strings.Contains(out, "for a person") || json.Valid(buf.Bytes()) {
		t.Errorf("pretty output %q, want a readable line and no JSON", out)
	}

	buf.Reset()
	Initialize(Config{Level: "info", Output: &buf, WithCaller: true})
	Info(context.Background(), "m")
	if c, _ := lines(t, &buf)[0]["caller"].(string); !strings.Contains(c, ".go:") {
		t.Errorf("caller = %q, want file:line", c)
	}
}

// What a logger is given goes with it into every line, through the context
// too, and not into the logger it was made from.
func TestFieldsGoWithTheLogger(t *testing.T) {
	var buf bytes.Buffer
	Initialize(Config{Level: "info", Output: &buf})

	ctx, l := WithRequestID(context.Background(), "req-123")
	WithRoom(WithMember(l, "member-42"), "room-alpha").Info().Msg("all")
	Info(ctx, "request")
	Info(context.Background(), "none")

	got := lines(t, &buf)
	if len(got) != 3 {
		t.Fatalf("%d lines, want 3", len(got))
	}
	for i, want := range []map[string]any{
		{"request_id": "req-123", "member_id": "member-42", "room_id": "room-alpha"},
		{"request_id": "req-123", "member_id": nil, "room_id": nil},
		{"request_id": nil, "member_id": nil, "room_id": nil},
	} {
		for k, v := range want {
			if got[i][k] != v {
				t.Errorf("line %d: %s = %v, want %v", i, k, got[i][k], v)
			}
		}
	}
}

func TestHTTPRequest(t *testing.T) {
	var buf bytes.Buffer
	Initialize(Config{Level: "info", Output: &buf})
	HTTPRequest(FromContext(context.Background()), "GET", "/api/v1/health", "127.0.0.1:1234", 200, 50*time.Millisecond)

	l := lines(t, &buf)[0]
	for k, want := range map[string]any{"method": "GET", "path": "/api/v1/health", "remote_addr": "127.0.0.1:1234", "status": 200.0, "status_class": "2xx", "duration": 50.0, "message": "http_request"} {
		if l[k] != want {
			t.Errorf("%s = %v, want %v", k, l[k], want)
		}
	}
}
