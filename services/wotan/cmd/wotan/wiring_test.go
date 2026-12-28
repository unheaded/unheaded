// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"unheaded/pkg/auth/authtest"
	"unheaded/pkg/crypto/mlsig/mlsigtest"
	"unheaded/pkg/wotansig"
	"unheaded/services/wotan/internal/api"
	"unheaded/services/wotan/internal/metrics"
	"unheaded/services/wotan/internal/room"
	chatpb "unheaded/services/wotan/proto"
)

// Every bound a flag names is set on the managers main uses.
func TestNewManagers_BoundsAreSet(t *testing.T) {
	rooms, members := newManagers(Config{BufferSize: 5, BufferBytes: 1000, BufferTotal: 1500, MaxRooms: 3, RoomQuota: 2, MaxMembers: 2},
		func(topic string) bool { return topic == "config.x" })
	room := func(who, id string) error { _, err := rooms.CreateAs(who, id, id); return err }
	if err := room("a", "config.x"); err != nil {
		t.Fatal(err)
	}
	if err := room("a", "logs"); err != nil {
		t.Fatal(err)
	}
	if room("a", "third") == nil {
		t.Error("room-quota: one caller made a third room")
	}
	if err := room("b", "small"); err != nil {
		t.Fatal(err)
	}
	if room("c", "fourth") == nil {
		t.Error("max-rooms: a fourth room was made")
	}

	send := func(id string, n, size int) int {
		r, err := rooms.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		for range n {
			r.SendMessage(uuid.New(), strings.Repeat("x", size))
		}
		return len(r.GetMessages())
	}
	if got := send("small", 7, 1); got != 5 {
		t.Errorf("buffer-size: %d messages held, want 5", got)
	}
	if got := send("logs", 4, 400); got != 2 {
		t.Errorf("buffer-bytes: %d messages of 400 held, want 2", got)
	}
	signed := send("config.x", 2, 400)
	if signed != 2 {
		t.Fatalf("config.x holds %d, want 2", signed)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go enforceBufferTotal(ctx, metrics.Initialize("wotan_test_bounds"), rooms)
	deadline := time.Now().Add(20 * time.Second)
	for {
		total := 0
		for _, r := range rooms.List() {
			total += r.Buffer.Footprint()
		}
		if total <= 1500 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("buffer-bytes-total: the rooms hold %d bytes, want at most 1500", total)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := send("config.x", 0, 0); got != signed {
		t.Errorf("a signed topic lost messages to the total: %d held, want %d", got, signed)
	}

	for i, want := range []bool{true, true, false} {
		if _, err := members.RequestJoin("logs", fmt.Sprint(i), "", time.Minute); (err == nil) != want {
			t.Errorf("max-members: member %d: %v", i+1, err)
		}
	}
}

// A started Wotan holds gRPC callers to the topic file: who may publish and
// read what, what must be signed, who is approved at once. Its gRPC services
// are set up in main, so the packages' own tests do not show it.
func TestAuthE2E_ARunningWotanHoldsTheRules(t *testing.T) {
	f := authtest.New(t, "wotan", "timeguru", "kanban-app", "akira")
	g, data := freePort(t), t.TempDir()
	file := topicFile(t, `topics:
  auto_approve: [timeguru, kanban-app]
  signed_prefixes:
    - prefix: "a.signed."
      keys: []
  permissions:
    mode: enforce
    unlisted: deny
    services:
      timeguru:
        subscribe: ["other.*"]
        publish: ["a.*", "a.signed.x", "config.x", "drift.x"]
      kanban-app:
        subscribe: ["a.*"]
      akira:
        publish: ["a.*"]
`)
	h := freePort(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestMainProcess$")
	cmd.Env = append(os.Environ(), "AUTH_ENABLED=true", "AUTH_ALLOW_CALLERS=timeguru,kanban-app,akira", "AUTH_TRUST_DIR="+f.Trust,
		"WOTAN_TOPIC_CONFIG="+file,
		fmt.Sprintf("WOTAN_TEST_MAIN_ARGS=-bind 127.0.0.1 -http-port %d -grpc-port %d -store-type wal -store-data-dir %s", h, g, data))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })

	conn, err := grpc.NewClient(fmt.Sprintf("127.0.0.1:%d", g), grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.WaitForReady(true)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	as := func(who string) context.Context {
		return metadata.AppendToOutgoingContext(ctx, "authorization", f.Bearer(who, "wotan"))
	}
	topics := chatpb.NewTopicStreamClient(conn)
	publish := func(who, topic string) error {
		_, err := topics.PublishTopic(as(who), &chatpb.TopicPublishRequest{Topic: topic, Payload: []byte("kept-" + who)})
		return err
	}
	read := func(who, pattern string) (*chatpb.TopicEvent, error) {
		st, err := topics.StreamTopics(as(who), &chatpb.TopicStreamRequest{TopicPattern: pattern, DisplayName: who})
		if err != nil {
			return nil, err
		}
		return st.Recv()
	}

	if err := publish("timeguru", "a.b"); err != nil {
		t.Fatalf("a permitted publish: %v", err)
	}
	for _, c := range []struct {
		who, topic, what string
		want             codes.Code
	}{
		{"timeguru", "b.c", "a topic not on its list", codes.PermissionDenied},
		{"kanban-app", "a.b", "no publish list", codes.PermissionDenied},
		{"akira", "a.b", "permitted but not approved", codes.PermissionDenied},
		{"timeguru", "config.x", "unsigned", codes.InvalidArgument},
		{"timeguru", "drift.x", "unsigned", codes.InvalidArgument},
		{"timeguru", "a.signed.x", "unsigned, by the topic file", codes.InvalidArgument},
	} {
		if err := publish(c.who, c.topic); status.Code(err) != c.want {
			t.Errorf("%s publishes %s (%s): %v, want %v", c.who, c.topic, c.what, err, c.want)
		}
	}

	if _, err := read("timeguru", "b.*"); status.Code(err) != codes.PermissionDenied {
		t.Errorf("timeguru reads b.*: %v, want PermissionDenied", err)
	}
	ev, err := read("kanban-app", "a.*")
	if err != nil || string(ev.Payload) != "kept-timeguru" {
		t.Fatalf("kanban-app reads a.*: %v, %v", ev, err)
	}
	// A topic is also a room: a member of one reads no other through the chat
	// service.
	room, err := chatpb.NewChatStreamClient(conn).StreamMessages(as("timeguru"), &chatpb.StreamRequest{MemberId: ev.SenderId, RoomId: "b.c"})
	if err == nil {
		_, err = room.Recv()
	}
	if status.Code(err) != codes.PermissionDenied {
		t.Errorf("timeguru reads the room b.c: %v, want PermissionDenied", err)
	}

	// What came over gRPC is in the store too.
	kept := false
	_ = filepath.WalkDir(data, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := os.ReadFile(p)
			kept = kept || bytes.Contains(b, []byte("kept-timeguru"))
		}
		return nil
	})
	if !kept {
		t.Error("a message published over gRPC is not in the message log")
	}

	// The bound on all rooms is looked after while it runs: the loop that
	// holds it also sets this gauge.
	footprint := regexp.MustCompile(`(?m)^\S*room_buffers_footprint_bytes [1-9]`)
	for {
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/metrics", h))
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if footprint.Match(body) {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("/metrics shows no footprint of the rooms")
		}
		time.Sleep(50 * time.Millisecond)
	}

	// SIGHUP: a permission taken out of the topic file ends.
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	b = bytes.Replace(b, []byte(`publish: ["a.*", "a.signed.x"`), []byte(`publish: ["a.signed.x"`), 1)
	if err := os.WriteFile(file, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	for err = publish("timeguru", "a.b"); err == nil; err = publish("timeguru", "a.b") {
		time.Sleep(20 * time.Millisecond)
	}
	if status.Code(err) != codes.PermissionDenied {
		t.Errorf("after SIGHUP: %v, want PermissionDenied", err)
	}
}

// A signed message is taken once, also across a crash of Wotan, when the
// message log is on. In memory only (the default) a restart forgets it: the
// wiki says so, and this test shows it.
func TestRestart_ASignatureIsUsedOnce(t *testing.T) {
	key := wotansig.NewTopicSigner(mlsigtest.NewKey(t))
	file := topicFile(t, "topics:\n  auto_approve: [service]\n  legacy_display_names: [service]\n  signing_keys: [\""+base64.StdEncoding.EncodeToString(key.PublicKey())+"\"]\n")
	for _, c := range []struct {
		name, args string
		again      codes.Code
	}{
		{"wal", "-store-type wal -store-data-dir " + t.TempDir(), codes.PermissionDenied},
		{"memory", "", codes.OK},
	} {
		t.Run(c.name, func(t *testing.T) {
			sg, err := key.Sign("config.x", "service", []byte("v1"))
			if err != nil {
				t.Fatal(err)
			}
			req := &chatpb.TopicPublishRequest{Topic: "config.x", Payload: []byte("v1"), Signature: sg.Signature, PublicKey: sg.PublicKey, Algorithm: sg.Algorithm, SignedAtUnixMs: sg.SignedAtUnixMs}
			// run starts Wotan, publishes req and kills Wotan.
			run := func() error {
				h, g := freePort(t), freePort(t)
				cmd := exec.Command(os.Args[0], "-test.run=^TestMainProcess$")
				cmd.Env = append(os.Environ(), "AUTH_ENABLED=false", "WOTAN_TOPIC_CONFIG="+file,
					fmt.Sprintf("WOTAN_TEST_MAIN_ARGS=-bind 127.0.0.1 -http-port %d -grpc-port %d %s", h, g, c.args))
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
				conn, err := grpc.NewClient(fmt.Sprintf("127.0.0.1:%d", g), grpc.WithTransportCredentials(insecure.NewCredentials()),
					grpc.WithDefaultCallOptions(grpc.WaitForReady(true)))
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = conn.Close() }()
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				_, err = chatpb.NewTopicStreamClient(conn).PublishTopic(ctx, req)
				return err
			}
			if err := run(); err != nil {
				t.Fatalf("the first time: %v", err)
			}
			if err := run(); status.Code(err) != c.again {
				t.Errorf("the same message after a restart: %v, want %v", err, c.again)
			}
		})
	}
}

// Every topic the shipped topic file has signed is evicted from last, and
// alone over the budget it is held to it, counted.
func TestSignedTopics_EvictedLastAndBounded(t *testing.T) {
	cfg, err := api.LoadTopicConfig("../../../../configs/wotan.yaml")
	if err != nil {
		t.Fatal(err)
	}
	signed := []string{"config.x", "drift.x", "audit.x", "alerts.critical", "system.health.consensus", "system.health.remediate"}
	const budget = 20000
	rooms, _ := newManagers(Config{BufferSize: 100, BufferTotal: budget}, cfg.RequiresSignature)
	send := func(id string, n int) *room.Room {
		r, err := rooms.Create(id, id)
		if err != nil {
			t.Fatal(err)
		}
		for range n {
			r.SendMessage(uuid.New(), strings.Repeat("x", 800))
		}
		return r
	}
	for _, id := range signed {
		send(id, 3)
	}
	send("logs.x", 1)
	rooms.EnforceTotal()
	for _, id := range signed {
		if r := send(id, 0); r.Buffer.Count() != 3 {
			t.Errorf("%s holds %d messages of 3 while logs.x had one to give", id, r.Buffer.Count())
		}
	}

	send("audit.x", 50)
	m := metrics.Initialize("wotan_test_signed_loss")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go enforceBufferTotal(ctx, m, rooms)
	for end := time.Now().Add(20 * time.Second); m.RoomBufferSignedLost.Value() == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("signed topics alone over the budget: no loss is counted")
		}
	}
	total := 0
	for _, r := range rooms.List() {
		total += r.Buffer.Footprint()
	}
	if total > budget {
		t.Errorf("the rooms hold %d bytes, want at most %d", total, budget)
	}
	if r := send("alerts.critical", 0); r.Buffer.Count() != 3 {
		t.Errorf("alerts.critical holds %d messages of 3: the largest topic is the one to give", r.Buffer.Count())
	}
}

// main hands the rooms the topic file's list, not the built-in prefixes alone.
func TestMain_EvictionKnowsTheTopicFilesSignedPrefixes(t *testing.T) {
	key := wotansig.NewTopicSigner(mlsigtest.NewKey(t))
	file := topicFile(t, "topics:\n  auto_approve: [service]\n  legacy_display_names: [service]\n  signed_prefixes:\n    - prefix: \"audit.\"\n      keys: [\""+
		base64.StdEncoding.EncodeToString(key.PublicKey())+"\"]\n")
	h, g := freePort(t), freePort(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestMainProcess$")
	cmd.Env = append(os.Environ(), "AUTH_ENABLED=false", "WOTAN_TOPIC_CONFIG="+file,
		fmt.Sprintf("WOTAN_TEST_MAIN_ARGS=-bind 127.0.0.1 -http-port %d -grpc-port %d", h, g))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	conn, err := grpc.NewClient(fmt.Sprintf("127.0.0.1:%d", g), grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.WaitForReady(true)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	sg, err := key.Sign("audit.x", "service", []byte("v1"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := chatpb.NewTopicStreamClient(conn).PublishTopic(ctx, &chatpb.TopicPublishRequest{Topic: "audit.x", Payload: []byte("v1"),
		Signature: sg.Signature, PublicKey: sg.PublicKey, Algorithm: sg.Algorithm, SignedAtUnixMs: sg.SignedAtUnixMs}); err != nil {
		t.Fatal(err)
	}
	held := regexp.MustCompile(`(?m)^\S*room_buffers_signed_footprint_bytes [1-9]`)
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/metrics", h))
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if held.Match(body) {
			return
		}
		if time.Now().After(end) {
			t.Fatal("audit.x is not among the topics evicted from last")
		}
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().(*net.TCPAddr).Port
}
