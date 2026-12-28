// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"unheaded/pkg/auth"
	"unheaded/services/wotan/internal/api"
	"unheaded/services/wotan/internal/metrics"
	"unheaded/services/wotan/internal/store"
)

// servingBus is a bus that can take messages: its gRPC listener is open and
// somebody may approve or be approved.
func servingBus(admin bool) *busReady {
	b := &busReady{admin: admin, topics: &api.TopicConfig{}}
	b.grpc.Store(true)
	return b
}

func topicFile(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "wotan.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func topicCfgOf(t *testing.T, body string) *api.TopicConfig {
	t.Helper()
	c, err := api.LoadTopicConfig(topicFile(t, body))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// brokenStore refuses what err says.
type brokenStore struct {
	store.MessageStore
	err error
}

func (b *brokenStore) Push(context.Context, *store.Message) (uuid.UUID, bool, error) {
	return uuid.Nil, false, b.err
}

// /ready says whether the bus can take a message; /health goes on saying
// that the process answers, which is what the container's check reads.
func TestReadySaysWhetherTheBusTakesAMessage(t *testing.T) {
	s := newTestAPIServer(t)
	b := &busReady{topics: topicCfgOf(t, "topics:\n  auto_approve: [timeguru]\n")}
	mux := setupHTTPRoutes(s, b, metrics.Initialize("wotan_test_ready"))
	get := func(path string) (int, string) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec.Code, rec.Body.String()
	}
	want := func(what string, code int, text string) {
		t.Helper()
		got, body := get("/ready")
		if got != code || !strings.Contains(body, text) {
			t.Errorf("%s: /ready = %d %s, want %d with %q", what, got, body, code, text)
		}
		if h, _ := get("/health"); h != http.StatusOK {
			t.Errorf("%s: /health = %d, want 200: a container is judged by it", what, h)
		}
	}
	want("before the gRPC listener", 503, "gRPC")
	b.grpc.Store(true)
	want("serving", 200, "ready")

	broken := &brokenStore{err: errors.New("no space left on device")}
	b.store = &watchedStore{MessageStore: broken}
	want("a store nobody has written to", 200, "ready")
	push := func() { _, _, _ = b.store.Push(context.Background(), &store.Message{}) }
	push()
	want("the store refused a message", 503, "store")
	broken.err = store.ErrInvalidMessage
	push()
	want("an invalid message says nothing about the store", 503, "store")
	broken.err = nil
	push()
	want("the store took one again", 200, "ready")

	b.draining.Store(true)
	want("stopping", 503, "stopping")
}

// An allowlist with nobody on it admits nobody, unless a person can approve
// through the admin endpoint. A reload that fills it makes the bus ready.
func TestReadyWithNobodyAdmitted(t *testing.T) {
	cfg := topicCfgOf(t, "topics:\n  auto_approve: []\n")
	b := &busReady{topics: cfg}
	b.grpc.Store(true)
	if why := b.why(); !strings.Contains(why, "auto_approve") {
		t.Errorf("why = %q, want the empty list", why)
	}
	b.admin = true
	if why := b.why(); why != "" {
		t.Errorf("with the admin endpoint: %q, want ready", why)
	}
	b.admin = false
	legacy := &busReady{topics: topicCfgOf(t, "topics:\n  legacy_display_names: [old]\n")}
	legacy.grpc.Store(true)
	if why := legacy.why(); why != "" {
		t.Errorf("auth off, a legacy name: %q, want ready", why)
	}
	legacy.identity = true
	if legacy.why() == "" {
		t.Error("auth on, only a legacy name: ready, and nobody is admitted")
	}
	if _, err := cfg.Reload(topicFile(t, "topics:\n  auto_approve: [timeguru]\n")); err != nil {
		t.Fatal(err)
	}
	if why := b.why(); why != "" {
		t.Errorf("after the reload: %q, want ready", why)
	}
}

// The real log on disk behind the watcher: a write it takes is a yes, a
// closed one a no.
func TestWatchedStoreOverTheWAL(t *testing.T) {
	inner, err := openMessageStore("wal", t.TempDir(), 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := &watchedStore{MessageStore: inner}
	msg := &store.Message{ID: uuid.New(), CreatorID: uuid.New(), RoomID: "r", Content: "x", Timestamp: time.Now()}
	if _, _, err := s.Push(context.Background(), msg); err != nil || s.failed.Load() {
		t.Fatalf("a good write: %v, failed %v", err, s.failed.Load())
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Push(context.Background(), msg); err == nil || !s.failed.Load() {
		t.Fatalf("a write to a closed log: %v, failed %v", err, s.failed.Load())
	}
}

// TestMainProcess is main itself, for TestReadyOfARunningWotan.
func TestMainProcess(t *testing.T) {
	args := os.Getenv("WOTAN_TEST_MAIN_ARGS")
	if args == "" {
		t.Skip("run by TestReadyOfARunningWotan")
	}
	os.Args = append([]string{"wotan"}, strings.Fields(args)...)
	if os.Getenv("WOTAN_TEST_NO_WRITES") != "" {
		// The disk takes nothing: every write to a file is refused.
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{}); err != nil {
			t.Fatal(err)
		}
	}
	main()
}

// main wires it: a started Wotan becomes ready once both listeners are open,
// and one whose allowlist is empty answers and never does.
func TestReadyOfARunningWotan(t *testing.T) {
	storeType := "memory"
	type running struct {
		url, grpc string
		stop      func()
	}
	start := func(topics string, more ...string) running {
		t.Helper()
		port := func() int {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ln.Close() }()
			return ln.Addr().(*net.TCPAddr).Port
		}
		h, g := port(), port()
		cmd := exec.Command(os.Args[0], "-test.run=^TestMainProcess$")
		cmd.Env = append(os.Environ(), "AUTH_ENABLED=false", "WOTAN_TOPIC_CONFIG="+topicFile(t, topics),
			fmt.Sprintf("WOTAN_TEST_MAIN_ARGS=-bind 127.0.0.1 -http-port %d -grpc-port %d -store-type %s -store-data-dir %s", h, g, storeType, t.TempDir()))
		cmd.Env = append(cmd.Env, more...)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		return running{fmt.Sprintf("http://127.0.0.1:%d", h), fmt.Sprintf("127.0.0.1:%d", g), func() { _ = cmd.Process.Signal(syscall.SIGTERM) }}
	}
	answer := func(w running, want string) {
		t.Helper()
		last := "no answer"
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			resp, err := http.Get(w.url + "/ready")
			if err != nil {
				continue
			}
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if last = fmt.Sprint(resp.StatusCode, " ", string(b)); strings.Contains(last, want) {
				return
			}
		}
		t.Fatalf("/ready = %s, want %q", last, want)
	}
	answer(start("topics:\n  auto_approve: [timeguru]\n"), `200 {"status":"ready"}`)
	answer(start("topics:\n  auto_approve: []\n"), "auto_approve is empty")

	// With auth on a self-reported name admits nobody, so a list of those is
	// an empty list.
	keys := t.TempDir()
	if _, err := auth.GenerateKeyPair(keys, "timeguru"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(keys, "timeguru.key")); err != nil { // a trust directory holds public keys alone
		t.Fatal(err)
	}
	answer(start("topics:\n  legacy_display_names: [timeguru]\n", "AUTH_ENABLED=true", "AUTH_ALLOW_CALLERS=timeguru", "AUTH_TRUST_DIR="+keys), "auto_approve is empty")

	// A stop waits for the open streams, and says so meanwhile.
	w := start("topics:\n  auto_approve: [timeguru]\n")
	answer(w, `200 {"status":"ready"}`)
	conn, err := grpc.NewClient(w.grpc, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	stream, err := healthpb.NewHealthClient(conn).Watch(t.Context(), &healthpb.HealthCheckRequest{Service: "wotan"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Recv(); err != nil {
		t.Fatal(err)
	}
	w.stop()
	answer(w, "stopping")

	// The message log refuses its first write: the publish is taken, the
	// message is not kept, and the bus is not ready.
	storeType = "wal"
	w = start("topics:\n  auto_approve: [timeguru]\n", "WOTAN_TEST_NO_WRITES=1")
	answer(w, `200 {"status":"ready"}`)
	post := func(what, body string) []byte {
		t.Helper()
		resp, err := http.Post(w.url+"/api/v1/topics/a.b/"+what, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode/100 != 2 {
			t.Fatalf("%s: %d %s", what, resp.StatusCode, b)
		}
		return b
	}
	var sub struct {
		Subscriber struct {
			ID string `json:"subscriber_id"`
		} `json:"subscriber"`
	}
	if err := json.Unmarshal(post("subscribe", `{"display_name":"timeguru"}`), &sub); err != nil {
		t.Fatal(err)
	}
	post("publish", `{"subscriber_id":"`+sub.Subscriber.ID+`","payload":"keep me"}`)
	answer(w, "the message store refused the last write")
}
