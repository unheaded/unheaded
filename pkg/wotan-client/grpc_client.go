// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package wotanClient

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	pqtls "unheaded/pkg/tls"
	"unheaded/pkg/wotanerr"
	"unheaded/pkg/wotansig"
	chatpb "unheaded/services/wotan/proto"
)

// GRPCClient provides a gRPC-based Wotan client
// Implements the WotanClient interface from kanban-app/wotan.go
type GRPCClient struct {
	conn   *grpc.ClientConn
	client chatpb.TopicStreamClient

	// Local subscriber state (same pattern as HTTP Client)
	subscribers map[string]*Subscriber
	mu          sync.RWMutex

	// Active stream channels
	channels map[string]*safeChannel
	chanMu   sync.RWMutex

	// Reconnection settings
	maxRetries int
	retryDelay time.Duration
	// refusedDelay is the first wait before a refused topic stream is
	// tried again on gRPC (doubling to refusedDelayMax); 0 means 5 s.
	refusedDelay time.Duration

	// queryTimeout bounds GetMessages; 0 means defaultQueryTimeout.
	queryTimeout time.Duration
	// healthyAge is how long a stream must stay up, delivering or not, to
	// count as healthy and reset the retry budget; 0 means 30s.
	healthyAge time.Duration

	// onStreamState, when set (by Client), hears each topic stream go up
	// (first message, or upAfter without an error) and down (a failed open
	// or Recv). upAfter 0 means defaultStreamUpAfter.
	onStreamState func(topic string, up bool)
	upAfter       time.Duration
	// onMessage, when set (by Client), hears each message a topic stream
	// delivers (Client.Health's last message age).
	onMessage func(topic string)
}

func (gc *GRPCClient) reportStream(topic string, up bool) {
	if gc.onStreamState != nil {
		gc.onStreamState(topic, up)
	}
}

// TLSConfig is the client TLS for Wotan gRPC (ADR-105 Strict): TLS 1.3 and
// hybrid ML-KEM groups only, so a classical-only server is refused. Server
// certificates verify against the system roots.
func TLSConfig() *tls.Config {
	return pqtls.ApplyStrict(&tls.Config{MinVersion: tls.VersionTLS13})
}

// NewGRPCClient creates a new gRPC-based Wotan client.
// Set UNHEADED_GRPC_TLS=1 to enable TLS 1.3 transport credentials. With a
// service identity (WithServiceToken, or SetServiceIdentity) every call
// carries a token for aud=wotan in its "authorization" metadata.
func NewGRPCClient(addr string, opts ...ClientOption) (*GRPCClient, error) {
	if addr == "" {
		return nil, errors.New("address cannot be empty")
	}

	creds, err := grpcCredentials(opts)
	if err != nil {
		return nil, err
	}

	dial := append([]grpc.DialOption{
		grpc.WithTransportCredentials(creds),
		grpc.WithPerRPCCredentials(newTokenAuth(opts, isPlaintext(creds), addr)),
	}, grpcServerNameOption(creds)...)
	conn, err := newConn(addr, dial...)
	if err != nil {
		return nil, fmt.Errorf("dial grpc server: %w", err)
	}

	client := chatpb.NewTopicStreamClient(conn)

	return &GRPCClient{
		conn:        conn,
		client:      client,
		subscribers: make(map[string]*Subscriber),
		channels:    make(map[string]*safeChannel),
		maxRetries:  10,
		retryDelay:  100 * time.Millisecond,
	}, nil
}

// NewGRPCClientWithTLS creates a new gRPC-based Wotan client with TLS credentials
func NewGRPCClientWithTLS(addr string, creds credentials.TransportCredentials, opts ...ClientOption) (*GRPCClient, error) {
	if addr == "" {
		return nil, errors.New("address cannot be empty")
	}
	if creds == nil {
		return nil, errors.New("credentials cannot be nil")
	}

	conn, err := newConn(
		addr,
		grpc.WithTransportCredentials(creds),
		grpc.WithPerRPCCredentials(newTokenAuth(opts, isPlaintext(creds), addr)),
	)
	if err != nil {
		return nil, fmt.Errorf("dial grpc server: %w", err)
	}

	client := chatpb.NewTopicStreamClient(conn)

	return &GRPCClient{
		conn:        conn,
		client:      client,
		subscribers: make(map[string]*Subscriber),
		channels:    make(map[string]*safeChannel),
		maxRetries:  10,
		retryDelay:  100 * time.Millisecond,
	}, nil
}

// Subscribe requests subscription to a topic
// The gRPC server auto-approves, so we track it client-side
func (gc *GRPCClient) Subscribe(ctx context.Context, topic, displayName string) (*Subscriber, error) {
	if topic == "" {
		return nil, errors.New("topic cannot be empty")
	}
	if displayName == "" {
		return nil, errors.New("display name cannot be empty")
	}

	// Generate a UUID for the subscriber ID
	subscriberID := uuid.New().String()

	// Create and store subscriber locally (auto-approved)
	sub := &Subscriber{
		SubscriberID: subscriberID,
		Topic:        topic,
		DisplayName:  displayName,
		Status:       "approved",
		RequestedAt:  time.Now(),
	}

	gc.mu.Lock()
	gc.subscribers[topic] = sub
	gc.mu.Unlock()

	return sub, nil
}

// Publish sends a message to a topic
// Must be subscribed first. ErrPublishUnconfirmed: the message left and was not
// answered in time.
func (gc *GRPCClient) Publish(ctx context.Context, topic string, payload []byte) error {
	if topic == "" {
		return errors.New("topic cannot be empty")
	}
	if len(payload) == 0 {
		return errors.New("payload cannot be empty")
	}
	if err := wotansig.RefuseUnsigned(topic); err != nil {
		return err // PublishSigned is the only way onto a signed topic
	}

	gc.mu.RLock()
	sub, ok := gc.subscribers[topic]
	gc.mu.RUnlock()

	if !ok {
		return fmt.Errorf("not subscribed to topic %s", topic)
	}
	if sub.Status != "approved" {
		return ErrSubscriptionPending
	}

	req := &chatpb.TopicPublishRequest{
		Topic:   topic,
		Payload: payload,
		// SenderId intentionally empty — server auto-creates and approves
		// a publisher member. The local subscriber ID is client-side only
		// and not registered with the server's member manager.
	}
	_ = sub // subscriber validated above for status check

	var trailer metadata.MD
	callCtx, sent := noteSent(ctx)
	_, err := gc.client.PublishTopic(callCtx, req, grpc.Trailer(&trailer))
	if err != nil {
		if sent.Load() && deadlinePassed(err) {
			return fmt.Errorf("%w: publish topic: %w", ErrPublishUnconfirmed, withTrailerCode(err, trailer))
		}
		return fmt.Errorf("publish topic: %w", withTrailerCode(err, trailer))
	}

	return nil
}

// GetMessages retrieves messages from a topic
// Opens a short-lived stream to collect messages
func (gc *GRPCClient) GetMessages(ctx context.Context, topic string, afterSeq int64, limit int) ([]*Message, error) {
	if topic == "" {
		return nil, errors.New("topic cannot be empty")
	}

	// Create a request context with timeout for this operation
	queryCtx, cancel := context.WithTimeout(ctx, queryTimeoutOr(gc.queryTimeout))
	defer cancel()

	gc.mu.RLock()
	sub, ok := gc.subscribers[topic]
	gc.mu.RUnlock()

	if !ok {
		return nil, fmt.Errorf("not subscribed to topic %s", topic)
	}

	req := &chatpb.TopicStreamRequest{
		TopicPattern: topic,
		SubscriberId: sub.SubscriberID,
		DisplayName:  sub.DisplayName,
		SinceSeq:     afterSeq,
	}

	stream, err := openTopicStream(queryCtx, gc.client, req)
	if err != nil {
		return nil, fmt.Errorf("stream topics: %w", err)
	}

	var messages []*Message
	count := 0

	for {
		event, err := stream.Recv()
		if err != nil {
			if queryEnded(ctx, queryCtx, err) {
				break
			}
			// Wotan failed the query: say so rather than return what came
			// so far as if that were all there is.
			return messages, fmt.Errorf("receive from stream: %w", err)
		}

		msg := topicEventToMessage(event)
		messages = append(messages, msg)
		count++

		// Stop after limit is reached
		if limit > 0 && count >= limit {
			break
		}
	}

	return messages, nil
}

// StreamMessages opens a long-lived stream channel for receiving messages
// This is the key method — replaces HTTP polling
// Must be subscribed first
func (gc *GRPCClient) StreamMessages(ctx context.Context, topic string) (<-chan *Message, error) {
	if topic == "" {
		return nil, errors.New("topic cannot be empty")
	}

	gc.mu.RLock()
	sub, ok := gc.subscribers[topic]
	gc.mu.RUnlock()

	if !ok {
		return nil, fmt.Errorf("not subscribed to topic %s", topic)
	}
	if sub.Status != "approved" {
		return nil, ErrSubscriptionPending
	}

	// Create buffered channel
	sc := newSafeChannel(100)

	gc.chanMu.Lock()
	gc.channels[topic] = sc
	gc.chanMu.Unlock()

	// Start goroutine that handles the stream with reconnection logic
	go gc.streamMessagesWithRetry(ctx, topic, sub, sc)

	return sc.ch, nil
}

// streamMessagesWithRetry handles stream reading with exponential backoff retry
func (gc *GRPCClient) streamMessagesWithRetry(ctx context.Context, topic string, sub *Subscriber, sc *safeChannel) {
	defer func() {
		sc.closeCh()
		gc.chanMu.Lock()
		if gc.channels[topic] == sc { // not a later stream's
			delete(gc.channels, topic)
		}
		gc.chanMu.Unlock()
	}()

	retryCount := 0
	retryDelay := gc.retryDelay
	healthyAge := gc.healthyAge
	if healthyAge == 0 {
		healthyAge = 30 * time.Second
	}
	// Resume point across reconnects. 0 on the first stream keeps the
	// original behaviour (replay what Wotan holds); a reconnect asks only
	// for what came after the last message delivered, instead of the
	// whole buffer again.
	var cursor int64

	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		// Attempt to stream
		start := time.Now()
		delivered, err := gc.streamMessagesSingle(ctx, topic, sub, sc, &cursor)
		if err != nil {
			// The retry budget is per outage. A stream that delivered or
			// stayed up was healthy, so this failure starts a fresh run of
			// retries; counted over the life of the process, the tenth
			// Wotan blip closed the channel for good.
			if delivered > 0 || time.Since(start) >= healthyAge {
				retryCount = 0
				retryDelay = gc.retryDelay
			}
			// Check if it's a transient error
			if isTransientError(err) && retryCount < gc.maxRetries {
				retryCount++
				// Exponential backoff with jitter
				select {
				case <-time.After(retryDelay):
					retryDelay = time.Duration(float64(retryDelay) * 1.5)
					if retryDelay > 10*time.Second {
						retryDelay = 10 * time.Second
					}
					continue
				case <-ctx.Done():
					return
				}
			}
			// Non-transient error or max retries exceeded
			return
		}
		// Successful stream ended normally
		return
	}
}

// streamMessagesSingle opens a single stream and reads from it
// It returns how many messages it delivered before the stream ended.
func (gc *GRPCClient) streamMessagesSingle(ctx context.Context, topic string, sub *Subscriber, sc *safeChannel, cursor *int64) (int, error) {
	requested := *cursor
	req := &chatpb.TopicStreamRequest{
		TopicPattern: topic,
		SubscriberId: sub.SubscriberID,
		DisplayName:  sub.DisplayName,
		SinceSeq:     requested,
	}

	stream, err := openTopicStream(ctx, gc.client, req)
	if err != nil {
		if ctx.Err() == nil {
			gc.reportStream(topic, false)
		}
		return 0, fmt.Errorf("stream topics: %w", err)
	}

	// Liveness for Client.Health: up on the first message, or once the
	// stream has stayed open upAfter without an error (an idle topic is not
	// a dead stream); down when Recv fails. The caller ending the stream
	// (ctx) is not reported.
	att := &attemptState{report: func(up bool) { gc.reportStream(topic, up) }}
	if gc.onStreamState != nil {
		done := make(chan struct{})
		defer close(done)
		upAfter := gc.upAfter
		if upAfter <= 0 {
			upAfter = defaultStreamUpAfter
		}
		go func() {
			t := time.NewTimer(upAfter)
			defer t.Stop()
			select {
			case <-t.C:
				att.up()
			case <-done:
			}
		}()
	}

	delivered := 0
	for {
		event, err := stream.Recv()
		if err != nil {
			if ctx.Err() == nil {
				att.down()
			} else {
				att.end()
			}
			return delivered, fmt.Errorf("receive from stream: %w", err)
		}
		att.up()

		msg := topicEventToMessage(event)
		if msg == nil {
			continue
		}
		*cursor = streamCursor(requested, *cursor, msg.Seq)

		if !sc.send(ctx, msg) {
			return delivered, ctx.Err()
		}
		delivered++
		if gc.onMessage != nil {
			gc.onMessage(topic)
		}
	}
}

// Close closes the gRPC client and all subscriptions
func (gc *GRPCClient) Close() error {
	gc.chanMu.Lock()
	defer gc.chanMu.Unlock()

	// Close all message channels
	for topic, sc := range gc.channels {
		sc.closeCh()
		delete(gc.channels, topic)
	}

	// Close gRPC connection
	if gc.conn != nil {
		return gc.conn.Close()
	}

	return nil
}

// GetSubscriber returns the subscriber for a topic
func (gc *GRPCClient) GetSubscriber(topic string) (*Subscriber, bool) {
	gc.mu.RLock()
	defer gc.mu.RUnlock()
	sub, ok := gc.subscribers[topic]
	return sub, ok
}

// IsApproved checks if subscription to topic is approved
func (gc *GRPCClient) IsApproved(topic string) bool {
	gc.mu.RLock()
	defer gc.mu.RUnlock()
	sub, ok := gc.subscribers[topic]
	return ok && sub.Status == "approved"
}

// ============================================================================
// HELPERS
// ============================================================================

// topicEventToMessage converts a gRPC TopicEvent to a Message
func topicEventToMessage(event *chatpb.TopicEvent) *Message {
	if event == nil {
		return nil
	}

	createdAt := time.Now()
	if event.CreatedAt != nil {
		createdAt = event.CreatedAt.AsTime()
	}

	return &Message{
		MessageID:      event.MessageId,
		Topic:          event.Topic,
		SenderID:       event.SenderId,
		CreatedAt:      createdAt,
		Seq:            event.Seq,
		Payload:        string(event.Payload),
		Deleted:        event.Type == chatpb.TopicEventType_TOPIC_MESSAGE_DELETED,
		Signed:         eventSignature(event),
		VerifiedSender: event.VerifiedSender,
	}
}

// withTrailerCode attaches the wotan-memory-03 structured code from a
// call's x-wotan-error trailer to err (errors.As with a *wotanerr.Code);
// err is returned unchanged when the trailer has none.
func withTrailerCode(err error, trailer metadata.MD) error {
	if code, ok := wotanerr.FromValues(trailer.Get(wotanerr.TrailerKey)); ok {
		return wotanerr.Wrap(err, *code)
	}
	return err
}

// isTransientError determines if an error is transient and should trigger a retry
func isTransientError(err error) bool {
	if err == nil {
		return false
	}

	// Check gRPC status code
	st, ok := status.FromError(err)
	if ok {
		switch st.Code() {
		case codes.Unavailable, codes.ResourceExhausted, codes.DeadlineExceeded:
			return true
		default:
			return false
		}
	}

	// Check context errors
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}

	return false
}

// defaultQueryTimeout bounds a GetMessages call. StreamTopics is a live
// subscription that the server never ends, so a query that finds fewer than
// limit messages returns only when this expires.
const defaultQueryTimeout = 10 * time.Second

// queryEnded reports whether a GetMessages stream's Recv error is the normal
// end of the query (the stream ended, the query timeout expired, or the
// caller cancelled) rather than Wotan failing it.
//
// The query timeout can reach Recv from the server before queryCtx's own
// timer has fired: the server's deadline (sent as grpc-timeout) expires at
// the same moment, it ends the stream (RST_STREAM CANCEL, which grpc reports
// as DeadlineExceeded once our deadline has passed, or a Canceled status),
// and grpc can deliver that before the context timer goroutine runs. A
// DeadlineExceeded or Canceled at or after our deadline is that timeout.
func queryEnded(ctx, queryCtx context.Context, err error) bool {
	if errors.Is(err, io.EOF) || queryCtx.Err() != nil || ctx.Err() != nil {
		return true
	}
	dl, ok := queryCtx.Deadline()
	if !ok || time.Now().Before(dl) {
		return false
	}
	switch status.Code(err) {
	case codes.DeadlineExceeded, codes.Canceled:
		return true
	}
	return false
}

func queryTimeoutOr(d time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return defaultQueryTimeout
}
