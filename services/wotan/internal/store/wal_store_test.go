// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package store

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"unheaded/services/wotan/internal/ringbuffer"
)

// What was pushed is there, signature and all, after a reopen: also what has
// left the hot cache, and past an entry that no longer decodes.
func TestWALStore_ReopenReadsBack(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	open := func() *WALStore {
		t.Helper()
		s, err := NewWALStore(dir, 2)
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
