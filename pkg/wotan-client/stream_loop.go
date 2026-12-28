// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package wotanClient

import (
	"context"
	"errors"
	"log"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	chatpb "unheaded/services/wotan/proto"
)

// refusedDelayMax caps the wait between tries of a refused topic stream.
const refusedDelayMax = 5 * time.Minute

// ErrNoStreamTransport is StreamMessages on a client with no gRPC address
// that was not built WithHTTPPollStreams (ADR-147 Phase 6).
var ErrNoStreamTransport = errors.New("wotan client: no gRPC address; streaming needs one (WithHTTPPollStreams for a tool that must poll)")

// streamLoop runs one topic's stream for its whole life (ADR-147 Phase 6,
// Developer D1, D2, D5). It streams over gRPC from the last delivered seq;
// when gRPC fails past its reconnect budget it marks the client degraded
// (which starts the re-probe) and polls over HTTP from the same seq; when
// the re-probe promotes gRPC it stops polling and opens gRPC again from the
// seq the poller last delivered.
//
// One goroutine does both, so the hand-over needs no lock: the poller has
// stopped before the gRPC stream opens, and both move one cursor. Before
// this loop a stream that fell back to HTTP polled for good (68 GET/s on
// west, 2026-11-15), and Health said "gRPC" while it did.
func (c *Client) streamLoop(ctx context.Context, topic, displayName string, sc *safeChannel) {
	defer c.endStream(topic, sc)
	var cursor int64
	if collectOptions(c.opts).liveStreams {
		cursor = -1 // live start: see WithLiveStreams and pollUntil
	}
	var gsub *Subscriber
	for {
		if c.streamOver(ctx, sc) {
			return
		}
		if c.IsGRPCHealthy() {
			var cont bool
			gsub, cont = c.grpcPhase(ctx, topic, displayName, gsub, sc, &cursor)
			if !cont {
				return
			}
			continue
		}
		if !c.pollUntil(ctx, topic, sc, &cursor, c.IsGRPCHealthy) {
			return
		}
	}
}

// streamOver reports whether the caller ended the stream: ctx done, the
// channel closed, or the client closed (Close closes only the newest channel
// of a topic).
func (c *Client) streamOver(ctx context.Context, sc *safeChannel) bool {
	if ctx.Err() != nil || c.isClosed() {
		return true
	}
	select {
	case <-sc.done:
		return true
	default:
		return false
	}
}

// grpcPhase streams topic over gRPC from *cursor, reconnecting on transient
// errors within the gRPC client's budget (maxRetries per outage, the delay
// growing 1.5x to 10 s; a stream that delivered or stayed up healthyAge
// starts a fresh budget). Wotan refusing this topic (isTopicRefusal) is
// not a transport failure (REV-9): it is counted and logged for the topic,
// and the stream is tried again on gRPC after refusedDelay, doubling to
// refusedDelayMax; the client stays on gRPC, so the other topics do not
// fall to HTTP polling and back on every re-probe. It returns false when
// the caller ended the stream, true after degrading the client to HTTP
// (the caller polls).
func (c *Client) grpcPhase(ctx context.Context, topic, displayName string, gsub *Subscriber, sc *safeChannel, cursor *int64) (*Subscriber, bool) {
	gc, err := c.getOrCreateGRPCClient()
	if err == nil && gsub == nil {
		gsub, err = gc.Subscribe(ctx, topic, displayName)
	}
	if err != nil {
		c.degradeToHTTP()
		return gsub, true
	}
	c.setStreamTransport(topic, streamGRPC)

	retries, delay := 0, gc.retryDelay
	healthyAge := gc.healthyAge
	if healthyAge == 0 {
		healthyAge = 30 * time.Second
	}
	firstRefused := gc.refusedDelay
	if firstRefused == 0 {
		firstRefused = 5 * time.Second
	}
	refusedWait := firstRefused
	for {
		start := time.Now()
		delivered, err := gc.streamMessagesSingle(ctx, topic, gsub, sc, cursor)
		if c.streamOver(ctx, sc) {
			return gsub, false
		}
		if delivered > 0 || time.Since(start) >= healthyAge {
			retries, delay = 0, gc.retryDelay
			refusedWait = firstRefused
		}
		if isTopicRefusal(err) {
			code := status.Code(err).String()
			wotanClientStreamRefused.WithLabelValues(topic, code).Inc()
			log.Printf("[WARN] wotan_client: Wotan refused the stream for %s (%s: %s); the client stays on gRPC, retrying this topic in %s", topic, code, status.Convert(err).Message(), refusedWait)
			select {
			case <-time.After(refusedWait):
			case <-ctx.Done():
				return gsub, false
			case <-sc.done:
				return gsub, false
			}
			refusedWait = min(refusedWait*2, refusedDelayMax)
			continue
		}
		if isTransientError(err) && retries < gc.maxRetries {
			retries++
			select {
			case <-time.After(delay):
			case <-ctx.Done():
				return gsub, false
			case <-sc.done:
				return gsub, false
			}
			delay = min(time.Duration(float64(delay)*1.5), 10*time.Second)
			continue
		}
		c.degradeToHTTP()
		return gsub, true
	}
}

// isTopicRefusal reports whether err is Wotan refusing this topic's stream
// (its permissions, the caller's identity, the topic, the request, or no
// place left for one more subscriber), as
// opposed to the transport failing: HTTP polling would be refused the same,
// so a refusal must not degrade the client.
func isTopicRefusal(err error) bool {
	st, ok := status.FromError(err)
	if !ok || err == nil {
		return false
	}
	switch st.Code() {
	case codes.PermissionDenied, codes.Unauthenticated, codes.NotFound, codes.InvalidArgument, codes.FailedPrecondition, codes.ResourceExhausted:
		return true
	default:
		return false
	}
}

// openTopicStream is the one call that opens a Wotan topic stream
// (policy_test.go TestOneStreamOpener): the gRPC client, the topic stream
// client, their streams and their one-shot reads all come through here.
func openTopicStream(ctx context.Context, cl chatpb.TopicStreamClient, req *chatpb.TopicStreamRequest) (grpc.ServerStreamingClient[chatpb.TopicEvent], error) {
	return cl.StreamTopics(ctx, req)
}
