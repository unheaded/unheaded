// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/httputil"
)

// Huginn has no /ready (S-MONITOR-MONITORS preflight H4). It is ready when
// it delivers: VictoriaMetrics took a push lately, where it pushes, and the
// textfile directory can be read, where it has one. A huginn that runs and
// delivers nothing was up and healthy by every other reading.
func TestDeliveryReady(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	dir := t.TempDir()

	none := &delivery{}
	if !none.ready(now) {
		t.Error("no sink and no textfile directory: nothing is owed, and it is not ready")
	}

	push := &delivery{pushEvery: 10 * time.Second}
	if push.ready(now) {
		t.Error("ready before VictoriaMetrics took anything")
	}
	push.pushed(now)
	if !push.ready(now.Add(30 * time.Second)) {
		t.Error("a push three periods old is too old; one late push is not a fault")
	}
	if push.ready(now.Add(31 * time.Second)) {
		t.Error("ready though nothing was taken for more than three periods")
	}

	files := &delivery{textfileDir: dir}
	if !files.ready(now) {
		t.Error("the textfile directory is there and it is not ready")
	}
	files.textfileDir = filepath.Join(dir, "gone")
	if files.ready(now) {
		t.Error("ready though the textfile directory cannot be read")
	}

	both := &delivery{pushEvery: 10 * time.Second, textfileDir: filepath.Join(dir, "gone")}
	both.pushed(now)
	if both.ready(now) {
		t.Error("a push that arrived does not make up for a directory that is gone")
	}
}

// Only an answer of the 2xx class is a push that was taken: the loop used to
// count any answer, a 400 or a 503 among them.
func TestPushOnce(t *testing.T) {
	var status int
	var got string
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b := make([]byte, 64)
		n, _ := r.Body.Read(b)
		got = r.Method + " " + string(b[:n])
		w.WriteHeader(status)
	}))
	defer vm.Close()
	client := &http.Client{Timeout: 2 * time.Second}

	for code, want := range map[int]bool{http.StatusNoContent: true, http.StatusOK: true,
		http.StatusBadRequest: false, http.StatusServiceUnavailable: false} {
		status = code
		if err := pushOnce(client, vm.URL, "x 1\n"); (err == nil) != want {
			t.Errorf("status %d: err %v, want taken=%v", code, err, want)
		}
	}
	if got != "POST x 1\n" {
		t.Errorf("VictoriaMetrics got %q", got)
	}
	vm.Close()
	if err := pushOnce(client, vm.URL, "x 1\n"); err == nil {
		t.Error("a push to nobody was taken")
	}
}

// The gauge is on the page a scrape reads, with the series of pkg/httputil.
func TestReadinessGaugeOnMetrics(t *testing.T) {
	t.Setenv(httputil.EnvReadyCheckInterval, "10ms")
	dir := t.TempDir()
	d := &delivery{textfileDir: dir}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	page, err := withReadiness(ctx, d, func() string { return "host_x 1\n" })
	if err != nil {
		t.Fatal(err)
	}
	mux := newMux(func(string) any { return nil }, "west", page)
	wait := func(want string) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		var body string
		for time.Now().Before(deadline) {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
			if body = rec.Body.String(); strings.Contains(body, want) {
				if !strings.HasPrefix(body, "host_x 1\n") {
					t.Fatalf("the host's own lines are gone:\n%s", body)
				}
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("/metrics never had %s:\n%s", want, body)
	}
	wait(`unheaded_service_ready{service="huginn"} 1`)
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	wait(`unheaded_service_ready{service="huginn"} 0`)
}
