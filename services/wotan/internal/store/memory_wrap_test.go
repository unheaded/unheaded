// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package store

import (
	"context"
	"testing"

	"unheaded/services/wotan/internal/ringbuffer"
)

// A delete from a full buffer leaves its oldest message somewhere other than
// slot 0. The readers took slot 0 for the oldest: they missed messages, and
// Stats read an empty slot.
func TestMemoryStore_ReadsAfterADeleteFromAWrappedBuffer(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryStore(3)
	var msgs []*Message
	for _, c := range []string{"a", "b", "c", "d"} { // d takes a's slot
		m := newTestMessage("room1", c)
		msgs = append(msgs, m)
		if _, _, err := s.Push(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Delete(ctx, msgs[1].ID, msgs[1].CreatorID, "b"); err != nil {
		t.Fatal(err)
	}

	contents := func() string {
		t.Helper()
		it, err := s.Query(ctx, QueryOptions{Ascending: true})
		if err != nil {
			t.Fatal(err)
		}
		var got string
		for it.Next(ctx) {
			got += it.Message().Content
		}
		return got
	}
	if got := contents(); got != "cd" {
		t.Errorf("Query = %q, want cd", got)
	}
	if _, err := s.Get(ctx, msgs[3].ID); err != nil {
		t.Errorf("Get(d): %v", err)
	}
	st, err := s.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !st.OldestTimestamp.Equal(msgs[2].Timestamp) || !st.NewestTimestamp.Equal(msgs[3].Timestamp) {
		t.Errorf("Stats: oldest %v newest %v, want c and d", st.OldestTimestamp, st.NewestTimestamp)
	}

	// And the ring goes on: e fills the free slot, f drops c.
	for _, c := range []string{"e", "f"} {
		if _, _, err := s.Push(ctx, newTestMessage("room1", c)); err != nil {
			t.Fatal(err)
		}
	}
	if got := contents(); got != "def" {
		t.Errorf("Query after two more = %q, want def", got)
	}
	if err := s.Delete(ctx, msgs[3].ID, msgs[3].CreatorID, "d"); err != nil {
		t.Fatal(err)
	}
	if got := contents(); got != "ef" {
		t.Errorf("Query after the second delete = %q, want ef", got)
	}
}

// Message.Signed is part of a stored message whatever the store (FND-020).
func TestMemoryStore_KeepsTheSignature(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryStore(3)
	m := newTestMessage("config.x", "v1")
	m.Signed = &ringbuffer.Signature{Sender: "heimdall", Signature: []byte{1}, PublicKey: []byte{2}, Algorithm: "x", SignedAtUnixMs: 3}
	if _, _, err := s.Push(ctx, m); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Signed == nil || got.Signed.Sender != "heimdall" {
		t.Fatalf("read back without its signature: %+v", got.Signed)
	}
}
