// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package cluster

import (
	"context"
	"errors"
	"testing"

	chatpb "unheaded/services/wotan/proto"
)

// An entry the local store refused is tried again before any later one. The
// loop used to read on, and the next entry that applied moved the cursor past
// the refused one, which was then never asked for again.
func TestReplication_AFailedApplyIsRetriedBeforeLaterEntries(t *testing.T) {
	sb := newStandby(t, primaryWith(t, unsignedMessage("logs.x", "a"), unsignedMessage("logs.x", "b")))
	record := sb.ApplyFunc
	failed := false
	sb.ApplyFunc = func(ctx context.Context, e *chatpb.WALEntry) error {
		if !failed {
			failed = true
			return errors.New("disk full")
		}
		return record(ctx, e)
	}

	applied := sb.catchUp(t, 2)

	var got []uint64
	for _, e := range applied {
		got = append(got, e.Sequence)
	}
	if len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Fatalf("applied sequences %v, want [1 2]", got)
	}
}
