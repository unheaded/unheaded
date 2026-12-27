// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package wotan

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"unheaded/services/wotan/internal/metrics"
	"unheaded/services/wotan/internal/ringbuffer"
)

// The event that finds a subscriber's buffer full ends its intake: Full is
// closed, that is counted once, and what the buffer holds has no hole.
func TestPublish_AFullSubscriberTakesNothingMore(t *testing.T) {
	m := metrics.Get()
	if m == nil {
		m = metrics.Initialize("wotan_drop_test")
	}
	full := m.StreamErrors.WithLabelValues("drops", "subscriber_buffer_full")
	before := full.Value()

	b := NewWotan()
	sub := b.Subscribe("drops", uuid.New(), 1)
	defer b.Unsubscribe(sub)
	other := b.Subscribe("drops", uuid.New(), 10)
	defer b.Unsubscribe(other)
	publish := func(seq int64) {
		b.PublishMessageCreated(&ringbuffer.Message{ID: uuid.New(), RoomID: "drops", Seq: seq, Timestamp: time.Now()})
	}
	publish(1)
	select {
	case <-sub.Full:
		t.Fatal("Full is closed with nothing missed")
	default:
	}
	publish(2)
	select {
	case <-sub.Full:
	default:
		t.Fatal("Full is open after a miss")
	}
	if ev := <-sub.Channel; ev.Message.Seq != 1 {
		t.Fatalf("got seq %d, want 1", ev.Message.Seq)
	}
	publish(3) // there is room now, but 2 is missing
	if n := len(sub.Channel); n != 0 {
		t.Fatalf("%d events after the missed one", n)
	}
	if n := len(other.Channel); n != 3 {
		t.Errorf("the other subscriber has %d of 3 events", n)
	}
	if got := full.Value() - before; got != 1 {
		t.Fatalf("counted %v times, want 1", got)
	}
}

// One subscription over several rooms gets their events in one order, counts
// in each room, and goes from all of them.
func TestJoin_OneSubscriptionOverSeveralRooms(t *testing.T) {
	b := NewWotan()
	sub := b.Subscribe("a", uuid.New(), 10)
	b.Join(sub, "b")
	b.Join(sub, "b") // no-op
	for i, id := range []string{"b", "a", "b"} {
		b.PublishMessageCreated(&ringbuffer.Message{ID: uuid.New(), RoomID: id, Seq: int64(i + 1)})
	}
	if n := len(sub.Channel); n != 3 {
		t.Fatalf("%d events, want 3", n)
	}
	for want := int64(1); want <= 3; want++ {
		if ev := <-sub.Channel; ev.Message.Seq != want {
			t.Errorf("got seq %d, want %d", ev.Message.Seq, want)
		}
	}
	if a, bb := b.GetSubscriptionCount("a"), b.GetSubscriptionCount("b"); a != 1 || bb != 1 {
		t.Errorf("counts %d and %d, want 1 and 1", a, bb)
	}
	b.Unsubscribe(sub)
	if n := b.GetTotalSubscriptions(); n != 0 {
		t.Errorf("%d subscriptions left", n)
	}
	b.Join(sub, "c") // its channel is closed: a publish to it would panic
	b.PublishMessageCreated(&ringbuffer.Message{ID: uuid.New(), RoomID: "c"})
	b.Unsubscribe(sub)

	closing := b.Subscribe("a", uuid.New(), 1)
	b.Join(closing, "b")
	b.Close()
	if _, open := <-closing.Channel; open {
		t.Error("Close left the channel open")
	}
}
