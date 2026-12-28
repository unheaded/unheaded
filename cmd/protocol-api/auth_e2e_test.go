// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package main

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"unheaded/pkg/auth"
	"unheaded/pkg/auth/authtest"
	pb "unheaded/proto/unheaded/v1"
)

// S-IRON-GATE Phase 6 (Steps 179-182, protocol-api): writes and reads need a
// service token from an allowlisted caller (unheaded-cli); /health stays open.
func TestAuthE2E_ProtocolAPI(t *testing.T) {
	f := authtest.New(t, "protocol-api", "unheaded-cli", "kanban-app")
	h, err := newRESTHandler(f.Config("protocol-api", "unheaded-cli"))
	if err != nil {
		t.Fatal(err)
	}
	const write, body = "/api/v1/monad/validate", `{"header":"AA=="}`

	if c := authtest.Code(h, http.MethodGet, "/health", "", ""); c != http.StatusOK {
		t.Errorf("GET /health anonymous: %d, want 200", c)
	}
	if c := authtest.Code(h, http.MethodPost, write, body, ""); c != http.StatusUnauthorized {
		t.Errorf("POST %s anonymous: %d, want 401", write, c)
	}
	if c := authtest.Code(h, http.MethodGet, "/api/v1/flows", "", ""); c != http.StatusUnauthorized {
		t.Errorf("GET /api/v1/flows anonymous: %d, want 401", c)
	}
	if c := authtest.Code(h, http.MethodPost, write, body, f.Bearer("unheaded-cli", "protocol-api")); !authtest.Authorized(c) {
		t.Errorf("POST %s as unheaded-cli: %d, want past auth", write, c)
	}
	if c := authtest.Code(h, http.MethodPost, write, body, f.StrangerBearer("unheaded-cli", "protocol-api")); c != http.StatusUnauthorized {
		t.Errorf("POST %s with a key trust.d lacks: %d, want 401", write, c)
	}
	if c := authtest.Code(h, http.MethodPost, write, body, f.Bearer("kanban-app", "protocol-api")); c != http.StatusForbidden {
		t.Errorf("POST %s as trusted, not allowlisted kanban-app: %d, want 403", write, c)
	}
	if c := authtest.Code(h, http.MethodPost, write, body, f.Bearer("unheaded-cli", "monad")); c != http.StatusForbidden {
		t.Errorf("POST %s with a token for another audience: %d, want 403", write, c)
	}
}

// The gRPC listener takes the same tokens in "authorization" metadata.
func TestAuthE2E_ProtocolAPIGRPC(t *testing.T) {
	f := authtest.New(t, "protocol-api", "unheaded-cli", "kanban-app")
	ic, _, err := grpcInterceptors(f.Config("protocol-api", "unheaded-cli"))
	if err != nil {
		t.Fatal(err)
	}
	call := func(authz string) codes.Code {
		ctx := context.Background()
		if authz != "" {
			ctx = metadata.NewIncomingContext(ctx, metadata.Pairs("authorization", authz))
		}
		_, err := ic(ctx, nil, &grpc.UnaryServerInfo{FullMethod: "/unheaded.v1.WotanService/Write"},
			func(context.Context, interface{}) (interface{}, error) { return "ok", nil })
		return status.Code(err)
	}
	if c := call(""); c != codes.Unauthenticated {
		t.Errorf("gRPC anonymous: %v, want Unauthenticated", c)
	}
	if c := call(f.Bearer("unheaded-cli", "protocol-api")); c != codes.OK {
		t.Errorf("gRPC as unheaded-cli: %v, want OK", c)
	}
	if c := call(f.Bearer("kanban-app", "protocol-api")); c != codes.PermissionDenied {
		t.Errorf("gRPC as not allowlisted kanban-app: %v, want PermissionDenied", c)
	}
}

// A key that may only read could write over gRPC while REST refused it.
func TestAuthE2E_ProtocolAPIGRPCWriteNeedsAWriteRole(t *testing.T) {
	f := authtest.New(t, "protocol-api")
	cfg := f.Config("protocol-api")
	path := filepath.Join(t.TempDir(), "keys.json")
	store, err := auth.NewFileAPIKeyStore(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.APIKeyStore = "file:" + path
	keys := map[string]string{}
	for _, role := range []string{auth.RoleObserver, auth.RoleOperator} {
		k, _, err := store.Create(context.Background(), "k-"+role, role, time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		keys[role] = k
	}
	ic, _, err := grpcInterceptors(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		role, method string
		want         codes.Code
	}{
		{auth.RoleObserver, pb.WotanService_Read_FullMethodName, codes.OK},
		{auth.RoleObserver, pb.WotanService_Write_FullMethodName, codes.PermissionDenied},
		{auth.RoleObserver, pb.FlowService_Inject_FullMethodName, codes.PermissionDenied},
		{auth.RoleOperator, pb.WotanService_Write_FullMethodName, codes.OK},
		{auth.RoleOperator, pb.FlowService_Inject_FullMethodName, codes.OK},
	} {
		ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("authorization", "Bearer "+keys[tc.role]))
		_, err := ic(ctx, nil, &grpc.UnaryServerInfo{FullMethod: tc.method},
			func(context.Context, interface{}) (interface{}, error) { return "ok", nil })
		if c := status.Code(err); c != tc.want {
			t.Errorf("%s as %s: %v, want %v", tc.method, tc.role, c, tc.want)
		}
	}
}

// With both set, a good token does not stand in for the key.
func TestAuthE2E_ProtocolAPIGRPCTokenAndKey(t *testing.T) {
	ensureMockMode(t)
	globalAPIKey = "sample"
	f := authtest.New(t, "protocol-api", "unheaded-cli")
	conn := dialTestGRPC(t, f.Config("protocol-api", "unheaded-cli"))
	bearer := f.Bearer("unheaded-cli", "protocol-api")
	for _, tc := range []struct {
		md   metadata.MD
		want codes.Code
	}{
		{metadata.Pairs("authorization", bearer), codes.Unauthenticated},
		{metadata.Pairs("authorization", bearer, apiKeyMetadata, "sample"), codes.OK},
	} {
		if c := streamCode(t, conn, tc.md); c != tc.want {
			t.Errorf("stream with %d credentials: %v, want %v", len(tc.md), c, tc.want)
		}
		_, err := pb.NewSophiaServiceClient(conn).List(metadata.NewOutgoingContext(t.Context(), tc.md), &pb.DictionaryListRequest{})
		if c := status.Code(err); c != tc.want {
			t.Errorf("unary call with %d credentials: %v, want %v", len(tc.md), c, tc.want)
		}
	}
}

func TestAuthE2E_ProtocolAPIRefusesBadConfig(t *testing.T) {
	f := authtest.New(t, "protocol-api")
	cfg := f.Config("protocol-api")
	cfg.TrustDir = ""
	if _, err := newRESTHandler(cfg); err == nil {
		t.Error("auth on with nothing to verify against: no error, want refusal to start")
	}
	if _, _, err := grpcInterceptors(cfg); err == nil {
		t.Error("gRPC: auth on with nothing to verify against: no error, want refusal to start")
	}
}
