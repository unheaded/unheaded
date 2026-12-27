// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package store

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"

	"unheaded/services/wotan/internal/ringbuffer"
)

// What was pushed is there, signature and all, after a reopen: also what has
// left the hot cache, and past an entry that no longer decodes.
func TestWALStore_ReopenReadsBack(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	var back []string
	open := func() *WALStore {
		t.Helper()
		s, err := NewWALStore(dir, 2, func(m *Message) { back = append(back, m.Content) })
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	var ids []uuid.UUID
	for i, c := range []string{"a", "b", "c", "d"} {
		if i == 1 {
			if _, err := s.wal.Write(ctx, []byte("not a message")); err != nil {
				t.Fatal(err)
			}
		}
		m := newTestMessage("config.x", c)
		m.Signed = &ringbuffer.Signature{Sender: "heimdall", Signature: []byte{1}}
		if _, _, err := s.Push(ctx, m); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, m.ID)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s = open()
	defer func() { _ = s.Close() }()
	if fmt.Sprint(back) != "[a b c d]" {
		t.Errorf("the reopen gave %v, want all four, oldest first", back)
	}
	for i, want := range []string{"a", "b", "c", "d"} {
		m, err := s.Get(ctx, ids[i])
		if err != nil {
			t.Fatalf("%s after a reopen: %v", want, err)
		}
		if m.Content != want || m.Signed == nil || m.Signed.Sender != "heimdall" {
			t.Errorf("read back %q signed %+v, want %q", m.Content, m.Signed, want)
		}
	}
}

// Only the newest messages stay in memory whole; the others are read back. A
// store that is closed takes and gives nothing.
func TestWALStore_BoundAndClosed(t *testing.T) {
	ctx := context.Background()
	s, err := NewWALStore(t.TempDir(), 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	var first *Message
	for i := range 5 {
		m := newTestMessage("logs.x", string(rune('a'+i)))
		if i == 0 {
			first = m
		}
		if _, _, err := s.Push(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	if len(s.hot) != 2 {
		t.Errorf("%d messages in memory, want 2", len(s.hot))
	}
	if n, err := s.Count(ctx); n != 5 || err != nil {
		t.Errorf("Count = %d, %v, want 5", n, err)
	}
	if m, err := s.Get(ctx, first.ID); err != nil || m.Content != "a" {
		t.Errorf("the first message: %+v, %v", m, err)
	}
	if _, err := s.Get(ctx, uuid.New()); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown id: %v, want ErrNotFound", err)
	}

	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	_, _, perr := s.Push(ctx, newTestMessage("logs.x", "late"))
	_, gerr := s.Get(ctx, first.ID)
	_, cerr := s.Count(ctx)
	for what, err := range map[string]error{"Push": perr, "Get": gerr, "Count": cerr, "Close": s.Close()} {
		if !errors.Is(err, ErrStoreClosed) {
			t.Errorf("%s after Close: %v, want ErrStoreClosed", what, err)
		}
	}
}
