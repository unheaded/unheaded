// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package ebpf

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	wotanClient "unheaded/pkg/wotan-client"
)

// lateWotan refuses the first joins, as a Wotan that is not up yet does, and
// streams only a joined topic, as wotanClient.Client does.
type lateWotan struct {
	mu      sync.Mutex
	refuse  int
	joined  map[string]bool
	streams chan string
}

func (l *lateWotan) Subscribe(_ context.Context, topic, _ string) (*wotanClient.Subscriber, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.refuse > 0 {
		l.refuse--
		return nil, errors.New("connection refused")
	}
	l.joined[topic] = true
	return &wotanClient.Subscriber{Topic: topic, Status: "approved"}, nil
}

func (l *lateWotan) StreamMessages(ctx context.Context, topic string) (<-chan *wotanClient.Message, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.joined[topic] {
		return nil, errors.New("not subscribed to topic " + topic)
	}
	l.streams <- topic
	return make(chan *wotanClient.Message), nil
}

func (l *lateWotan) Close() error { return nil }

// A Wotan that comes up after the dashboard is joined then: one refused join
// used to leave its topic unread until someone restarted the dashboard.
func TestIngestor_JoinsAWotanThatComesLater(t *testing.T) {
	wotan := &lateWotan{refuse: len(Topics) + 3, joined: map[string]bool{}, streams: make(chan string, 2*len(Topics))}
	cfg := DefaultIngestorConfig()
	ing := NewIngestor(cfg, wotan, nil)
	ing.rejoin = time.Millisecond
	if err := ing.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	deadline := time.After(20 * time.Second)
	for len(seen) < len(Topics) {
		select {
		case topic := <-wotan.streams:
			seen[topic] = true
		case <-deadline:
			t.Fatalf("%d of %d topics streamed after Wotan came up", len(seen), len(Topics))
		}
	}
}

func flowKeyN(i int) FlowKey {
	return FlowKey{SrcAddr: "10.0.0.1", DstAddr: "10.0.0.2", SrcPort: uint16(i), DstPort: 443, Protocol: 6}
}

// At the cap the oldest flow goes, not the one just seen; and flow events are
// held to the cap as packets are.
func TestFlowGraph_TheCapDropsTheOldest(t *testing.T) {
	base := time.Now().Add(-time.Second)
	at := func(i int) uint64 { return uint64(base.Add(time.Duration(i) * time.Millisecond).UnixNano()) }

	packets := NewFlowGraph(FlowGraphConfig{MaxFlows: 2, TTL: time.Minute})
	flows := NewFlowGraph(FlowGraphConfig{MaxFlows: 2, TTL: time.Minute})
	for i := 1; i <= 3; i++ {
		packets.IngestPacket(&PacketEvent{TimestampNs: at(i), FlowKey: flowKeyN(i), PacketLen: 1})
		flows.IngestFlow(&FlowEvent{TimestampNs: at(i), FlowKey: flowKeyN(i), FlowState: FlowState{State: StateEstablished}})
	}
	for name, fg := range map[string]*FlowGraph{"packets": packets, "flow events": flows} {
		got := map[uint16]bool{}
		for _, f := range fg.GetActiveFlows() {
			got[f.Key.SrcPort] = true
		}
		if len(got) != 2 || !got[2] || !got[3] {
			t.Errorf("%s: kept flows %v, want the two newest", name, got)
		}
	}
}
