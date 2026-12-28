// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package wotanClient

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
	"unheaded/pkg/auth"
	"unheaded/pkg/wotansig"
	chatpb "unheaded/services/wotan/proto"
)

// TopicStreamClient provides a gRPC-streaming Wotan client with:
//   - Client-side topic pattern matching via MatchTopic
//   - Exponential backoff reconnection (100ms → 30s cap)
//   - Sequence-based resume on reconnect (no message loss)
//   - Circuit breaker degradation to HTTP polling
//   - Functional options pattern for configuration
type TopicStreamClient struct {
	conn   *grpc.ClientConn
	client chatpb.TopicStreamClient

	// HTTP fallback for circuit-breaker degradation
	httpClient *Client

	// liveStart: new streams skip the replay (WithLiveStart)
	liveStart bool

	// queryTimeout bounds GetMessages; 0 means defaultQueryTimeout.
	queryTimeout time.Duration

	// tlsCreds, when set (WithTLS), secure the gRPC connection.
	tlsCreds credentials.TransportCredentials

	// tokenOpts: WithStreamServiceToken's identity (else the process's).
	tokenOpts []ClientOption

	// Options
	grpcAddr   string
	bufferSize int
	metadata   map[string]string

	// Retry policy
	initialBackoff time.Duration
	maxBackoff     time.Duration
	maxRetries     int // consecutive failures of one stream before circuit break (0 = unlimited)

	// Circuit breaker state
	consecutiveFailures atomic.Int64
	circuitOpen         atomic.Bool
	// circuitProbe: how often a stream on HTTP polling asks gRPC whether
	// it is back (TopicPing). Before this nothing ever closed the circuit,
	// so one Wotan outage left every stream polling HTTP until restart.
	circuitProbe time.Duration
	// healthyAge: how long a stream must stay up to count as healthy;
	// 0 means healthyStreamAge.
	healthyAge time.Duration

	// Subscriber state
	subscribers map[string]*Subscriber
	mu          sync.RWMutex

	// Active stream channels + cancel funcs
	streams  map[string]*activeStream
	streamMu sync.RWMutex

	// Closed flag
	closed atomic.Bool
	// lifeCtx is cancelled by Close; every stream's ctx ends with it.
	lifeCtx    context.Context
	lifeCancel context.CancelFunc
	lifeOnce   sync.Once
}

// activeStream tracks a running stream goroutine
type activeStream struct {
	sc      *safeChannel
	cancel  context.CancelFunc
	lastSeq atomic.Int64
}

// TopicStreamOption configures a TopicStreamClient.
type TopicStreamOption func(*TopicStreamClient)

// WithTLS configures the gRPC connection to use TLS credentials.
//
// It used to record only that TLS was wanted and dial in plaintext anyway,
// so a caller asking for TLS got an unencrypted connection with no error.
func WithTLS(creds credentials.TransportCredentials) TopicStreamOption {
	return func(c *TopicStreamClient) {
		c.tlsCreds = creds
	}
}

// WithStreamServiceToken makes the client present m's tokens (aud=wotan)
// on every gRPC call instead of the process identity (SetServiceIdentity).
// The HTTP fallback client carries its own (NewClient options).
func WithStreamServiceToken(m *auth.ServiceTokenMinter) TopicStreamOption {
	return func(c *TopicStreamClient) {
		c.tokenOpts = append(c.tokenOpts, WithServiceToken(m))
	}
}

// WithRetryPolicy configures the reconnection backoff parameters.
//   - initialBackoff: starting delay after first failure (default 100ms)
//   - maxBackoff: maximum delay between retries (default 30s)
//   - maxRetries: consecutive failures of one stream before circuit-breaking to HTTP (default 10, 0 = unlimited)
func WithRetryPolicy(initialBackoff, maxBackoff time.Duration, maxRetries int) TopicStreamOption {
	return func(c *TopicStreamClient) {
		if initialBackoff > 0 {
			c.initialBackoff = initialBackoff
		}
		if maxBackoff > 0 {
			c.maxBackoff = maxBackoff
		}
		if maxRetries >= 0 {
			c.maxRetries = maxRetries
		}
	}
}

// WithBufferSize sets the channel buffer size for stream message channels.
// Default is 256.
func WithBufferSize(size int) TopicStreamOption {
	return func(c *TopicStreamClient) {
		if size > 0 {
			c.bufferSize = size
		}
	}
}

// WithMetadata attaches key-value metadata to all gRPC requests.
func WithMetadata(md map[string]string) TopicStreamOption {
	return func(c *TopicStreamClient) {
		for k, v := range md {
			c.metadata[k] = v
		}
	}
}

// WithLiveStart makes a new stream begin at the live position instead of
// replaying the history Wotan holds for the topic: the first gRPC connect
// sends since_seq -1 (Wotan replays nothing for a negative cursor), and the
// HTTP fallback starts from the server's last_seq. After the first message
// the stream resumes from its cursor as usual. For live views (the
// dashboard), where a replay only re-counts history as if it just happened.
func WithLiveStart() TopicStreamOption {
	return func(c *TopicStreamClient) {
		c.liveStart = true
	}
}

// WithHTTPFallback configures an HTTP client for circuit-breaker degradation.
// When the gRPC connection fails maxRetries consecutive times, the client
// falls back to HTTP polling through this client.
func WithHTTPFallback(httpClient *Client) TopicStreamOption {
	return func(c *TopicStreamClient) {
		c.httpClient = httpClient
	}
}

// NewTopicStreamClient creates a new gRPC-streaming Wotan client.
// The grpcAddr is the address of the Wotan gRPC server (e.g., "localhost:9090").
func NewTopicStreamClient(grpcAddr string, opts ...TopicStreamOption) (*TopicStreamClient, error) {
	if grpcAddr == "" {
		return nil, errors.New("gRPC address cannot be empty")
	}

	c := &TopicStreamClient{
		grpcAddr:       grpcAddr,
		bufferSize:     256,
		metadata:       make(map[string]string),
		initialBackoff: 100 * time.Millisecond,
		maxBackoff:     30 * time.Second,
		maxRetries:     10,
		circuitProbe:   30 * time.Second,
		subscribers:    make(map[string]*Subscriber),
		streams:        make(map[string]*activeStream),
	}

	// Apply options
	for _, opt := range opts {
		opt(c)
	}

	// Dial gRPC: WithTLS's credentials, else the environment's (TLS when
	// UNHEADED_TLS_ENABLED=true, never a silent plaintext fallback).
	creds := c.tlsCreds
	var serverName []grpc.DialOption
	if creds == nil {
		var err error
		if creds, err = grpcCredentials(c.tokenOpts); err != nil {
			return nil, err
		}
		// WOTAN_TLS_SERVER_NAME goes with the environment's credentials;
		// a caller that hands in its own (WithTLS) names the server there.
		serverName = grpcServerNameOption(creds)
	}

	dial := append([]grpc.DialOption{grpc.WithTransportCredentials(creds),
		grpc.WithPerRPCCredentials(newTokenAuth(c.tokenOpts, isPlaintext(creds), grpcAddr))}, serverName...)
	conn, err := grpc.NewClient(grpcAddr, dial...)
	if err != nil {
		return nil, fmt.Errorf("dial gRPC server %s: %w", grpcAddr, err)
	}

	c.conn = conn
	c.client = chatpb.NewTopicStreamClient(conn)

	return c, nil
}

// NewTopicStreamClientWithTLS creates a client with TLS credentials.
func NewTopicStreamClientWithTLS(grpcAddr string, creds credentials.TransportCredentials, opts ...TopicStreamOption) (*TopicStreamClient, error) {
	if grpcAddr == "" {
		return nil, errors.New("gRPC address cannot be empty")
	}
	if creds == nil {
		return nil, errors.New("TLS credentials cannot be nil")
	}

	c := &TopicStreamClient{
		grpcAddr:       grpcAddr,
		bufferSize:     256,
		metadata:       make(map[string]string),
		initialBackoff: 100 * time.Millisecond,
		maxBackoff:     30 * time.Second,
		maxRetries:     10,
		circuitProbe:   30 * time.Second,
		subscribers:    make(map[string]*Subscriber),
		streams:        make(map[string]*activeStream),
	}

	for _, opt := range opts {
		opt(c)
	}

	conn, err := grpc.NewClient(grpcAddr, grpc.WithTransportCredentials(creds),
		grpc.WithPerRPCCredentials(newTokenAuth(c.tokenOpts, isPlaintext(creds), grpcAddr)))
	if err != nil {
		return nil, fmt.Errorf("dial gRPC server %s: %w", grpcAddr, err)
	}

	c.conn = conn
	c.client = chatpb.NewTopicStreamClient(conn)

	return c, nil
}

// WithStreamInsecureTransport is WithInsecureTransport for a
// TopicStreamClient: plaintext gRPC on purpose (tests, loopback), refused
// when UNHEADED_TLS_ENABLED=true.
func WithStreamInsecureTransport() TopicStreamOption {
	return func(c *TopicStreamClient) {
		c.tokenOpts = append(c.tokenOpts, WithInsecureTransport())
	}
}

// Subscribe registers a subscription to a topic pattern.
// The gRPC server auto-approves, so we track it client-side.
func (c *TopicStreamClient) Subscribe(ctx context.Context, topic, displayName string) (*Subscriber, error) {
	if topic == "" {
		return nil, errors.New("topic cannot be empty")
	}
	if displayName == "" {
		return nil, errors.New("display name cannot be empty")
	}

	sub := &Subscriber{
		SubscriberID: uuid.New().String(),
		Topic:        topic,
		DisplayName:  displayName,
		Status:       "approved",
		RequestedAt:  time.Now(),
	}

	c.mu.Lock()
	c.subscribers[topic] = sub
	c.mu.Unlock()

	return sub, nil
}

// Publish sends a message to a topic via gRPC.
func (c *TopicStreamClient) Publish(ctx context.Context, topic string, payload []byte) error {
	if topic == "" {
		return errors.New("topic cannot be empty")
	}
	if len(payload) == 0 {
		return errors.New("payload cannot be empty")
	}
	if err := wotansig.RefuseUnsigned(topic); err != nil {
		return err // signed topics: GRPCClient.PublishSigned
	}

	c.mu.RLock()
	sub, ok := c.subscribers[topic]
	c.mu.RUnlock()

	if !ok {
		return fmt.Errorf("not subscribed to topic %s", topic)
	}
	if sub.Status != "approved" {
		return ErrSubscriptionPending
	}

	// If circuit breaker is open and we have HTTP fallback, use it
	if c.circuitOpen.Load() && c.httpClient != nil {
		return c.fallbackPublish(ctx, sub, payload)
	}

	req := &chatpb.TopicPublishRequest{
		Topic:    topic,
		Payload:  payload,
		Metadata: publishMetadata(c.metadata, sub.DisplayName),
	}

	var trailer metadata.MD
	_, err := c.client.PublishTopic(ctx, req, grpc.Trailer(&trailer))
	if err != nil {
		err = withTrailerCode(err, trailer)
		c.recordFailure()
		if deadlinePassed(err) {
			return fmt.Errorf("%w: publish topic: %w", ErrPublishUnconfirmed, err)
		}
		// Try HTTP fallback on gRPC failure, unless Wotan has no room for
		// the topic, which it has not over HTTP either. If that fails too,
		// say why gRPC failed: the fallback's error alone hid it.
		if c.httpClient != nil && status.Code(err) != codes.ResourceExhausted {
			if herr := c.fallbackPublish(ctx, sub, payload); herr != nil {
				return fmt.Errorf("publish topic: %w (HTTP fallback: %v)", err, herr)
			}
			return nil
		}
		return fmt.Errorf("publish topic: %w", err)
	}

	c.recordSuccess()
	return nil
}

// publishMetadata is the metadata for a publish by a subscriber that joined
// as displayName. Wotan authorizes a gRPC publish without a sender_id by
// metadata display_name against topics.auto_approve, defaulting to
// "service" when it is absent; it was always absent, so every service
// published as "service" whatever name it had joined under, and the
// allowlist entry for its own name played no part. A display_name set by
// WithMetadata is kept.
func publishMetadata(md map[string]string, displayName string) map[string]string {
	if displayName == "" || md["display_name"] != "" {
		return md
	}
	out := make(map[string]string, len(md)+1)
	for k, v := range md {
		out[k] = v
	}
	out["display_name"] = displayName
	return out
}

// fallbackPublish publishes over the HTTP fallback. The HTTP client keeps
// its own memberships and Subscribe above never made one there, so join
// under the same display name first: without it every fallback publish
// failed "not subscribed to topic".
func (c *TopicStreamClient) fallbackPublish(ctx context.Context, sub *Subscriber, payload []byte) error {
	if _, ok := c.httpClient.GetSubscriber(sub.Topic); !ok {
		if _, err := c.httpClient.Subscribe(ctx, sub.Topic, sub.DisplayName); err != nil {
			return fmt.Errorf("join %s: %w", sub.Topic, err)
		}
	}
	return c.httpClient.Publish(ctx, sub.Topic, payload)
}

// GetMessages retrieves messages from a topic.
// Opens a short-lived stream to collect messages.
func (c *TopicStreamClient) GetMessages(ctx context.Context, topic string, afterSeq int64, limit int) ([]*Message, error) {
	if topic == "" {
		return nil, errors.New("topic cannot be empty")
	}

	c.mu.RLock()
	sub, ok := c.subscribers[topic]
	c.mu.RUnlock()

	if !ok {
		return nil, fmt.Errorf("not subscribed to topic %s", topic)
	}

	// If circuit breaker is open and we have HTTP fallback, use it
	if c.circuitOpen.Load() && c.httpClient != nil {
		return c.httpClient.GetMessages(ctx, topic, afterSeq, limit)
	}

	queryCtx, cancel := context.WithTimeout(ctx, queryTimeoutOr(c.queryTimeout))
	defer cancel()

	req := &chatpb.TopicStreamRequest{
		TopicPattern: topic,
		SubscriberId: sub.SubscriberID,
		DisplayName:  sub.DisplayName,
		SinceSeq:     afterSeq,
		Metadata:     c.metadata,
	}

	stream, err := openTopicStream(queryCtx, c.client, req)
	if err != nil {
		c.recordFailure()
		if c.httpClient != nil {
			return c.httpClient.GetMessages(ctx, topic, afterSeq, limit)
		}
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
			// Wotan failed the query. This used to count as a success and
			// return what had come so far, often nothing, as if the topic
			// were empty.
			c.recordFailure()
			if c.httpClient != nil {
				return c.httpClient.GetMessages(ctx, topic, afterSeq, limit)
			}
			return messages, fmt.Errorf("stream topics: %w", err)
		}

		msg := topicEventToMessage(event)
		messages = append(messages, msg)
		count++

		if limit > 0 && count >= limit {
			break
		}
	}

	c.recordSuccess()
	return messages, nil
}

// StreamMessages opens a long-lived channel for receiving messages matching
// the given topic pattern. The pattern is applied both server-side (via the
// gRPC request) and client-side (via MatchTopic filter) for defense in depth.
//
// On stream disconnection, the client reconnects with exponential backoff
// starting from the last seen sequence number, ensuring no message loss.
//
// If the circuit breaker trips (maxRetries consecutive failures), the client
// degrades to HTTP polling through the httpClient fallback.
//
// The returned channel is closed when the context is cancelled.
func (c *TopicStreamClient) StreamMessages(ctx context.Context, topicPattern string) (<-chan *Message, error) {
	if topicPattern == "" {
		return nil, errors.New("topic pattern cannot be empty")
	}

	c.mu.RLock()
	sub, ok := c.subscribers[topicPattern]
	c.mu.RUnlock()

	if !ok {
		return nil, fmt.Errorf("not subscribed to topic %s", topicPattern)
	}
	if sub.Status != "approved" {
		return nil, ErrSubscriptionPending
	}

	sc := newSafeChannel(c.bufferSize)

	streamCtx, cancel := context.WithCancel(ctx)
	// Close ends every stream, including one a later StreamMessages on the
	// same pattern displaced from c.streams. Close used to reach only the
	// map, so a displaced stream outlived it: reconnecting to the closed
	// connection, tripping the circuit and polling HTTP for good.
	stop := context.AfterFunc(c.lifetime(), cancel)

	as := &activeStream{
		sc:     sc,
		cancel: cancel,
	}
	if c.liveStart {
		as.lastSeq.Store(-1) // see WithLiveStart
	}

	c.streamMu.Lock()
	if c.closed.Load() {
		c.streamMu.Unlock()
		stop()
		cancel()
		return nil, errors.New("client closed")
	}
	c.streams[topicPattern] = as
	c.streamMu.Unlock()

	go func() {
		defer stop()
		c.streamLoop(streamCtx, topicPattern, sub, as)
	}()

	return sc.ch, nil
}

// lifetime is a context cancelled by Close.
func (c *TopicStreamClient) lifetime() context.Context {
	c.lifeOnce.Do(func() {
		c.lifeCtx, c.lifeCancel = context.WithCancel(context.Background())
	})
	return c.lifeCtx
}

// streamLoop is the main streaming goroutine with reconnection logic.
func (c *TopicStreamClient) streamLoop(ctx context.Context, topicPattern string, sub *Subscriber, as *activeStream) {
	defer func() {
		as.sc.closeCh()
		c.streamMu.Lock()
		// Only its own entry: a later stream on the pattern may own it now.
		if c.streams[topicPattern] == as {
			delete(c.streams, topicPattern)
		}
		c.streamMu.Unlock()
	}()

	backoff := c.initialBackoff
	healthyAge := c.healthyAge
	if healthyAge <= 0 {
		healthyAge = healthyStreamAge
	}
	// This stream's consecutive failures: what trips the circuit. The
	// client-wide counter is shared by every stream and publish, so one
	// Wotan restart cost a client with maxRetries streams (the dashboard
	// streams 13 topics) maxRetries failures at once and tripped it; and
	// only a delivered message reset it, so a quiet stream carried its
	// count from one blip to the next until it tripped.
	failures := 0

	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		// If circuit breaker is open, fall back to HTTP polling until a
		// probe finds gRPC back
		if c.circuitOpen.Load() && c.httpClient != nil {
			if !c.pollHTTPFallback(ctx, topicPattern, as) {
				return
			}
			backoff = c.initialBackoff
			failures = 0
			continue
		}

		// Attempt gRPC stream from last known sequence
		log.Printf("streamLoop: connecting to stream for topic %s", topicPattern)
		start := time.Now()
		delivered, err := c.streamSingle(ctx, topicPattern, sub, as)

		if err == nil || ctx.Err() != nil {
			return
		}
		// A stream that delivered or stayed up was healthy: this failure is
		// the first of a new outage. Otherwise the backoff kept doubling for
		// the life of the stream and every reconnect after a few Wotan blips
		// waited maxBackoff (30 s by default).
		if delivered > 0 || time.Since(start) >= healthyAge {
			backoff = c.initialBackoff
			failures = 0
		}

		failures++
		c.recordFailure()

		// Check if circuit breaker should trip
		if c.maxRetries > 0 && failures >= c.maxRetries {
			c.circuitOpen.Store(true)

			// Fall back to HTTP polling if available
			if c.httpClient != nil {
				if !c.pollHTTPFallback(ctx, topicPattern, as) {
					return
				}
				backoff = c.initialBackoff
				failures = 0
				continue
			}
			// No HTTP fallback — give up
			return
		}

		// Exponential backoff
		select {
		case <-time.After(backoff):
			backoff = time.Duration(float64(backoff) * 2)
			if backoff > c.maxBackoff {
				backoff = c.maxBackoff
			}
		case <-ctx.Done():
			return
		}
		continue
	}
}

// healthyStreamAge is how long a stream must stay up, delivering or not, to
// count as healthy and reset the reconnect backoff.
const healthyStreamAge = 30 * time.Second

// streamSingle opens one gRPC stream and reads from it until error or
// context cancel. It returns how many messages it delivered.
func (c *TopicStreamClient) streamSingle(ctx context.Context, topicPattern string, sub *Subscriber, as *activeStream) (int, error) {
	sinceSeq := as.lastSeq.Load()
	requested := sinceSeq

	req := &chatpb.TopicStreamRequest{
		TopicPattern: topicPattern,
		SubscriberId: sub.SubscriberID,
		DisplayName:  sub.DisplayName,
		SinceSeq:     sinceSeq,
		Metadata:     c.metadata,
	}

	stream, err := openTopicStream(ctx, c.client, req)
	if err != nil {
		return 0, fmt.Errorf("open stream: %w", err)
	}

	delivered := 0
	for {
		event, err := stream.Recv()
		if err != nil {
			return delivered, fmt.Errorf("recv: %w", err)
		}

		// Successfully received a message — reset circuit breaker
		c.recordSuccess()

		msg := topicEventToMessage(event)
		if msg == nil {
			continue
		}

		// Client-side pattern filter (defense in depth)
		if !MatchTopic(topicPattern, msg.Topic) {
			continue
		}

		// Track sequence for resume
		if next := streamCursor(requested, sinceSeq, msg.Seq); next != sinceSeq {
			as.lastSeq.Store(next)
			sinceSeq = next
		}

		if !as.sc.send(ctx, msg) {
			return delivered, ctx.Err()
		}
		delivered++
	}
}

// pollHTTPFallback degrades to HTTP polling through the fallback client.
//
// It returns true when gRPC is back (this stream's probe answered, or another
// stream already closed the circuit): the caller resumes streaming from
// as.lastSeq. It returns false when ctx is done or the consumer went away.
func (c *TopicStreamClient) pollHTTPFallback(ctx context.Context, topicPattern string, as *activeStream) bool {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	probeEvery := c.circuitProbe
	if probeEvery <= 0 {
		probeEvery = 30 * time.Second
	}
	probe := time.NewTicker(probeEvery)
	defer probe.Stop()

	for {
		select {
		case <-ctx.Done():
			return false
		case <-probe.C:
			if !c.circuitOpen.Load() {
				return true
			}
			pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := c.Ping(pingCtx)
			cancel()
			if err == nil {
				c.ResetCircuitBreaker()
				return true
			}
		case <-ticker.C:
			// A full page means more are waiting: fetch on at once rather
			// than one page per tick (see pollPageSize).
			for {
				full, ok := c.pollFallbackPage(ctx, topicPattern, as)
				if !ok {
					return false
				}
				if !full || ctx.Err() != nil {
					break
				}
			}
		}
	}
}

// pollFallbackPage fetches and delivers one page for pollHTTPFallback. It
// reports whether the page was full, and false for ok when the consumer
// went away.
func (c *TopicStreamClient) pollFallbackPage(ctx context.Context, topicPattern string, as *activeStream) (full, ok bool) {
	lastSeq := as.lastSeq.Load()
	if lastSeq < 0 {
		// Live start (WithLiveStart): take the server's last_seq as
		// the cursor and deliver nothing older. Wotan rejects a
		// negative after_seq.
		_, serverLast, err := c.httpClient.getMessagesPage(ctx, topicPattern, 0, 1)
		if err != nil {
			return false, true
		}
		var start int64
		if serverLast != nil {
			start = *serverLast
		}
		as.lastSeq.Store(start)
		return false, true
	}
	msgs, serverLast, err := c.httpClient.getMessagesPage(ctx, topicPattern, lastSeq, pollPageSize)
	if err != nil {
		return false, true
	}
	if next := nextCursor(lastSeq, serverLast); next != lastSeq {
		as.lastSeq.Store(next)
		lastSeq = next
	}
	polledFrom := lastSeq
	for _, msg := range msgs {
		// Never deliver at or below the cursor, whatever the server sent.
		if msg == nil || msg.Seq <= lastSeq {
			continue
		}
		// Advance past it even if the pattern filter drops it, or the
		// next poll fetches it again.
		as.lastSeq.Store(msg.Seq)
		lastSeq = msg.Seq
		// Client-side pattern filter
		if !MatchTopic(topicPattern, msg.Topic) {
			continue
		}
		if !as.sc.send(ctx, msg) {
			return false, false
		}
	}
	// Full only if it moved the cursor: a server that ignores after_seq
	// would otherwise be re-polled in a tight loop.
	return len(msgs) >= pollPageSize && lastSeq > polledFrom, true
}

// Ping calls the TopicPing RPC for health checking.
func (c *TopicStreamClient) Ping(ctx context.Context) error {
	req := &chatpb.TopicPingRequest{
		Timestamp: timestamppb.Now(),
	}

	resp, err := c.client.TopicPing(ctx, req)
	if err != nil {
		return fmt.Errorf("ping: %w", err)
	}

	if resp.Status != "ok" && resp.Status != "healthy" && resp.Status != "" {
		return fmt.Errorf("ping unhealthy: %s", resp.Status)
	}

	return nil
}

// Close cancels all active streams, drains inflight messages, and closes
// the underlying gRPC connection.
func (c *TopicStreamClient) Close() error {
	if c.closed.Swap(true) {
		return nil // already closed
	}

	// Cancel all active streams
	c.lifetime()
	c.lifeCancel()
	c.streamMu.Lock()
	for topic, as := range c.streams {
		as.cancel()
		as.sc.closeCh()
		delete(c.streams, topic)
	}
	c.streamMu.Unlock()

	// Close gRPC connection
	if c.conn != nil {
		return c.conn.Close()
	}

	return nil
}

// GetSubscriber returns the subscriber for a topic.
func (c *TopicStreamClient) GetSubscriber(topic string) (*Subscriber, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	sub, ok := c.subscribers[topic]
	return sub, ok
}

// IsApproved checks if subscription to topic is approved.
func (c *TopicStreamClient) IsApproved(topic string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	sub, ok := c.subscribers[topic]
	return ok && sub.Status == "approved"
}

// IsCircuitOpen returns whether the circuit breaker has tripped.
func (c *TopicStreamClient) IsCircuitOpen() bool {
	return c.circuitOpen.Load()
}

// ResetCircuitBreaker resets the circuit breaker and allows gRPC attempts again.
func (c *TopicStreamClient) ResetCircuitBreaker() {
	c.circuitOpen.Store(false)
	c.consecutiveFailures.Store(0)
}

// recordFailure increments the consecutive failure counter.
func (c *TopicStreamClient) recordFailure() {
	c.consecutiveFailures.Add(1)
}

// recordSuccess resets the consecutive failure counter.
func (c *TopicStreamClient) recordSuccess() {
	c.consecutiveFailures.Store(0)
}
