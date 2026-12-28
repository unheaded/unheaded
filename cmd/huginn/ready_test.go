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
	"sync/atomic"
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
	t.Setenv(httputil.EnvReadyCheckInterval, "1s")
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
		deadline := time.Now().Add(10 * time.Second)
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

// What huginn owes follows its configuration: a sink that is switched on is
// pushed to at its interval, and then the push is part of readiness.
func TestNewDelivery(t *testing.T) {
	cfg := defaultConfig()
	cfg.Sinks.VictoriaMetrics.URL = "http://127.0.0.1:8428/"
	cfg.Sinks.VictoriaMetrics.PushInterval = duration{10 * time.Second}
	cfg.TextfileDir = "/var/lib/unheaded/textfile"
	d, err := newDelivery(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if d.pushEvery != 10*time.Second || d.pushURL != "http://127.0.0.1:8428/api/v1/import/prometheus" || d.textfileDir != cfg.TextfileDir {
		t.Errorf("delivery %+v: want a push every 10s to the import endpoint, and the textfile directory", d)
	}
	if d.ready(time.Now()) {
		t.Error("a huginn that pushes is ready before anything was taken: the push leg is not checked")
	}

	off := cfg
	off.Sinks.VictoriaMetrics.Enabled = false
	if d, err := newDelivery(off); err != nil || d.pushEvery != 0 {
		t.Errorf("sink switched off: %+v %v, want no push owed", d, err)
	}
	nowhere := cfg
	nowhere.Sinks.VictoriaMetrics.URL = ""
	if d, err := newDelivery(nowhere); err != nil || d.pushEvery != 0 {
		t.Errorf("no URL: %+v %v, want no push owed", d, err)
	}
	never := cfg
	never.Sinks.VictoriaMetrics.PushInterval = duration{0}
	if _, err := newDelivery(never); err == nil || !strings.Contains(err.Error(), "push_interval") {
		t.Errorf("push_interval 0 with the sink on: %v, want a refusal that names the key", err)
	}
}

// The loop that pushes is the one that says a push was taken, and only then:
// a VictoriaMetrics that answers 503 leaves huginn not ready, a 204 makes it
// ready, and 503 again makes it not ready once three periods have passed.
func TestPushLoopRecordsOnlyWhatWasTaken(t *testing.T) {
	var status atomic.Int64
	status.Store(http.StatusServiceUnavailable)
	var got atomic.Int64
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Add(1)
		w.WriteHeader(int(status.Load()))
	}))
	defer vm.Close()
	d := &delivery{pushEvery: 10 * time.Millisecond, pushURL: vm.URL}
	var complaints atomic.Int64
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		d.pushLoop(ctx, vm.Client(), func() string { return "x 1\n" }, func(err error) {
			if err == nil {
				t.Error("a complaint with no error")
			}
			complaints.Add(1)
		})
		close(done)
	}()
	wait := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if cond() {
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
		t.Fatalf("never: %s", what)
	}
	wait("five pushes refused", func() bool { return got.Load() >= 5 })
	if d.ready(time.Now()) {
		t.Fatal("ready though VictoriaMetrics answered 503 to every push")
	}
	if complaints.Load() == 0 {
		t.Error("a refused push was not reported")
	}

	status.Store(http.StatusNoContent)
	wait("ready once a push is taken", func() bool { return d.ready(time.Now()) })

	status.Store(http.StatusServiceUnavailable)
	wait("not ready again, three periods after the last push that was taken", func() bool { return !d.ready(time.Now()) })

	cancel()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the loop did not stop with its context")
	}
	n := got.Load()
	time.Sleep(50 * time.Millisecond)
	if got.Load() != n {
		t.Error("a push after the loop's context ended")
	}

	// No sink: nothing is pushed and the loop does not spin.
	idle := &delivery{}
	idle.pushLoop(context.Background(), vm.Client(), func() string { return "" }, func(error) {})
	if got.Load() != n {
		t.Error("a delivery with no sink pushed")
	}
}
