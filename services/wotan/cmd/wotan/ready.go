// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"

	"github.com/google/uuid"

	"unheaded/pkg/httputil"
	"unheaded/services/wotan/internal/api"
	"unheaded/services/wotan/internal/store"
)

// busReady is what /ready answers: whether the bus can take a message now.
// /health stays "the process answers": the container's health check reads
// that one (ADR-116, S-MONITOR-MONITORS fix list).
//
// Wotan depends on nothing outside itself, so nothing outside is asked and
// nothing here waits: each condition is a value somebody else already set.
type busReady struct {
	// grpc: the gRPC listener is open. Nearly every publisher and every
	// stream comes in there, and it opens after the HTTP one.
	grpc atomic.Bool
	// draining: the stop has begun.
	draining atomic.Bool
	// topics and admin: with an empty auto_approve list and no admin
	// endpoint to approve by hand, no publisher can ever be admitted. East
	// ran that way for weeks (2026-10-20) and called itself ready.
	topics *api.TopicConfig
	admin  bool
	// identity: auth is on, so a self-reported name admits nobody.
	identity bool
	// store is the opt-in message log; nil for the in-memory default.
	store *watchedStore
}

// why names what keeps the bus from taking a message, or "".
func (b *busReady) why() string {
	switch {
	case b.draining.Load():
		return "stopping"
	case !b.grpc.Load():
		return "the gRPC listener is not open"
	case !b.admin && !b.topics.AdmitsAnyone(b.identity):
		return "topics.auto_approve is empty: no publisher is admitted"
	case b.store != nil && b.store.failed.Load():
		return "the message store refused the last write"
	}
	return ""
}

func (b *busReady) handler(w http.ResponseWriter, _ *http.Request) {
	if why := b.why(); why != "" {
		httputil.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not ready", "reason": why})
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

// watchedStore remembers whether the store took the last message.
type watchedStore struct {
	store.MessageStore
	failed atomic.Bool
}

// Push is the store's own. A message the store finds invalid says nothing
// about the store.
func (s *watchedStore) Push(ctx context.Context, msg *store.Message) (uuid.UUID, bool, error) {
	id, over, err := s.MessageStore.Push(ctx, msg)
	if !errors.Is(err, store.ErrInvalidMessage) {
		s.failed.Store(err != nil)
	}
	return id, over, err
}
