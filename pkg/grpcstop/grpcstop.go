// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package grpcstop ends a gRPC server within a deadline.
package grpcstop

import (
	"context"

	"google.golang.org/grpc"
)

// Within waits for the open calls until ctx ends, then ends them. It
// reports whether they all ended by themselves.
func Within(ctx context.Context, s *grpc.Server) bool {
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.GracefulStop()
	}()
	select {
	case <-done:
		return true
	case <-ctx.Done():
		s.Stop() // GracefulStop returns too
		<-done
		return false
	}
}
