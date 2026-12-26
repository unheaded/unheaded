// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"testing"
	"time"

	wotanClient "unheaded/pkg/wotan-client"
)

// heardBus gives the subscriber one snapshot: a decoy touched two hours ago.
type heardBus struct{ t *testing.T }

func (b heardBus) SubscribeWithRetry(_ context.Context, _, _ string, on func(*wotanClient.Message)) error {
	on(&wotanClient.Message{Payload: `{"snapshot":[{"fingerprint":"d","alertname":"HoneypotTouched","severity":"critical","host":"east","starts_at":"` +
		time.Now().Add(-2*time.Hour).UTC().Format(time.RFC3339) + `"}]}`})
	return nil
}

// The worker goes on after an hour of an outsider's alert, and an unusable
// setting stops it before it starts.
func TestWorkerHoldIsBounded(t *testing.T) {
	hold, err := workerHold(t.Context(), heardBus{t}, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		held, why := hold()
		if !held && why != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("held %v %q, want going on and saying so", held, why)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := workerHold(t.Context(), heardBus{t}, func(string) string { return "soon" }); err == nil {
		t.Error("CRITICAL_ALERT_OUTSIDER_HOLD=soon accepted")
	}
}
