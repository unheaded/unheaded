// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// endStreamsWith ends every subscriber's stream when stop ends. A topic or
// room stream lasts as long as its client wants it, so a stop that waits for
// them (GracefulStop) would wait for ever; the client is told Unavailable and
// joins again. grpc.health.v1's Watch is left alone: it ends with its client
// or at the shutdown deadline.
func endStreamsWith(stop context.Context) grpc.ServerOption {
	return grpc.ChainStreamInterceptor(func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, h grpc.StreamHandler) error {
		if strings.HasPrefix(info.FullMethod, "/grpc.health.v1.") {
			return h(srv, ss)
		}
		ctx, cancel := context.WithCancel(ss.Context())
		defer cancel()
		defer context.AfterFunc(stop, cancel)()
		err := h(srv, stoppableStream{ss, ctx})
		if stop.Err() != nil && ss.Context().Err() == nil {
			return status.Error(codes.Unavailable, "wotan is stopping")
		}
		return err
	})
}

type stoppableStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s stoppableStream) Context() context.Context { return s.ctx }

// stopGRPC waits for the open calls until ctx ends, then ends them. It
// reports whether they all ended by themselves.
func stopGRPC(ctx context.Context, s *grpc.Server) bool {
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
