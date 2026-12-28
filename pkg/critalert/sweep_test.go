// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package critalert

import (
	"context"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	wotanClient "unheaded/pkg/wotan-client"
)

type silentSub struct{ onMsg func(*wotanClient.Message) }

func (s *silentSub) SubscribeWithRetry(ctx context.Context, _, _ string, onMsg func(*wotanClient.Message)) error {
	s.onMsg = onMsg
	<-ctx.Done()
	return ctx.Err()
}

// A publisher that goes silent turns the exported state to unknown, though
// nobody asks this tracker anything: the gauge is what an alert reads.
func TestASilentPublisherIsSeenWithoutAnyoneAsking(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		s := &silentSub{}
		Attach(ctx, s, "t")
		synctest.Wait()
		s.onMsg(msg(snapJSON()))
		shown := func(state string) float64 {
			v, ok := seriesValue(t, stateGauge, "unheaded_critical_alerts_state", `state="`+state+`"`)
			if !ok {
				t.Fatalf("no series for %s", state)
			}
			return v
		}
		time.Sleep(14 * time.Minute)
		synctest.Wait()
		if shown("ok") != 1 || shown("unknown") != 0 {
			t.Errorf("after 14 minutes: ok %v, unknown %v", shown("ok"), shown("unknown"))
		}
		time.Sleep(3 * time.Minute)
		synctest.Wait()
		if shown("ok") != 0 || shown("unknown") != 1 {
			t.Errorf("after 17 minutes of silence: ok %v, unknown %v", shown("ok"), shown("unknown"))
		}
	})
}

// What is refused changes nothing: not the alerts, and not the time the
// publisher was last heard.
func TestWhatIsRefusedChangesNothing(t *testing.T) {
	long := strings.Repeat("x", MaxField+1)
	for name, m := range map[string]*wotanClient.Message{
		"none":                   nil,
		"a deleted one":          {Payload: msg(alertJSON("new", "firing")).Payload, Deleted: true},
		"a second object":        msg(alertJSON("new", "firing") + `{}`),
		"over the bound":         msg(alertJSON("new", "firing") + strings.Repeat(" ", 64<<10)),
		"another status":         msg(alertJSON("new", "pending")),
		"no fingerprint":         msg(alertJSON("", "firing")),
		"a long fingerprint":     msg(alertJSON(long, "firing")),
		"a snapshot and a host":  msg(strings.Replace(snapJSON("new"), "{", `{"host":"h",`, 1)),
		"a snapshot, no print":   msg(snapJSON("new", "")),
		"a snapshot, long print": msg(snapJSON("new", long)),
	} {
		tr, c, _ := newTestTracker(t)
		tr.Handle(msg(alertJSON("old", "firing")))
		c.add(SilentAfter)
		tr.Handle(m)
		if a := tr.Active(); len(a) != 1 || a[0].Fingerprint != "old" {
			t.Errorf("%s: %+v", name, a)
		}
		c.add(time.Second)
		if s := tr.State(); s != Unknown {
			t.Errorf("%s: %s, but the publisher has been heard since", name, s)
		}
	}
}

// A full table still takes the word that one of its own alerts fires on.
func TestAFullTableHearsItsOwn(t *testing.T) {
	tr, c, _ := newTestTracker(t)
	fps := make([]string, MaxActive)
	for i := range fps {
		fps[i] = strings.Repeat("a", i%100+1) + string(rune('A'+i/100))
	}
	tr.Handle(msg(snapJSON(fps...)))
	c.add(SilentAfter)
	tr.Handle(msg(alertJSON(fps[0], "firing")))
	c.add(time.Second)
	if s := tr.State(); s != Firing || len(tr.Active()) != MaxActive {
		t.Errorf("%s with %d alerts", s, len(tr.Active()))
	}
	h := tr.Health()
	if h["state"] != "firing" || h["active"] != MaxActive {
		t.Errorf("health: %v", h)
	}
	got := []string{}
	for _, a := range tr.Active() {
		got = append(got, a.Fingerprint)
	}
	if !slices.IsSorted(got) {
		t.Error("the alerts are not in the order of their fingerprints")
	}
}

func TestNoTrackerHoldsNothing(t *testing.T) {
	var tr *Tracker
	if held, why := tr.Hold(); held || why != "" {
		t.Errorf("%v %q", held, why)
	}
	if s := tr.State(); s != Unknown {
		t.Errorf("%s, want unknown", s)
	}
}
