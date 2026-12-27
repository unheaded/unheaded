// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package grpc

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"unheaded/services/wotan/internal/member"
	"unheaded/services/wotan/internal/ringbuffer"
	"unheaded/services/wotan/internal/room"
	"unheaded/services/wotan/internal/wotan"
	chatpb "unheaded/services/wotan/proto"
)

// mockTopicStream implements chatpb.TopicStream_StreamTopicsServer for testing
type mockTopicStream struct {
	ctx      context.Context
	events   []*chatpb.TopicEvent
	mu       sync.Mutex
	sendErr  error
	sendFunc func(*chatpb.TopicEvent) error
}

func newMockTopicStream(ctx context.Context) *mockTopicStream {
	return &mockTopicStream{
		ctx:    ctx,
		events: make([]*chatpb.TopicEvent, 0),
	}
}

func (m *mockTopicStream) Send(event *chatpb.TopicEvent) error {
	if m.sendFunc != nil {
		return m.sendFunc(event)
	}
	if m.sendErr != nil {
		return m.sendErr
	}
	m.mu.Lock()
	m.events = append(m.events, event)
	m.mu.Unlock()
	return nil
}

func (m *mockTopicStream) Context() context.Context     { return m.ctx }
func (m *mockTopicStream) SetHeader(metadata.MD) error  { return nil }
func (m *mockTopicStream) SendHeader(metadata.MD) error { return nil }
func (m *mockTopicStream) SetTrailer(metadata.MD)       {}
func (m *mockTopicStream) SendMsg(any) error            { return nil }
func (m *mockTopicStream) RecvMsg(any) error            { return nil }

func (m *mockTopicStream) getEvents() []*chatpb.TopicEvent {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]*chatpb.TopicEvent, len(m.events))
	copy(cp, m.events)
	return cp
}

// waitUntil polls cond; the deadline is only for a test that fails.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !cond(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Errorf("timed out waiting for %s", what)
			return
		}
	}
}

// waitSubs waits until n topic subscriptions are open.
func waitSubs(t *testing.T, svc *TopicService, n int) {
	t.Helper()
	waitUntil(t, fmt.Sprintf("%d subscriptions", n), func() bool { return svc.wotan.GetTotalSubscriptions() == n })
}

// setupTopicService creates a TopicService with all dependencies
func setupTopicService() *TopicService {
	roomMgr := room.NewManager(100)
	memberMgr := member.NewManager()
	msgWotan := wotan.NewWotan()
	return NewTopicService(roomMgr, memberMgr, msgWotan)
}

// --- NewTopicService tests ---

func TestNewTopicService(t *testing.T) {
	roomMgr := room.NewManager(100)
	memberMgr := member.NewManager()
	msgWotan := wotan.NewWotan()

	svc := NewTopicService(roomMgr, memberMgr, msgWotan)

	if svc == nil {
		t.Fatal("NewTopicService() returned nil")
	}
	if svc.roomManager != roomMgr {
		t.Error("roomManager not set")
	}
	if svc.memberManager != memberMgr {
		t.Error("memberManager not set")
	}
	if svc.wotan != msgWotan {
		t.Error("wotan not set")
	}
}

// --- TopicPing tests ---

func TestTopicPing(t *testing.T) {
	svc := setupTopicService()

	ctx := context.Background()
	resp, err := svc.TopicPing(ctx, &chatpb.TopicPingRequest{})

	if err != nil {
		t.Fatalf("TopicPing() error: %v", err)
	}
	if resp == nil {
		t.Fatal("TopicPing() returned nil")
	}
	if resp.Status != "ok" {
		t.Errorf("Status = %q, want %q", resp.Status, "ok")
	}
	if resp.Timestamp == nil {
		t.Error("Timestamp is nil")
	}
	if resp.ActiveStreams != 0 {
		t.Errorf("ActiveStreams = %d, want 0", resp.ActiveStreams)
	}
	if resp.TotalTopics != 0 {
		t.Errorf("TotalTopics = %d, want 0", resp.TotalTopics)
	}
}

func TestTopicPing_WithData(t *testing.T) {
	svc := setupTopicService()

	// Create some rooms
	svc.roomManager.Create("topic1", "Topic 1")
	svc.roomManager.Create("topic2", "Topic 2")

	resp, err := svc.TopicPing(context.Background(), &chatpb.TopicPingRequest{})
	if err != nil {
		t.Fatalf("TopicPing() error: %v", err)
	}
	if resp.TotalTopics != 2 {
		t.Errorf("TotalTopics = %d, want 2", resp.TotalTopics)
	}
}

// --- TopicService.String tests ---

func TestTopicServiceString(t *testing.T) {
	svc := setupTopicService()
	svc.roomManager.Create("topic1", "Topic 1")

	str := svc.String()
	if str == "" {
		t.Error("String() returned empty")
	}
	expected := "TopicService{topics=1, active_streams=0, subscriptions=0}"
	if str != expected {
		t.Errorf("String() = %q, want %q", str, expected)
	}
}

// --- PublishTopic tests ---

func TestPublishTopic_EmptyTopic(t *testing.T) {
	svc := setupTopicService()

	_, err := svc.PublishTopic(context.Background(), &chatpb.TopicPublishRequest{
		Topic:   "",
		Payload: []byte("data"),
	})

	st, ok := status.FromError(err)
	if !ok {
		t.Fatal("expected gRPC status error")
	}
	if st.Code() != codes.InvalidArgument {
		t.Errorf("code = %v, want InvalidArgument", st.Code())
	}
}

func TestPublishTopic_EmptyPayload(t *testing.T) {
	svc := setupTopicService()

	_, err := svc.PublishTopic(context.Background(), &chatpb.TopicPublishRequest{
		Topic:   "test-topic",
		Payload: []byte{},
	})

	st, ok := status.FromError(err)
	if !ok {
		t.Fatal("expected gRPC status error")
	}
	if st.Code() != codes.InvalidArgument {
		t.Errorf("code = %v, want InvalidArgument", st.Code())
	}
}

func TestPublishTopic_NilPayload(t *testing.T) {
	svc := setupTopicService()

	_, err := svc.PublishTopic(context.Background(), &chatpb.TopicPublishRequest{
		Topic:   "test-topic",
		Payload: nil,
	})

	st, ok := status.FromError(err)
	if !ok {
		t.Fatal("expected gRPC status error")
	}
	if st.Code() != codes.InvalidArgument {
		t.Errorf("code = %v, want InvalidArgument", st.Code())
	}
}

func TestPublishTopic_DefaultSender(t *testing.T) {
	svc := setupTopicService()

	resp, err := svc.PublishTopic(context.Background(), &chatpb.TopicPublishRequest{
		Topic:   "test-topic",
		Payload: []byte("hello world"),
	})

	if err != nil {
		t.Fatalf("PublishTopic() error: %v", err)
	}
	if resp == nil {
		t.Fatal("response is nil")
	}
	if resp.MessageId == "" {
		t.Error("MessageId is empty")
	}
	if resp.Seq <= 0 {
		t.Errorf("Seq = %d, want > 0", resp.Seq)
	}
	if resp.CreatedAt == nil {
		t.Error("CreatedAt is nil")
	}

	// Verify the message ID is a valid UUID
	_, err = uuid.Parse(resp.MessageId)
	if err != nil {
		t.Errorf("MessageId is not a valid UUID: %v", err)
	}
}

func TestPublishTopic_WithSenderID(t *testing.T) {
	svc := setupTopicService()

	// Create and approve a member
	mbr, _ := svc.memberManager.RequestJoin("test-topic", "TestUser", "", 5*time.Minute)
	svc.memberManager.Approve(mbr.ID, "admin")

	resp, err := svc.PublishTopic(context.Background(), &chatpb.TopicPublishRequest{
		Topic:    "test-topic",
		Payload:  []byte("hello"),
		SenderId: mbr.ID.String(),
	})

	if err != nil {
		t.Fatalf("PublishTopic() error: %v", err)
	}
	if resp.MessageId == "" {
		t.Error("MessageId is empty")
	}
}

func TestPublishTopic_InvalidSenderID(t *testing.T) {
	svc := setupTopicService()

	_, err := svc.PublishTopic(context.Background(), &chatpb.TopicPublishRequest{
		Topic:    "test-topic",
		Payload:  []byte("hello"),
		SenderId: "not-a-uuid",
	})

	st, ok := status.FromError(err)
	if !ok {
		t.Fatal("expected gRPC status error")
	}
	if st.Code() != codes.InvalidArgument {
		t.Errorf("code = %v, want InvalidArgument", st.Code())
	}
}

func TestPublishTopic_SenderNotApproved(t *testing.T) {
	svc := setupTopicService()

	// Create member but do NOT approve
	mbr, _ := svc.memberManager.RequestJoin("test-topic", "PendingUser", "", 5*time.Minute)

	_, err := svc.PublishTopic(context.Background(), &chatpb.TopicPublishRequest{
		Topic:    "test-topic",
		Payload:  []byte("hello"),
		SenderId: mbr.ID.String(),
	})

	st, ok := status.FromError(err)
	if !ok {
		t.Fatal("expected gRPC status error")
	}
	if st.Code() != codes.PermissionDenied {
		t.Errorf("code = %v, want PermissionDenied", st.Code())
	}
}

func TestPublishTopic_SenderNotFound(t *testing.T) {
	svc := setupTopicService()

	unknownID := uuid.New()
	_, err := svc.PublishTopic(context.Background(), &chatpb.TopicPublishRequest{
		Topic:    "test-topic",
		Payload:  []byte("hello"),
		SenderId: unknownID.String(),
	})

	st, ok := status.FromError(err)
	if !ok {
		t.Fatal("expected gRPC status error")
	}
	if st.Code() != codes.PermissionDenied {
		t.Errorf("code = %v, want PermissionDenied", st.Code())
	}
}

func TestPublishTopic_SequenceIncreases(t *testing.T) {
	svc := setupTopicService()

	resp1, err := svc.PublishTopic(context.Background(), &chatpb.TopicPublishRequest{
		Topic:   "test-topic",
		Payload: []byte("msg1"),
	})
	if err != nil {
		t.Fatalf("first publish error: %v", err)
	}

	resp2, err := svc.PublishTopic(context.Background(), &chatpb.TopicPublishRequest{
		Topic:   "test-topic",
		Payload: []byte("msg2"),
	})
	if err != nil {
		t.Fatalf("second publish error: %v", err)
	}

	if resp2.Seq <= resp1.Seq {
		t.Errorf("seq did not increase: %d <= %d", resp2.Seq, resp1.Seq)
	}
}

func TestPublishTopic_CreatesRoom(t *testing.T) {
	svc := setupTopicService()

	// Verify room doesn't exist
	_, err := svc.roomManager.Get("new-topic")
	if err == nil {
		t.Fatal("room should not exist yet")
	}

	_, err = svc.PublishTopic(context.Background(), &chatpb.TopicPublishRequest{
		Topic:   "new-topic",
		Payload: []byte("first message"),
	})
	if err != nil {
		t.Fatalf("PublishTopic() error: %v", err)
	}

	// Verify room was created
	rm, err := svc.roomManager.Get("new-topic")
	if err != nil {
		t.Fatalf("room should exist after publish: %v", err)
	}

	msgs := rm.GetMessages()
	if len(msgs) != 1 {
		t.Errorf("room has %d messages, want 1", len(msgs))
	}
	if msgs[0].Content != "first message" {
		t.Errorf("message content = %q, want %q", msgs[0].Content, "first message")
	}
}

// --- StreamTopics tests ---

func TestStreamTopics_EmptyPattern(t *testing.T) {
	svc := setupTopicService()

	ctx := context.Background()
	stream := newMockTopicStream(ctx)

	err := svc.StreamTopics(&chatpb.TopicStreamRequest{
		TopicPattern: "",
	}, stream)

	st, ok := status.FromError(err)
	if !ok {
		t.Fatal("expected gRPC status error")
	}
	if st.Code() != codes.InvalidArgument {
		t.Errorf("code = %v, want InvalidArgument", st.Code())
	}
}

func TestStreamTopics_ContextCanceled(t *testing.T) {
	svc := setupTopicService()

	ctx, cancel := context.WithCancel(context.Background())
	stream := newMockTopicStream(ctx)

	// Cancel immediately so the stream loop exits
	cancel()

	err := svc.StreamTopics(&chatpb.TopicStreamRequest{
		TopicPattern: "*",
		DisplayName:  "test-sub",
	}, stream)

	st, ok := status.FromError(err)
	if !ok {
		t.Fatal("expected gRPC status error")
	}
	if st.Code() != codes.Canceled {
		t.Errorf("code = %v, want Canceled", st.Code())
	}
}

func TestStreamTopics_LiveMessages(t *testing.T) {
	svc := setupTopicService()

	// Pre-create a topic room
	svc.roomManager.Create("events.user", "User Events")

	ctx, cancel := context.WithCancel(context.Background())
	stream := newMockTopicStream(ctx)

	received := make(chan struct{}, 1)
	stream.sendFunc = func(event *chatpb.TopicEvent) error {
		stream.mu.Lock()
		stream.events = append(stream.events, event)
		stream.mu.Unlock()
		select {
		case received <- struct{}{}:
		default:
		}
		cancel()
		return nil
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- svc.StreamTopics(&chatpb.TopicStreamRequest{
			TopicPattern: "events.*",
			DisplayName:  "test-sub",
		}, stream)
	}()

	waitSubs(t, svc, 1)

	// Publish a message to the matching topic
	mbr, _ := svc.memberManager.RequestJoin("events.user", "publisher", "", 5*time.Minute)
	svc.memberManager.Approve(mbr.ID, "admin")

	svc.wotan.PublishMessageCreated(&ringbuffer.Message{
		ID:        uuid.New(),
		CreatorID: mbr.ID,
		RoomID:    "events.user",
		Content:   "user signed up",
		Timestamp: time.Now(),
	})

	err := <-errCh

	st, ok := status.FromError(err)
	if !ok {
		t.Fatal("expected gRPC status error")
	}
	if st.Code() != codes.Canceled {
		t.Errorf("code = %v, want Canceled", st.Code())
	}

	evts := stream.getEvents()
	if len(evts) < 1 {
		t.Fatal("expected at least 1 event")
	}

	// The event should be from the matching topic
	if evts[0].Topic != "events.user" {
		t.Errorf("Topic = %q, want %q", evts[0].Topic, "events.user")
	}
}

func TestStreamTopics_SendErrorOnLive(t *testing.T) {
	svc := setupTopicService()

	svc.roomManager.Create("test.topic", "Test Topic")

	ctx := context.Background()
	stream := newMockTopicStream(ctx)

	stream.sendFunc = func(event *chatpb.TopicEvent) error {
		return errors.New("send failed")
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- svc.StreamTopics(&chatpb.TopicStreamRequest{
			TopicPattern: "test.*",
			DisplayName:  "test-sub",
		}, stream)
	}()

	waitSubs(t, svc, 1)

	// Publish to trigger send error
	mbr, _ := svc.memberManager.RequestJoin("test.topic", "pub", "", 5*time.Minute)
	svc.memberManager.Approve(mbr.ID, "admin")
	svc.wotan.PublishMessageCreated(&ringbuffer.Message{
		ID:        uuid.New(),
		CreatorID: mbr.ID,
		RoomID:    "test.topic",
		Content:   "data",
		Timestamp: time.Now(),
	})

	err := <-errCh
	st, ok := status.FromError(err)
	if !ok {
		t.Fatal("expected gRPC status error")
	}
	if st.Code() != codes.Aborted {
		t.Errorf("code = %v, want Aborted", st.Code())
	}
}

func TestStreamTopics_HistoricalReplay(t *testing.T) {
	svc := setupTopicService()

	// Pre-create topic and add messages
	rm, _ := svc.roomManager.Create("orders.created", "Orders Created")
	creator, _ := svc.memberManager.RequestJoin("orders.created", "sys", "", 5*time.Minute)
	svc.memberManager.Approve(creator.ID, "admin")
	rm.SendMessage(creator.ID, "order-1")
	rm.SendMessage(creator.ID, "order-2")
	rm.SendMessage(creator.ID, "order-3")

	ctx, cancel := context.WithCancel(context.Background())
	stream := newMockTopicStream(ctx)

	msgCount := 0
	stream.sendFunc = func(event *chatpb.TopicEvent) error {
		stream.mu.Lock()
		stream.events = append(stream.events, event)
		msgCount++
		stream.mu.Unlock()
		// After receiving historical messages, cancel
		if msgCount >= 2 {
			cancel()
		}
		return nil
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- svc.StreamTopics(&chatpb.TopicStreamRequest{
			TopicPattern: "orders.*",
			SinceSeq:     1, // Replay messages after seq 1
		}, stream)
	}()

	err := <-errCh

	st, ok := status.FromError(err)
	if !ok {
		t.Fatal("expected gRPC status error")
	}
	if st.Code() != codes.Canceled {
		t.Errorf("code = %v, want Canceled", st.Code())
	}

	evts := stream.getEvents()
	if len(evts) < 2 {
		t.Fatalf("got %d historical events, want at least 2", len(evts))
	}
	for _, evt := range evts {
		if evt.Type != chatpb.TopicEventType_TOPIC_MESSAGE_PUBLISHED {
			t.Errorf("historical event type = %v, want TOPIC_MESSAGE_PUBLISHED", evt.Type)
		}
	}
	// SinceSeq 1 replays exactly what came after seq 1, numbered as stored.
	for i, want := range []struct {
		seq     int64
		payload string
	}{{2, "order-2"}, {3, "order-3"}} {
		if evts[i].Seq != want.seq || string(evts[i].Payload) != want.payload {
			t.Errorf("replay[%d] = seq %d %q, want seq %d %q", i, evts[i].Seq, evts[i].Payload, want.seq, want.payload)
		}
	}
}

func TestStreamTopics_HistoricalSendError(t *testing.T) {
	svc := setupTopicService()

	rm, _ := svc.roomManager.Create("errors.topic", "Errors")
	creator, _ := svc.memberManager.RequestJoin("errors.topic", "sys", "", 5*time.Minute)
	svc.memberManager.Approve(creator.ID, "admin")
	rm.SendMessage(creator.ID, "msg-1")
	rm.SendMessage(creator.ID, "msg-2")

	ctx := context.Background()
	stream := newMockTopicStream(ctx)
	stream.sendErr = errors.New("stream broken")

	err := svc.StreamTopics(&chatpb.TopicStreamRequest{
		TopicPattern: "errors.*",
		SinceSeq:     0, // Replay all
	}, stream)

	st, ok := status.FromError(err)
	if !ok {
		t.Fatal("expected gRPC status error")
	}
	if st.Code() != codes.Aborted {
		t.Errorf("code = %v, want Aborted", st.Code())
	}
}

func TestStreamTopics_ActiveStreamCounter(t *testing.T) {
	svc := setupTopicService()

	// Verify starts at 0
	if svc.activeStreams.Load() != 0 {
		t.Fatalf("activeStreams = %d, want 0", svc.activeStreams.Load())
	}

	ctx, cancel := context.WithCancel(context.Background())
	stream := newMockTopicStream(ctx)

	errCh := make(chan error, 1)
	go func() {
		errCh <- svc.StreamTopics(&chatpb.TopicStreamRequest{
			TopicPattern: "*",
		}, stream)
	}()

	waitUntil(t, "activeStreams = 1", func() bool { return svc.activeStreams.Load() == 1 })

	cancel()
	<-errCh

	// After stream ends, should be back to 0
	if svc.activeStreams.Load() != 0 {
		t.Errorf("activeStreams after stream = %d, want 0", svc.activeStreams.Load())
	}
}

func TestStreamTopics_OnlyMatchingTopics(t *testing.T) {
	svc := setupTopicService()

	// One topic matches and one does not; both hold a message and take a
	// live one. The matching topic's events say when the stream is level.
	publishN(t, svc, "users.login", 1)
	publishN(t, svc, "orders.new", 1)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	stream := newMockTopicStream(ctx)
	var got []string
	stream.sendFunc = func(ev *chatpb.TopicEvent) error {
		got = append(got, ev.Topic)
		if len(got) == 2 {
			cancel()
		}
		return nil
	}
	go func() {
		waitSubs(t, svc, 1)
		publishN(t, svc, "users.login", 1)
		publishN(t, svc, "orders.new", 1)
	}()
	err := svc.StreamTopics(&chatpb.TopicStreamRequest{
		TopicPattern: "orders.#",
	}, stream)
	if status.Code(err) != codes.Canceled {
		t.Errorf("code = %v, want Canceled", status.Code(err))
	}
	if fmt.Sprint(got) != "[orders.new orders.new]" {
		t.Errorf("events of %v, want orders.new twice and nothing of users.login", got)
	}
}

func TestStreamTopics_MultipleMatchingTopics(t *testing.T) {
	svc := setupTopicService()

	svc.roomManager.Create("events.created", "Created")
	svc.roomManager.Create("events.updated", "Updated")
	svc.roomManager.Create("users.login", "Login")

	ctx, cancel := context.WithCancel(context.Background())
	stream := newMockTopicStream(ctx)

	receivedCount := 0
	stream.sendFunc = func(event *chatpb.TopicEvent) error {
		stream.mu.Lock()
		stream.events = append(stream.events, event)
		receivedCount++
		if receivedCount >= 2 {
			cancel()
		}
		stream.mu.Unlock()
		return nil
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- svc.StreamTopics(&chatpb.TopicStreamRequest{
			TopicPattern: "events.*",
		}, stream)
	}()

	waitSubs(t, svc, 2)

	mbr, _ := svc.memberManager.RequestJoin("events.created", "pub", "", 5*time.Minute)
	svc.memberManager.Approve(mbr.ID, "admin")

	// Publish to two different matching topics
	svc.wotan.PublishMessageCreated(&ringbuffer.Message{
		ID:        uuid.New(),
		CreatorID: mbr.ID,
		RoomID:    "events.created",
		Content:   "created event",
		Timestamp: time.Now(),
	})
	svc.wotan.PublishMessageCreated(&ringbuffer.Message{
		ID:        uuid.New(),
		CreatorID: mbr.ID,
		RoomID:    "events.updated",
		Content:   "updated event",
		Timestamp: time.Now(),
	})

	<-errCh

	topics := map[string]int{}
	for _, ev := range stream.getEvents() {
		topics[ev.Topic]++
	}
	if len(topics) != 2 || topics["events.created"] != 1 || topics["events.updated"] != 1 {
		t.Errorf("events by topic %v, want one of each matching topic", topics)
	}
}

// --- forwardTopicEvents tests ---

func TestForwardTopicEvents_ContextCancel(t *testing.T) {
	svc := setupTopicService()

	ctx, cancel := context.WithCancel(context.Background())
	eventChan := make(chan *topicEvent, 10)

	memberID := uuid.New()
	sub := svc.wotan.Subscribe("test-topic", memberID, 100)

	done := make(chan struct{})
	go func() {
		svc.forwardTopicEventsAfter(ctx, "test-topic", sub, eventChan, 0)
		close(done)
	}()

	cancel()

	select {
	case <-done:
		// OK - goroutine exited
	case <-time.After(20 * time.Second):
		t.Fatal("forwardTopicEvents did not exit after context cancel")
	}
}

func TestForwardTopicEvents_ChannelClosed(t *testing.T) {
	svc := setupTopicService()

	ctx := context.Background()
	eventChan := make(chan *topicEvent, 10)

	memberID := uuid.New()
	sub := svc.wotan.Subscribe("test-topic", memberID, 100)

	done := make(chan struct{})
	go func() {
		svc.forwardTopicEventsAfter(ctx, "test-topic", sub, eventChan, 0)
		close(done)
	}()

	// Close the wotan to close subscription channels
	svc.wotan.Close()

	select {
	case <-done:
		// OK
	case <-time.After(20 * time.Second):
		t.Fatal("forwardTopicEvents did not exit after channel close")
	}
}

func TestForwardTopicEvents_ForwardsMessages(t *testing.T) {
	svc := setupTopicService()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	eventChan := make(chan *topicEvent, 10)

	memberID := uuid.New()
	sub := svc.wotan.Subscribe("fwd-topic", memberID, 100)

	go svc.forwardTopicEventsAfter(ctx, "fwd-topic", sub, eventChan, 0)

	// Publish a message
	svc.wotan.PublishMessageCreated(&ringbuffer.Message{
		ID:        uuid.New(),
		CreatorID: memberID,
		RoomID:    "fwd-topic",
		Content:   "forwarded",
		Timestamp: time.Now(),
		Seq:       7, // as the room's ring buffer assigned it
	})

	select {
	case evt := <-eventChan:
		if evt.topic != "fwd-topic" {
			t.Errorf("topic = %q, want %q", evt.topic, "fwd-topic")
		}
		if evt.pbEvent == nil {
			t.Fatal("pbEvent is nil")
		}
		if evt.pbEvent.Seq != 7 {
			t.Errorf("Seq = %d, want the buffer's 7", evt.pbEvent.Seq)
		}
		if string(evt.pbEvent.Payload) != "forwarded" {
			t.Errorf("Payload = %q, want %q", string(evt.pbEvent.Payload), "forwarded")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("timeout waiting for forwarded event")
	}
}

// --- Integration-style tests ---

func TestPublishThenStream(t *testing.T) {
	svc := setupTopicService()

	// Publish first, then stream with historical replay
	_, err := svc.PublishTopic(context.Background(), &chatpb.TopicPublishRequest{
		Topic:   "integration.test",
		Payload: []byte("published before stream"),
	})
	if err != nil {
		t.Fatalf("publish error: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	stream := newMockTopicStream(ctx)

	stream.sendFunc = func(event *chatpb.TopicEvent) error {
		stream.mu.Lock()
		stream.events = append(stream.events, event)
		stream.mu.Unlock()
		cancel()
		return nil
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- svc.StreamTopics(&chatpb.TopicStreamRequest{
			TopicPattern: "integration.*",
			SinceSeq:     0, // Replay all (messages after seq 0)
		}, stream)
	}()

	<-errCh

	evts := stream.getEvents()
	if len(evts) < 1 {
		t.Fatal("expected at least 1 replayed event")
	}

	// Verify the replayed message matches what was published
	found := false
	for _, evt := range evts {
		if string(evt.Payload) == "published before stream" {
			found = true
			break
		}
	}
	if !found {
		t.Error("did not find published message in replayed events")
	}
}

func TestPublishAndReceiveLive(t *testing.T) {
	svc := setupTopicService()

	// Pre-create the topic room so subscription can be established
	svc.roomManager.Create("live.topic", "Live Topic")

	ctx, cancel := context.WithCancel(context.Background())
	stream := newMockTopicStream(ctx)

	stream.sendFunc = func(event *chatpb.TopicEvent) error {
		stream.mu.Lock()
		stream.events = append(stream.events, event)
		stream.mu.Unlock()
		cancel()
		return nil
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- svc.StreamTopics(&chatpb.TopicStreamRequest{
			TopicPattern: "live.*",
		}, stream)
	}()

	waitSubs(t, svc, 1)

	// Publish via the service API
	_, err := svc.PublishTopic(context.Background(), &chatpb.TopicPublishRequest{
		Topic:   "live.topic",
		Payload: []byte("live message"),
	})
	if err != nil {
		t.Fatalf("publish error: %v", err)
	}

	<-errCh

	evts := stream.getEvents()
	if len(evts) < 1 {
		t.Fatal("expected at least 1 live event")
	}
	if evts[0].Topic != "live.topic" || string(evts[0].Payload) != "live message" || evts[0].Seq != 1 {
		t.Errorf("event %v, want seq 1 of live.topic, \"live message\"", evts[0])
	}
}

// One message, two subscribers: both must see the seq the buffer assigned.
// A counter bumped per forwarder numbered it 1 for one and 2 for the other.
func TestForwardTopicEvents_SubscribersAgreeOnSeq(t *testing.T) {
	svc := setupTopicService()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	rm, _ := svc.roomManager.GetOrCreate("agree", "agree")
	var chans []chan *topicEvent
	for i := 0; i < 2; i++ {
		ch := make(chan *topicEvent, 10)
		go svc.forwardTopicEventsAfter(ctx, "agree", svc.wotan.Subscribe("agree", uuid.New(), 100), ch, 0)
		chans = append(chans, ch)
	}
	rm.SendMessage(uuid.New(), "warm-up") // seq 1, published to no one
	msg, _ := rm.SendMessage(uuid.New(), "x")
	svc.wotan.PublishMessageCreated(msg)

	for i, ch := range chans {
		select {
		case evt := <-ch:
			if evt.pbEvent.Seq != msg.Seq || msg.Seq != 2 {
				t.Errorf("subscriber %d saw seq %d, buffer assigned %d", i, evt.pbEvent.Seq, msg.Seq)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("subscriber %d got nothing", i)
		}
	}
}

// replayed runs StreamTopics on a pattern that matches a topic until a live
// message comes through, which is after the replay, and returns what was sent
// before it.
func replayed(t *testing.T, svc *TopicService, pattern string, since int64) []*chatpb.TopicEvent {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	stream := newMockTopicStream(ctx)
	const marker = "replay is over"
	stream.sendFunc = func(ev *chatpb.TopicEvent) error {
		if string(ev.Payload) == marker {
			cancel()
			return nil
		}
		stream.mu.Lock()
		stream.events = append(stream.events, ev)
		stream.mu.Unlock()
		return nil
	}
	topics := svc.matchingTopics(pattern)
	go func() {
		waitSubs(t, svc, len(topics))
		svc.wotan.PublishMessageCreated(&ringbuffer.Message{ID: uuid.New(), RoomID: topics[0], Content: marker, Seq: 1 << 40})
	}()
	_ = svc.StreamTopics(&chatpb.TopicStreamRequest{TopicPattern: pattern, SinceSeq: since}, stream)
	return stream.getEvents()
}

// replaySeqs returns the seqs replayed, per topic.
func replaySeqs(t *testing.T, svc *TopicService, pattern string, since int64) map[string][]int64 {
	t.Helper()
	got := map[string][]int64{}
	for _, e := range replayed(t, svc, pattern, since) {
		got[e.Topic] = append(got[e.Topic], e.Seq)
	}
	return got
}

func seedTopic(svc *TopicService, topic string, n int) {
	rm, _ := svc.roomManager.Create(topic, topic)
	m, _ := svc.memberManager.RequestJoin(topic, "sys", "", 5*time.Minute)
	svc.memberManager.Approve(m.ID, "admin")
	for i := 0; i < n; i++ {
		rm.SendMessage(m.ID, fmt.Sprintf("m%d", i+1))
	}
}

// A client resuming after a Wotan restart asks for seqs above anything the
// new process has numbered. Replaying nothing loses every message published
// between the restart and the reconnect.
func TestStreamTopics_CursorFromBeforeRestartReplaysHeld(t *testing.T) {
	svc := setupTopicService()
	seedTopic(svc, "orders.created", 3)

	if got := replaySeqs(t, svc, "orders.created", 500)["orders.created"]; fmt.Sprint(got) != "[1 2 3]" {
		t.Errorf("since_seq=500 on a 3-message topic replayed %v, want [1 2 3]", got)
	}
	// An in-range cursor still means "after this".
	if got := replaySeqs(t, svc, "orders.created", 2)["orders.created"]; fmt.Sprint(got) != "[3]" {
		t.Errorf("since_seq=2 replayed %v, want [3]", got)
	}
	// Caught up: nothing.
	if got := replaySeqs(t, svc, "orders.created", 3)["orders.created"]; len(got) != 0 {
		t.Errorf("since_seq=3 replayed %v, want nothing", got)
	}
}

// Seqs are global, so a pattern stream's one cursor is a real cursor: the
// restart rule applies to it too, and a replay across topics comes out in
// seq order (a replay cut short must not leave a lower seq behind the
// client's cursor).
func TestStreamTopics_PatternStreamReplayAndRestart(t *testing.T) {
	svc := setupTopicService()
	a, _ := svc.roomManager.Create("multi.a", "multi.a")
	b, _ := svc.roomManager.Create("multi.b", "multi.b")
	m, _ := svc.memberManager.RequestJoin("multi.a", "sys", "", 5*time.Minute)
	svc.memberManager.Approve(m.ID, "admin")
	for _, r := range []*room.Room{a, b, a, b, b} { // seqs 1..5 interleaved
		r.SendMessage(m.ID, "x")
	}

	order := func(since int64) []int64 {
		var seqs []int64
		for _, e := range replayed(t, svc, "multi.*", since) {
			seqs = append(seqs, e.Seq)
		}
		return seqs
	}
	if got := order(0); fmt.Sprint(got) != "[1 2 3 4 5]" {
		t.Errorf("replay order = %v, want [1 2 3 4 5]", got)
	}
	if got := order(2); fmt.Sprint(got) != "[3 4 5]" {
		t.Errorf("since 2 = %v, want [3 4 5]", got)
	}
	if got := order(500); fmt.Sprint(got) != "[1 2 3 4 5]" {
		t.Errorf("since 500 (cursor from before a restart) = %v, want everything held", got)
	}
}

// Replay stops at the seq counter value read before it scans: a later seq
// may still be landing in a ring already read, and the live subscription
// delivers it.
func TestStreamTopics_ReplayUpperBound(t *testing.T) {
	svc := setupTopicService()
	seedTopic(svc, "ub.a", 1) // seq 1; LastSeq = 1
	rm, _ := svc.roomManager.Create("ub.b", "ub.b")
	var ahead atomic.Int64
	ahead.Store(1)
	rm.Buffer = ringbuffer.NewShared(10, &ahead)
	rm.SendMessage(uuid.New(), "in-flight") // seq 2 > LastSeq
	got := replaySeqs(t, svc, "ub.*", 0)
	if fmt.Sprint(got["ub.a"]) != "[1]" || len(got["ub.b"]) != 0 {
		t.Errorf("replay = %v, want only ub.a seq 1", got)
	}
}
