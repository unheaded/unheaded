// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

// hostile sets the window's title, turns the text round and hides a word.
const hostile = "a\x1b]0;owned\x07b\u202ec\u200bd\u009b2J"

// hostileSession talks to backends whose every text is hostile.
func hostileSession(t *testing.T) (*session, *bytes.Buffer) {
	t.Helper()
	send := func(v any) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(v) }
	}
	topic := map[string]any{"name": "wotan", "category": "c", "title": hostile, "content": hostile}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/search", send([]any{map[string]any{"topic": "wotan", "category": "c"}}))
	mux.HandleFunc("/api/topics", send([]any{topic}))
	mux.HandleFunc("/api/topics/wotan", send(topic))
	mux.HandleFunc("/v1/chat/completions", send(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": hostile}}}}))
	mux.HandleFunc("/api/v1/memory/recall", send(map[string]any{"memories": []any{map[string]any{"id": 1, "question": hostile, "answer": hostile, "source": hostile}}}))
	mux.HandleFunc("/api/v1/models", send(map[string]any{"active": "k", "models": []any{map[string]any{"key": "k", "name": hostile}}}))
	mux.HandleFunc("/api/v1/tool/exec", func(w http.ResponseWriter, r *http.Request) {
		var req toolExecRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch req.Tool {
		case "runbook_show":
			send(toolExecResponse{Status: "ok", Result: hostile})(w, r)
		case "runbook_list":
			send(toolExecResponse{Status: "ok", Result: map[string]any{"n": hostile}})(w, r)
		case "teach_write":
			send(toolExecResponse{Status: hostile})(w, r)
		default:
			send(toolExecResponse{Status: "denied", Reason: hostile})(w, r)
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	var out bytes.Buffer
	return &session{out: &out, errOut: &out, vorURL: srv.URL, llamaURL: srv.URL, agentdURL: srv.URL,
		client: srv.Client(), k: 1, maxChars: 200, histLimit: 2}, &out
}

// A turn sends the topic of the hit's own category, and no more earlier turns
// than -history.
func TestChatTurn_WhatTheModelIsSent(t *testing.T) {
	var asked []chatRequest
	send := func(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }
	topic := func(category string) map[string]any {
		return map[string]any{"name": "wotan", "category": category, "content": "text of " + category}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/search", func(w http.ResponseWriter, _ *http.Request) {
		send(w, []any{map[string]any{"topic": "wotan", "category": "b"}})
	})
	mux.HandleFunc("/api/topics", func(w http.ResponseWriter, _ *http.Request) { send(w, []any{topic("a"), topic("b")}) })
	mux.HandleFunc("/api/topics/wotan", func(w http.ResponseWriter, r *http.Request) {
		if c := r.URL.Query().Get("category"); c != "" {
			send(w, topic(c))
			return
		}
		send(w, topic("a"))
	})
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		asked = append(asked, req)
		send(w, map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": "answer " + strconv.Itoa(len(asked))}}}})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	s := &session{out: io.Discard, errOut: io.Discard, vorURL: srv.URL, llamaURL: srv.URL, client: srv.Client(), k: 1, maxChars: 200, histLimit: 1}
	for _, q := range []string{"wotan one", "wotan two", "wotan three"} {
		s.chatTurn(q)
	}
	if len(asked) != 3 {
		t.Fatalf("%d requests", len(asked))
	}
	m := asked[2].Messages
	if len(m) != 4 || m[0].Role != "system" || m[1].Content != "wotan two" || m[2].Content != "answer 2" {
		t.Fatalf("messages %+v", m[1:])
	}
	if p := m[3].Content; !strings.Contains(p, "text of b") || strings.Contains(p, "text of a") || !strings.HasSuffix(p, "Question: wotan three") {
		t.Errorf("prompt %q", p)
	}
}

func TestTextOfOthersCannotDriveTheTerminal(t *testing.T) {
	was := toTerminal
	t.Cleanup(func() { toTerminal = was })
	turns := map[string]func(*session){
		"answer":          func(s *session) { s.chatTurn("wotan") },
		"answer, colour":  func(s *session) { s.color = true; s.chatTurn("wotan") },
		"one shot":        func(s *session) { s.answerOne("wotan") },
		"history":         func(s *session) { s.chatTurn("wotan"); s.handleSlash("/history") },
		"topic":           func(s *session) { s.handleSlash("/source wotan") },
		"memory":          func(s *session) { s.handleSlash("/recall x") },
		"model names":     func(s *session) { s.handleSlash("/model") },
		"runbook text":    func(s *session) { s.handleSlash("/runbook show x") },
		"runbook list":    func(s *session) { s.handleSlash("/runbook list") },
		"refusal":         func(s *session) { s.handleSlash("/runbook exec x") },
		"refusal, colour": func(s *session) { s.color = true; s.handleSlash("/runbook exec x") },
		"unknown status":  func(s *session) { s.handleSlash("/teach a | b") },
	}
	for name, turn := range turns {
		t.Run(name, func(t *testing.T) {
			s, out := hostileSession(t)
			toTerminal = func(io.Writer) bool { return true }
			turn(s)
			got := out.String()
			for _, own := range []string{clrReset, clrBold, clrCyan, clrDim, clrRed, clrYel, clrGreen} {
				got = strings.ReplaceAll(got, own, "")
			}
			if !strings.Contains(got, "owned") {
				t.Fatalf("the text itself is gone: %q", got)
			}
			if strings.ContainsAny(got, "\x1b\x07\u202e\u200b\u009b") {
				t.Errorf("reached the terminal: %q", got)
			}
		})
	}
	t.Run("a pipe gets the answer as it is", func(t *testing.T) {
		s, out := hostileSession(t)
		toTerminal = func(io.Writer) bool { return false }
		s.answerOne("wotan")
		if out.String() != hostile+"\n" {
			t.Errorf("got %q", out.String())
		}
	})
}
