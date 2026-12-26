// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package grpcstop

import (
	"context"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

func TestWithinIsBounded(t *testing.T) {
	for _, open := range []bool{false, true} {
		s := grpc.NewServer()
		healthpb.RegisterHealthServer(s, health.NewServer())
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go func() { _ = s.Serve(ln) }()
		t.Cleanup(s.Stop)
		conn, err := grpc.NewClient(ln.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		limit := time.Minute
		if open {
			limit = 200 * time.Millisecond
			watch, err := healthpb.NewHealthClient(conn).Watch(t.Context(), &healthpb.HealthCheckRequest{})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := watch.Recv(); err != nil {
				t.Fatal(err)
			}
		}
		ctx, cancel := context.WithTimeout(t.Context(), limit)
		defer cancel()
		stopped := make(chan bool, 1)
		go func() { stopped <- Within(ctx, s) }()
		select {
		case clean := <-stopped:
			if clean == open {
				t.Errorf("a call open %v: Within says %v", open, clean)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("a call open %v: Within waits past its deadline", open)
		}
	}
}
