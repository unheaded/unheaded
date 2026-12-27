// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/champion"
	"unheaded/pkg/claudebridge"
	"unheaded/pkg/zhenagent"
)

// The readiness answer is cached for everybody: one caller who hangs up must
// not make vor "unreachable", and /ready needs no login.
func TestReady_ACallerWhoHangsUp(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer up.Close()
	rt := newReadyTracker(up.Client(), up.URL, up.URL)
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	rt.Status(gone)
	if st := rt.Status(context.Background()); !st.Ready {
		t.Errorf("after a caller hung up: %+v", st)
	}
}

// The token is spent once the call has run: its own error is not the token's.
func TestConfirmError_TheCallsOwn(t *testing.T) {
	for msg, want := range map[string]string{
		"unknown confirmation token":           "unknown",
		"confirmation token already used":      "used",
		"confirmation token expired":           "expired",
		"no pending confirmations":             "unknown",
		"kanban_update: unknown status \"x\"":  "error",
		"tls: certificate has expired":         "error",
		"write: name already used by a folder": "error",
	} {
		if got := classifyConfirmError(errors.New(msg)); got != want {
			t.Errorf("%q: %s, want %s", msg, got, want)
		}
	}
	if got := classifyConfirmError(champion.ErrConfirmerNotAllowed); got != "denied" {
		t.Error(got)
	}
}

// A request that outlives the shutdown's time is ended, not left running.
func TestStopListener_EndsWhatDoesNotEnd(t *testing.T) {
	ended, started := make(chan struct{}), make(chan struct{})
	srv := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		close(ended)
	})}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	go func() {
		if resp, err := http.Get("http://" + ln.Addr().String()); err == nil {
			_ = resp.Body.Close()
		}
	}()
	<-started
	if err := stopListener(srv, 50*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err %v", err)
	}
	select {
	case <-ended:
	case <-time.After(30 * time.Second):
		t.Error("the request was left running")
	}
}

// The night's report and a run's note are read at a terminal.
func TestReports_NoTerminalEscapes(t *testing.T) {
	const esc = "red\x1b[31m\u009b2J\u202e"
	path, err := writeMorningReport(t.TempDir(), nightReport{Start: time.Now(), End: time.Now(),
		Results: []cardResult{{Card: "c", Branch: "zhen/c", Outcome: outcomeFailed, Reason: esc, Route: claudebridge.RouteOutcome{RouteReason: esc}}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(string(b), "\x1b\u009b\u202e") || !strings.Contains(string(b), "| c |") {
		t.Errorf("%q", b)
	}
}

func TestReviewNote_NoTerminalEscapes(t *testing.T) {
	m := zhenagent.NewMemStore()
	m.AddCard(optedIn(zhenagent.Card{ID: "good", Title: "x", Description: strings.Replace(goodDesc, "Add a", "Add\x1b[2J a", 1), Status: "todo", Type: "task", Owner: "zhen"}))
	out := passOutcome()
	out.CheckOutput = "ok\x1b[31m\u009b2J"
	w, _, _, _ := newTestWorker(t, m, &fakeRunner{write: true, out: out})
	res, _ := w.runOnce(context.Background())
	note, err := os.ReadFile(res.ReviewNote)
	if err != nil {
		t.Fatalf("%v: %+v", err, res)
	}
	if strings.ContainsAny(string(note), "\x1b\u009b") || !strings.Contains(string(note), "[31m") {
		t.Errorf("%q", note)
	}
}
