// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package grpc

import (
	"context"
	"net"
	"testing"
	"time"

	ggrpc "google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	chatpb "unheaded/services/wotan/proto"
)

// The event Wotan sends for a message is larger than the publish that
// brought it (ids, seq, timestamps). A payload just under the inbound limit
// was taken, and then no stream could carry it: every subscriber's stream
// broke on it, and again on each reconnect, whose replay starts with it.
func TestPublishTopic_RefusesWhatNoStreamCanCarry(t *testing.T) {
	const limit = 4 << 20 // cmd/wotan's MaxRecvMsgSize and MaxSendMsgSize
	svc := setupTopicService()
	srv := ggrpc.NewServer(ggrpc.MaxRecvMsgSize(limit), ggrpc.MaxSendMsgSize(limit))
	chatpb.RegisterTopicStreamServer(srv, svc)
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
	cl := chatpb.NewTopicStreamClient(conn)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	_, err = cl.PublishTopic(ctx, &chatpb.TopicPublishRequest{Topic: "logs.big", Payload: make([]byte, limit-32)})
	if status.Code(err) != codes.InvalidArgument {
		t.Errorf("a payload no event can carry: %v, want InvalidArgument", err)
	}
	// Close under the limit is still a message, and it arrives.
	if _, err := cl.PublishTopic(ctx, &chatpb.TopicPublishRequest{Topic: "logs.big", Payload: make([]byte, limit-4096)}); err != nil {
		t.Fatalf("a payload that fits: %v", err)
	}
	if _, err := cl.PublishTopic(ctx, &chatpb.TopicPublishRequest{Topic: "logs.big", Payload: []byte("after")}); err != nil {
		t.Fatal(err)
	}
	st, err := cl.StreamTopics(ctx, &chatpb.TopicStreamRequest{TopicPattern: "logs.big"})
	if err != nil {
		t.Fatal(err)
	}
	for {
		ev, err := st.Recv()
		if err != nil {
			t.Fatalf("the stream broke before the last message: %v", err)
		}
		if string(ev.Payload) == "after" {
			return
		}
	}
}
