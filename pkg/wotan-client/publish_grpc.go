// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

package wotanClient

import (
	"context"
	"errors"
	"fmt"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// PublishPreferGRPC publishes payload on topic over gRPC while the client's
// gRPC side is healthy (one PublishTopic call; Wotan admits the publisher
// itself, so no HTTP join is made), and over HTTP otherwise, joining topic
// as displayName first. A gRPC link that fails degrades the client (the
// re-probe brings gRPC back) and the message goes over HTTP, unless it had
// left when the deadline passed: then Wotan may have it, and
// ErrPublishUnconfirmed is returned. A refusal is returned as is, ResourceExhausted among them: one
// topic or one member too many, which HTTP is refused too.
//
// It is for a high-rate publisher such as the trace collector, which kept
// a TopicStreamClient beside its Client only to publish over gRPC
// (ADR-147 Phase 7: one Wotan client per process).
func (c *Client) PublishPreferGRPC(ctx context.Context, topic, displayName string, payload []byte) error {
	if c.grpcAddr != "" && c.IsGRPCHealthy() {
		err := c.publishGRPC(ctx, topic, displayName, payload)
		if err == nil {
			return nil
		}
		if !isTransientError(err) || status.Code(err) == codes.ResourceExhausted {
			return err
		}
		c.degradeToHTTP()
		if errors.Is(err, ErrPublishUnconfirmed) {
			c.countFallback("unconfirmed", 1)
			return err
		}
	}
	return c.publishJoined(ctx, topic, displayName, payload)
}

// publishJoined publishes over HTTP and joins topic as displayName first when
// this client has not. With no time left even for that, the message waits in
// the queue like any other that could not leave, and the flush joins.
func (c *Client) publishJoined(ctx context.Context, topic, displayName string, payload []byte) error {
	c.publishJoinMu.Lock()
	_, joined := c.GetSubscriber(topic)
	if !joined {
		if _, err := c.Subscribe(ctx, topic, displayName); err != nil {
			c.publishJoinMu.Unlock()
			if ctx.Err() != nil && bufferable(topic) {
				c.enqueue(pendingMessage{topic: topic, joinAs: displayName, payload: payload})
				return fmt.Errorf("join %s (message buffered for retry): %w", topic, err)
			}
			return fmt.Errorf("join %s: %w", topic, err)
		}
	}
	c.publishJoinMu.Unlock()
	return c.Publish(ctx, topic, payload)
}

// deadlinePassed reports whether a gRPC call ended because its time was up,
// which says nothing about whether the server did what was asked.
func deadlinePassed(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || status.Code(err) == codes.DeadlineExceeded
}

func (c *Client) publishGRPC(ctx context.Context, topic, displayName string, payload []byte) error {
	gc, err := c.getOrCreateGRPCClient()
	if err != nil {
		return err
	}
	if _, ok := gc.GetSubscriber(topic); !ok {
		if _, err := gc.Subscribe(ctx, topic, displayName); err != nil {
			return err
		}
	}
	return gc.Publish(ctx, topic, payload)
}
