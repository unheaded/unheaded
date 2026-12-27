// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package grpc

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	ggrpc "google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"unheaded/pkg/auth"
	"unheaded/pkg/auth/authtest"
	"unheaded/services/wotan/internal/api"
	chatpb "unheaded/services/wotan/proto"
)

// newAuthedChat is a ChatStream server behind real auth, and a client of it.
func newAuthedChat(t *testing.T) (*ChatService, *ggrpc.ClientConn, *authtest.Fixture) {
	t.Helper()
	f := authtest.New(t, "wotan", "timeguru", "captain")
	a, err := auth.NewServiceAuthenticator(f.Config("wotan", "timeguru", "captain"))
	if err != nil {
		t.Fatal(err)
	}
	svc := setupTestService()
	srv := ggrpc.NewServer(AuthServerOptions(a)...)
	chatpb.RegisterChatStreamServer(srv, svc)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	conn, err := ggrpc.NewClient(lis.Addr().String(), ggrpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return svc, conn, f
}

// M2: ChatStream holds a member to its identity as the HTTP room routes do.
// A member id is no secret: every message carries its creator's.
func TestAuthE2E_ChatStreamBoundToCallerMember(t *testing.T) {
	svc, conn, f := newAuthedChat(t)

	rm, err := svc.roomManager.Create("ops", "ops")
	if err != nil {
		t.Fatal(err)
	}
	captain, err := svc.memberManager.EnsureApproved("ops", "captain", "test")
	if err != nil {
		t.Fatal(err)
	}
	rm.SendMessage(captain.ID, "held for the captain")

	first := func(authz string) (*chatpb.MessageEvent, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		st, err := chatpb.NewChatStreamClient(conn).StreamMessages(withToken(ctx, authz), &chatpb.StreamRequest{
			MemberId: captain.ID.String(),
			RoomId:   "ops",
			Since:    timestamppb.New(time.Now().Add(-time.Hour)),
		})
		if err != nil {
			return nil, err
		}
		return st.Recv()
	}

	if ev, err := first(f.Bearer("timeguru", "wotan")); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("timeguru streaming as captain: event %v, err %v, want PermissionDenied", ev, err)
	}
	ev, err := first(f.Bearer("captain", "wotan"))
	if err != nil {
		t.Fatalf("captain streaming as itself: %v", err)
	}
	if ev.GetContent() != "held for the captain" {
		t.Fatalf("captain's first event = %q", ev.GetContent())
	}
}

// ChatStream streams rooms, and a topic's room is its name: a member approved
// on one topic must not stream the others past topics.permissions (FND-043).
func TestAuthE2E_ChatStreamHoldsToTopicPermissions(t *testing.T) {
	svc, conn, f := newAuthedChat(t)
	path := filepath.Join(t.TempDir(), "wotan.yaml")
	yml := "topics:\n  permissions:\n    services:\n      timeguru: {subscribe: [alerts.critical]}\n"
	if err := os.WriteFile(path, []byte(yml), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := api.LoadTopicConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	svc.Permissions = cfg
	mbr, err := svc.memberManager.EnsureApproved("alerts.critical", "timeguru", "test")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"alerts.critical", "alerts.disk"} {
		rm, err := svc.roomManager.Create(name, name)
		if err != nil {
			t.Fatal(err)
		}
		rm.SendMessage(mbr.ID, "held in "+name)
	}
	first := func(room string) (*chatpb.MessageEvent, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		st, err := chatpb.NewChatStreamClient(conn).StreamMessages(withToken(ctx, f.Bearer("timeguru", "wotan")), &chatpb.StreamRequest{
			MemberId: mbr.ID.String(),
			RoomId:   room,
			Since:    timestamppb.New(time.Now().Add(-time.Hour)),
		})
		if err != nil {
			return nil, err
		}
		return st.Recv()
	}
	if ev, err := first("alerts.disk"); status.Code(err) != codes.PermissionDenied {
		t.Errorf("alerts.disk: event %v, err %v, want PermissionDenied", ev, err)
	}
	if ev, err := first("alerts.critical"); err != nil || ev.GetContent() != "held in alerts.critical" {
		t.Errorf("alerts.critical: event %v, err %v, want the held message", ev, err)
	}
}
