// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"

	"unheaded/pkg/grpcstop"
	chatpb "unheaded/services/wotan/proto"
)

// endlessTopics is a topic stream as TopicService's: it lasts until its
// context ends.
type endlessTopics struct {
	chatpb.UnimplementedTopicStreamServer
}

func (endlessTopics) StreamTopics(_ *chatpb.TopicStreamRequest, s grpc.ServerStreamingServer[chatpb.TopicEvent]) error {
	if err := s.Send(&chatpb.TopicEvent{}); err != nil {
		return err
	}
	<-s.Context().Done()
	return status.Error(codes.Canceled, "client disconnected")
}

// A subscriber holds its stream for as long as it runs, so a stop that waited
// for it never ended: SIGTERM left Wotan running until it was killed.
func TestStopEndsTheSubscribersStreams(t *testing.T) {
	run, stop := context.WithCancel(t.Context())
	defer stop()
	s := grpc.NewServer(endStreamsWith(run))
	chatpb.RegisterTopicStreamServer(s, endlessTopics{})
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

	topics, err := chatpb.NewTopicStreamClient(conn).StreamTopics(t.Context(), &chatpb.TopicStreamRequest{TopicPattern: "a.*"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := topics.Recv(); err != nil {
		t.Fatal(err)
	}
	watch, err := healthpb.NewHealthClient(conn).Watch(t.Context(), &healthpb.HealthCheckRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := watch.Recv(); err != nil {
		t.Fatal(err)
	}

	stop()
	if _, err := topics.Recv(); status.Code(err) != codes.Unavailable {
		t.Errorf("the stream ended with %v, want Unavailable", err)
	}

	// The health watch is still open: the deadline ends it.
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	stopped := make(chan bool, 1)
	go func() { stopped <- grpcstop.Within(ctx, s) }()
	select {
	case clean := <-stopped:
		if clean {
			t.Error("grpcstop.Within says every call ended by itself, and one was open")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("grpcstop.Within waits past its deadline")
	}
}
