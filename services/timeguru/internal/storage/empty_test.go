// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package storage

import (
	"context"
	"errors"
	"testing"

	"unheaded/services/timeguru/internal/timeline"
)

// The Well's rows follow the timeline: an empty one, from a file caught half
// written or a body of the wrong shape, must not delete them all.
func TestAnEmptyTimelineDeletesNothing(t *testing.T) {
	ctx := context.Background()
	w := newFakeWell()
	s := New()
	if err := s.Attach(ctx, w); err != nil {
		t.Fatal(err)
	}
	if err := s.Load(ctx, parseFixture(t), w.now); err != nil {
		t.Fatal(err)
	}
	had := len(w.rows)
	empty := &timeline.Timeline{Version: "1.0.0"}
	if err := s.Load(ctx, empty, w.now); !errors.Is(err, ErrRefused) || !errors.Is(err, ErrEmptyTimeline) {
		t.Errorf("load: %v", err)
	}
	if err := s.SaveTimeline(ctx, empty); !errors.Is(err, ErrEmptyTimeline) {
		t.Errorf("import: %v", err)
	}
	if len(w.rows) != had || had == 0 {
		t.Errorf("%d rows, had %d", len(w.rows), had)
	}
	if tl, err := s.GetTimeline(ctx); err != nil || len(tl.Milestones) != had {
		t.Errorf("served: %+v, %v", tl, err)
	}
}
