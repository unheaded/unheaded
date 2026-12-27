// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package grpc

import (
	"context"
	"fmt"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"unheaded/services/wotan/internal/member"
	"unheaded/services/wotan/internal/room"
	"unheaded/services/wotan/internal/wotan"
	chatpb "unheaded/services/wotan/proto"
)

func publishN(t *testing.T, svc *TopicService, topic string, n int) {
	t.Helper()
	for range n {
		if _, err := svc.PublishTopic(context.Background(), &chatpb.TopicPublishRequest{Topic: topic, Payload: []byte("x")}); err != nil {
			t.Errorf("publish: %v", err)
			return
		}
	}
}

// What is published while a client reads a long replay reaches it, once and
// in order. The live subscriptions used to be open during the replay with a
// buffer of 100 each: the rest was dropped, and since a dropped seq is below
// the client's cursor, no reconnect fetched it.
func TestStreamTopics_NothingLostDuringALongReplay(t *testing.T) {
	const held, during, live = 300, 1000, 20
	const all = held + 2*during + live
	svc := NewTopicService(room.NewManager(5000), member.NewManager(), wotan.NewWotan())
	publishN(t, svc, "long.replay", held)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	stream := newMockTopicStream(ctx)
	var next int64
	stream.sendFunc = func(ev *chatpb.TopicEvent) error {
		if ev.Seq != next+1 {
			return fmt.Errorf("seq %d after %d", ev.Seq, next)
		}
		next = ev.Seq
		switch next {
		case 1, held + 1: // in the first round and in the next
			publishN(t, svc, "long.replay", during)
		case held + 2*during:
			go func() {
				waitSubs(t, svc, 1)
				publishN(t, svc, "long.replay", live)
			}()
		case all:
			cancel()
		}
		return nil
	}
	err := svc.StreamTopics(&chatpb.TopicStreamRequest{TopicPattern: "long.*"}, stream)
	if next != all || status.Code(err) != codes.Canceled {
		t.Fatalf("got 1..%d, want 1..%d (%v)", next, all, err)
	}
}

// What is published during the last, short round of the replay came before
// the live subscriptions, and is sent all the same.
func TestStreamTopics_NothingLostBeforeTheSubscriptions(t *testing.T) {
	const held, during = 3, 10
	svc := setupTopicService()
	publishN(t, svc, "short.replay", held)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	stream := newMockTopicStream(ctx)
	var got []int64
	stream.sendFunc = func(ev *chatpb.TopicEvent) error {
		got = append(got, ev.Seq)
		switch len(got) {
		case 1:
			publishN(t, svc, "short.replay", during)
		case held + during:
			cancel()
		}
		return nil
	}
	_ = svc.StreamTopics(&chatpb.TopicStreamRequest{TopicPattern: "short.*"}, stream)
	for i, seq := range got {
		if seq != int64(i+1) {
			t.Fatalf("got %v, want 1..%d in order", got, held+during)
		}
	}
	if len(got) != held+during {
		t.Fatalf("got %v, want 1..%d", got, held+during)
	}
}

// A message published while the stream opens its subscriptions is in the
// ring and in a subscription: it is sent once. The client cannot tell a
// second copy from a restart (streamCursor).
func TestStreamTopics_NoMessageTwiceWhileOpening(t *testing.T) {
	const topics = 300
	svc := setupTopicService()
	for i := range topics {
		publishN(t, svc, fmt.Sprintf("open.%d", i), 1)
	}
	pubCtx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; pubCtx.Err() == nil; i++ {
			publishN(t, svc, fmt.Sprintf("open.%d", i%topics), 1)
		}
	}()
	defer func() { stop(); <-done }()

	for range 5 {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		stream := newMockTopicStream(ctx)
		seen := map[int64]bool{}
		var twice []int64
		stream.sendFunc = func(ev *chatpb.TopicEvent) error {
			if seen[ev.Seq] {
				twice = append(twice, ev.Seq)
			}
			seen[ev.Seq] = true
			if svc.wotan.GetTotalSubscriptions() == topics && len(seen) > 3*topics {
				cancel()
			}
			return nil
		}
		_ = svc.StreamTopics(&chatpb.TopicStreamRequest{TopicPattern: "open.*"}, stream)
		cancel()
		if len(twice) != 0 {
			t.Fatalf("%d messages sent twice, the first with seq %d", len(twice), twice[0])
		}
		if len(seen) <= topics {
			t.Fatalf("only %d messages: nothing was published while the stream opened", len(seen))
		}
	}
}

// A signed publish refused for want of a room is not used up: the same
// message is taken once there is room. Its signature used to be recorded
// before the room was made, so the retry was refused as a replay.
func TestPublishTopic_RefusedForRoomMayBeSentAgain(t *testing.T) {
	f := newDriftFixture(t)
	f.rooms.SetMaxRooms(1)
	publishN(t, f.svc, "logs.n1", 1)
	req := signedReq(t, f.driftKey, "drift.detected.n1", "heimdall-n1", "x")
	if _, err := f.svc.PublishTopic(context.Background(), req); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("past the room cap: %v, want ResourceExhausted", err)
	}
	f.rooms.SetMaxRooms(2)
	if _, err := f.svc.PublishTopic(context.Background(), req); err != nil {
		t.Fatalf("the same message once there is room: %v", err)
	}
	if _, err := f.svc.PublishTopic(context.Background(), req); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("a third time: %v, want PermissionDenied (replay)", err)
	}
}

// Of copies of one signed message that arrive together, one is taken.
func TestPublishTopic_CopiesAtOnceAreOneMessage(t *testing.T) {
	const copies = 16
	f := newDriftFixture(t)
	for round := range 20 {
		req := signedReq(t, f.driftKey, "drift.detected.n1", "heimdall-n1", fmt.Sprint(round))
		start, errs := make(chan struct{}), make(chan error, copies)
		for range copies {
			go func() {
				<-start
				_, err := f.svc.PublishTopic(context.Background(), req)
				errs <- err
			}()
		}
		close(start)
		taken := 0
		for range copies {
			if err := <-errs; err == nil {
				taken++
			} else if status.Code(err) != codes.PermissionDenied {
				t.Fatalf("a copy: %v, want PermissionDenied", err)
			}
		}
		if taken != 1 {
			t.Fatalf("round %d: %d of %d copies were taken", round, taken, copies)
		}
	}
}
