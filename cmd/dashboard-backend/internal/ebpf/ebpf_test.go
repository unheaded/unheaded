// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package ebpf

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	wotanClient "unheaded/pkg/wotan-client"
)

// === Type Parsing Tests ===

func TestParsePacketEvent(t *testing.T) {
	raw := `{"timestamp_ns":1000000000,"trace_id":{"high":1,"low":2},"flow_key":{"src_addr":"10.0.0.1","dst_addr":"10.0.0.2","src_port":8080,"dst_port":443,"protocol":6},"packet_len":1500,"action":"pass","direction":"ingress"}`
	e, err := ParsePacketEvent([]byte(raw))
	if err != nil {
		t.Fatalf("parse error: %v", err)
	}
	if e.PacketLen != 1500 {
		t.Errorf("packet_len = %d, want 1500", e.PacketLen)
	}
	if e.FlowKey.SrcAddr != "10.0.0.1" {
		t.Errorf("src_addr = %q, want 10.0.0.1", e.FlowKey.SrcAddr)
	}
	if e.Action != ActionPass {
		t.Errorf("action = %q, want pass", e.Action)
	}
	if e.Direction != DirectionIngress {
		t.Errorf("direction = %q, want ingress", e.Direction)
	}
	if e.TraceID.High != 1 || e.TraceID.Low != 2 {
		t.Errorf("trace_id = %v, want {1,2}", e.TraceID)
	}
}

func TestParseFlowEvent(t *testing.T) {
	raw := `{"timestamp_ns":2000000000,"flow_key":{"src_addr":"10.0.0.1","dst_addr":"10.0.0.2","src_port":8080,"dst_port":443,"protocol":6},"flow_state":{"trace_id":{"high":1,"low":2},"start_ns":1000000000,"last_seen_ns":2000000000,"packets_in":10,"packets_out":5,"bytes_in":15000,"bytes_out":2500,"state":"established"},"event_type":"state_change"}`
	e, err := ParseFlowEvent([]byte(raw))
	if err != nil {
		t.Fatalf("parse error: %v", err)
	}
	if e.EventType != FlowStateChange {
		t.Errorf("event_type = %q, want state_change", e.EventType)
	}
	if e.FlowState.State != StateEstablished {
		t.Errorf("state = %q, want established", e.FlowState.State)
	}
	if e.FlowState.PacketsIn != 10 {
		t.Errorf("packets_in = %d, want 10", e.FlowState.PacketsIn)
	}
}

func TestParseLatencyEvent(t *testing.T) {
	raw := `{"timestamp_ns":3000000000,"trace_id":{"high":0,"low":42},"pid":1234,"tid":1234,"latency_ns":500000,"operation":"tcp_send"}`
	e, err := ParseLatencyEvent([]byte(raw))
	if err != nil {
		t.Fatalf("parse error: %v", err)
	}
	if e.Operation != OpTcpSend {
		t.Errorf("operation = %q, want tcp_send", e.Operation)
	}
	if e.LatencyNs != 500000 {
		t.Errorf("latency_ns = %d, want 500000", e.LatencyNs)
	}
	if e.LatencyDuration() != 500*time.Microsecond {
		t.Errorf("LatencyDuration() = %v, want 500µs", e.LatencyDuration())
	}
}

func TestParseSyscallEvent(t *testing.T) {
	raw := `{"timestamp_ns":4000000000,"pid":100,"tid":100,"uid":1000,"gid":1000,"syscall_nr":1,"args":[0,0,0,0,0,0],"ret":0,"comm":"curl","event_type":"exit"}`
	e, err := ParseSyscallEvent([]byte(raw))
	if err != nil {
		t.Fatalf("parse error: %v", err)
	}
	if e.Comm != "curl" {
		t.Errorf("comm = %q, want curl", e.Comm)
	}
	if e.EventType != SyscallExit {
		t.Errorf("event_type = %q, want exit", e.EventType)
	}
}

func TestParseInvalidJSON(t *testing.T) {
	if _, err := ParsePacketEvent([]byte("not json")); err == nil {
		t.Error("expected error for invalid JSON")
	}
	if _, err := ParseFlowEvent([]byte("{")); err == nil {
		t.Error("expected error for incomplete JSON")
	}
}

// === FlowGraph Tests ===

func TestFlowGraph_IngestPacket(t *testing.T) {
	fg := NewFlowGraph(FlowGraphConfig{TTL: 30 * time.Second, MaxFlows: 100})

	e := &PacketEvent{
		TimestampNs: uint64(time.Now().UnixNano()),
		FlowKey:     FlowKey{SrcAddr: "10.0.0.1", DstAddr: "10.0.0.2", SrcPort: 8080, DstPort: 443, Protocol: 6},
		PacketLen:   1500,
		Direction:   DirectionIngress,
	}

	fg.IngestPacket(e)
	if fg.ActiveFlowCount() != 1 {
		t.Fatalf("active flows = %d, want 1", fg.ActiveFlowCount())
	}

	flows := fg.GetActiveFlows()
	if flows[0].PacketsIn != 1 {
		t.Errorf("packets_in = %d, want 1", flows[0].PacketsIn)
	}
	if flows[0].BytesIn != 1500 {
		t.Errorf("bytes_in = %d, want 1500", flows[0].BytesIn)
	}

	// Add egress packet to same flow
	e2 := &PacketEvent{
		TimestampNs: uint64(time.Now().UnixNano()),
		FlowKey:     e.FlowKey,
		PacketLen:   500,
		Direction:   DirectionEgress,
	}
	fg.IngestPacket(e2)
	if fg.ActiveFlowCount() != 1 {
		t.Fatalf("active flows = %d, want 1 (same flow)", fg.ActiveFlowCount())
	}

	flows = fg.GetActiveFlows()
	if flows[0].PacketsOut != 1 || flows[0].BytesOut != 500 {
		t.Errorf("egress: packets=%d bytes=%d, want 1/500", flows[0].PacketsOut, flows[0].BytesOut)
	}
}

func TestFlowGraph_IngestFlow(t *testing.T) {
	fg := NewFlowGraph(FlowGraphConfig{})

	e := &FlowEvent{
		TimestampNs: uint64(time.Now().UnixNano()),
		FlowKey:     FlowKey{SrcAddr: "10.0.0.1", DstAddr: "10.0.0.2", SrcPort: 8080, DstPort: 443, Protocol: 6},
		FlowState:   FlowState{State: StateEstablished, PacketsIn: 10, BytesIn: 15000},
		EventType:   FlowNew,
	}
	fg.IngestFlow(e)
	if fg.ActiveFlowCount() != 1 {
		t.Fatalf("active flows = %d, want 1", fg.ActiveFlowCount())
	}

	// Close the flow
	e2 := &FlowEvent{
		TimestampNs: uint64(time.Now().UnixNano()),
		FlowKey:     e.FlowKey,
		FlowState:   FlowState{State: StateClosed},
		EventType:   FlowExpired,
	}
	fg.IngestFlow(e2)
	if fg.ActiveFlowCount() != 0 {
		t.Fatalf("active flows = %d, want 0 after close", fg.ActiveFlowCount())
	}
}

// An expired flow leaves the graph whatever its last TCP state: the
// collector expires flows that went idle or left the BPF map, and on east
// the expired events carried "established" as well as "closed".
func TestFlowGraph_ExpiredFlowRemovedInAnyState(t *testing.T) {
	fg := NewFlowGraph(FlowGraphConfig{})
	key := FlowKey{SrcAddr: "127.0.0.1", DstAddr: "127.0.0.1", SrcPort: 19005, DstPort: 51738, Protocol: 6}
	fg.IngestFlow(&FlowEvent{TimestampNs: 857754687850080, FlowKey: key, FlowState: FlowState{State: StateEstablished}, EventType: FlowNew})
	fg.IngestFlow(&FlowEvent{TimestampNs: 860868687778555, FlowKey: key, FlowState: FlowState{State: StateEstablished, PacketsIn: 3}, EventType: FlowExpired})
	if n := fg.ActiveFlowCount(); n != 0 {
		t.Errorf("active flows = %d after expiry, want 0", n)
	}
	// An expiry for a flow never seen adds nothing.
	fg.IngestFlow(&FlowEvent{FlowKey: FlowKey{SrcAddr: "10.0.0.1", DstAddr: "10.0.0.2", SrcPort: 1, DstPort: 2, Protocol: 6}, FlowState: FlowState{State: StateEstablished}, EventType: FlowExpired})
	if s := fg.Stats(); s.ActiveFlows != 0 || s.TotalFlowsSeen != 1 {
		t.Errorf("stats = %+v, want 0 active, 1 seen", s)
	}
}

func TestFlowGraph_Expire(t *testing.T) {
	fg := NewFlowGraph(FlowGraphConfig{TTL: 10 * time.Millisecond})

	e := &PacketEvent{
		TimestampNs: uint64(time.Now().UnixNano()),
		FlowKey:     FlowKey{SrcAddr: "10.0.0.1", DstAddr: "10.0.0.2", SrcPort: 1, DstPort: 2, Protocol: 6},
		PacketLen:   100,
		Direction:   DirectionIngress,
	}
	fg.IngestPacket(e)
	time.Sleep(50 * time.Millisecond) // liveness runs on arrival time

	expired := fg.Expire()
	if expired != 1 {
		t.Errorf("expired = %d, want 1", expired)
	}
	if fg.ActiveFlowCount() != 0 {
		t.Errorf("active flows = %d, want 0 after expire", fg.ActiveFlowCount())
	}
}

func TestFlowGraph_MaxFlows(t *testing.T) {
	fg := NewFlowGraph(FlowGraphConfig{MaxFlows: 2, TTL: time.Minute})

	for i := 0; i < 3; i++ {
		e := &PacketEvent{
			TimestampNs: uint64(time.Now().UnixNano()),
			FlowKey:     FlowKey{SrcAddr: "10.0.0.1", DstAddr: "10.0.0.2", SrcPort: uint16(i + 1), DstPort: 443, Protocol: 6},
			PacketLen:   100,
			Direction:   DirectionIngress,
		}
		fg.IngestPacket(e)
	}

	if fg.ActiveFlowCount() > 2 {
		t.Errorf("active flows = %d, want <= 2 (max)", fg.ActiveFlowCount())
	}
}

func TestFlowGraph_Stats(t *testing.T) {
	fg := NewFlowGraph(FlowGraphConfig{})

	e := &PacketEvent{
		TimestampNs: uint64(time.Now().UnixNano()),
		FlowKey:     FlowKey{SrcAddr: "10.0.0.1", DstAddr: "10.0.0.2", SrcPort: 80, DstPort: 443, Protocol: 6},
		PacketLen:   1000,
		Direction:   DirectionIngress,
	}
	fg.IngestPacket(e)
	fg.IngestPacket(e)

	stats := fg.Stats()
	if stats.TotalPackets != 2 {
		t.Errorf("total_packets = %d, want 2", stats.TotalPackets)
	}
	if stats.TotalBytes != 2000 {
		t.Errorf("total_bytes = %d, want 2000", stats.TotalBytes)
	}
	if stats.TotalFlowsSeen != 1 {
		t.Errorf("total_flows_seen = %d, want 1", stats.TotalFlowsSeen)
	}
}

// === LatencyHistogram Tests ===

func TestLatencyHistogram_Ingest(t *testing.T) {
	lh := NewLatencyHistogram(LatencyHistogramConfig{
		Windows: []time.Duration{1 * time.Second, 10 * time.Second},
	})

	now := time.Now()
	for i := 0; i < 100; i++ {
		lh.Ingest(&LatencyEvent{
			TimestampNs: uint64(now.UnixNano()),
			LatencyNs:   uint64(i * 1000), // 0µs to 99µs
			Operation:   OpTcpSend,
		})
	}

	result := lh.GetPercentiles(OpTcpSend, 1*time.Second)
	if result.SampleCount != 100 {
		t.Fatalf("sample_count = %d, want 100", result.SampleCount)
	}
	if result.P50Ns == 0 {
		t.Error("P50 should be > 0")
	}
	if result.P90Ns <= result.P50Ns {
		t.Errorf("P90 (%d) should be > P50 (%d)", result.P90Ns, result.P50Ns)
	}
	if result.P99Ns <= result.P90Ns {
		t.Errorf("P99 (%d) should be > P90 (%d)", result.P99Ns, result.P90Ns)
	}
	if result.MinNs != 0 {
		t.Errorf("min = %d, want 0", result.MinNs)
	}
	if result.MaxNs != 99000 {
		t.Errorf("max = %d, want 99000", result.MaxNs)
	}
}

func TestLatencyHistogram_Expire(t *testing.T) {
	lh := NewLatencyHistogram(LatencyHistogramConfig{
		Windows: []time.Duration{50 * time.Millisecond},
	})

	lh.Ingest(&LatencyEvent{
		TimestampNs: uint64(time.Now().UnixNano()),
		LatencyNs:   1000,
		Operation:   OpTcpRecv,
	})
	if got := lh.GetPercentiles(OpTcpRecv, 50*time.Millisecond).SampleCount; got != 1 {
		t.Fatalf("sample_count = %d before the window passed, want 1", got)
	}
	time.Sleep(100 * time.Millisecond) // windows run on arrival time

	lh.Expire()
	result := lh.GetPercentiles(OpTcpRecv, 50*time.Millisecond)
	if result.SampleCount != 0 {
		t.Errorf("sample_count = %d after expire, want 0", result.SampleCount)
	}
}

// Windows run on when a measurement happened: the producer's stamp when it
// is recent wall-clock time, else arrival. trace-collector sends ktime on
// flow events (time since boot: 1970 as a wall clock), and a stream's first
// connect replays Wotan's history; windowing everything by arrival counted
// that replay as "the last 60 s" (10,480 samples in a window that holds
// ~1,900, 2026-09-29).
func TestLatencyHistogram_WindowsByObservedTime(t *testing.T) {
	lh := NewLatencyHistogram(LatencyHistogramConfig{Windows: []time.Duration{time.Second, time.Minute}})
	now := time.Now()
	ingest := func(ts uint64) { lh.Ingest(&LatencyEvent{TimestampNs: ts, LatencyNs: 5000, Operation: OpTcpSend}) }
	ingest(80_000_000_000_000)                           // ktime: counts as arriving now
	ingest(uint64(now.Add(10 * time.Minute).UnixNano())) // clock ahead: counts as now
	ingest(uint64(now.UnixNano()))                       // wall clock, now
	for i := 0; i < 50; i++ {
		ingest(uint64(now.Add(-10 * time.Minute).UnixNano())) // replayed history
	}
	ingest(uint64(now.Add(-30 * time.Second).UnixNano())) // 30 s old

	lh.Expire()
	if got := lh.GetPercentiles(OpTcpSend, time.Second).SampleCount; got != 3 {
		t.Errorf("1 s window = %d samples, want 3 (ktime, skewed, now)", got)
	}
	if got := lh.GetPercentiles(OpTcpSend, time.Minute).SampleCount; got != 4 {
		t.Errorf("60 s window = %d samples, want 4 (replayed history excluded)", got)
	}
	// Expire must drop the replayed samples even though they arrived after
	// newer ones (a prefix cut keeps everything behind the first live one).
	if n := len(lh.windows[OpTcpSend][time.Minute].samples); n != 4 {
		t.Errorf("60 s window holds %d samples after Expire, want 4", n)
	}
	// A skewed-ahead stamp is stored as "now", or it would outstay its window.
	for _, smp := range lh.windows[OpTcpSend][time.Minute].samples {
		if smp.timestamp.After(time.Now()) {
			t.Errorf("sample stored in the future: %v", smp.timestamp)
		}
	}
}

// Flow liveness uses the same rule: a flow whose producer stamps ktime
// counts as seen on arrival (with the raw stamp it was "last seen" in 1970
// and expired on the next sweep), while a replayed flow event from long ago
// does not make a flow active.
func TestFlowGraph_LivenessByObservedTime(t *testing.T) {
	fg := NewFlowGraph(FlowGraphConfig{TTL: time.Minute})
	live := FlowKey{SrcAddr: "10.0.0.1", DstAddr: "10.0.0.2", SrcPort: 1, DstPort: 2, Protocol: 6}
	old := FlowKey{SrcAddr: "10.0.0.3", DstAddr: "10.0.0.4", SrcPort: 3, DstPort: 4, Protocol: 6}
	fg.IngestPacket(&PacketEvent{TimestampNs: 80_000_000_000_000, FlowKey: live, PacketLen: 60, Direction: DirectionIngress})
	fg.IngestFlow(&FlowEvent{TimestampNs: uint64(time.Now().Add(-10 * time.Minute).UnixNano()), FlowKey: old})
	oldPkt := FlowKey{SrcAddr: "10.0.0.5", DstAddr: "10.0.0.6", SrcPort: 5, DstPort: 6, Protocol: 6}
	fg.IngestPacket(&PacketEvent{TimestampNs: uint64(time.Now().Add(-10 * time.Minute).UnixNano()), FlowKey: oldPkt, PacketLen: 60, Direction: DirectionIngress})
	if n := fg.Expire(); n != 2 {
		t.Errorf("Expire removed %d flows, want 2 (the replayed flow and packet)", n)
	}
	flows := fg.GetActiveFlows()
	if len(flows) != 1 || flows[0].Key != live || time.Since(flows[0].LastSeen) > time.Second {
		t.Errorf("active = %+v, want only the ktime flow, seen now", flows)
	}
}

// A global percentile comes from all operations' samples together. The
// Latency page showed "Global p50" as the sample-weighted mean of each op's
// p50 and "Global p99" as the largest op p99; neither is a percentile of
// the combined samples.
func TestLatencyHistogram_CombinedPercentiles(t *testing.T) {
	lh := NewLatencyHistogram(LatencyHistogramConfig{Windows: []time.Duration{time.Minute}})
	for i := 0; i < 99; i++ {
		lh.Ingest(&LatencyEvent{LatencyNs: 1000, Operation: OpTcpSend})
	}
	lh.Ingest(&LatencyEvent{LatencyNs: 1_000_000, Operation: OpTcpConnect})

	c := lh.GetCombinedPercentiles(time.Minute)
	if c.SampleCount != 100 || c.P50Ns != 1000 || c.MaxNs != 1_000_000 {
		t.Errorf("combined = %+v, want 100 samples, p50 1000, max 1e6", c)
	}
	// The old "Global p99" (max op p99) would say 1e6.
	if c.P99Ns != 1000 {
		t.Errorf("combined p99 = %d, want 1000 (99 of 100 samples are 1000)", c.P99Ns)
	}
	if e := lh.GetCombinedPercentiles(time.Second); e.SampleCount != 0 {
		t.Errorf("unconfigured window: %+v, want empty", e)
	}
}

func TestLatencyHistogram_MultipleOps(t *testing.T) {
	lh := NewLatencyHistogram(LatencyHistogramConfig{})

	now := time.Now()
	lh.Ingest(&LatencyEvent{TimestampNs: uint64(now.UnixNano()), LatencyNs: 1000, Operation: OpTcpSend})
	lh.Ingest(&LatencyEvent{TimestampNs: uint64(now.UnixNano()), LatencyNs: 2000, Operation: OpTcpRecv})
	lh.Ingest(&LatencyEvent{TimestampNs: uint64(now.UnixNano()), LatencyNs: 3000, Operation: OpTcpConnect})

	all := lh.GetAllPercentiles()
	if len(all) != 4 {
		t.Fatalf("expected 4 operations, got %d", len(all))
	}
	if all[OpTcpSend][0].SampleCount != 1 {
		t.Errorf("tcp_send sample_count = %d, want 1", all[OpTcpSend][0].SampleCount)
	}
	if all[OpTcpAccept][0].SampleCount != 0 {
		t.Errorf("tcp_accept sample_count = %d, want 0", all[OpTcpAccept][0].SampleCount)
	}
}

// === EventRing Tests ===

func TestEventRing_AddAndRecent(t *testing.T) {
	r := NewEventRing(5)

	for i := 0; i < 10; i++ {
		r.Add(EventEnvelope{Type: "test", Timestamp: time.Now()})
	}

	if r.Count() != 5 {
		t.Errorf("count = %d, want 5 (capped)", r.Count())
	}

	recent := r.Recent(3)
	if len(recent) != 3 {
		t.Errorf("recent(3) = %d items, want 3", len(recent))
	}
}

func TestEventRing_RecentMoreThanSize(t *testing.T) {
	r := NewEventRing(3)
	r.Add(EventEnvelope{Type: "a"})
	r.Add(EventEnvelope{Type: "b"})

	recent := r.Recent(10) // Ask for more than exist
	if len(recent) != 2 {
		t.Errorf("recent(10) = %d items, want 2", len(recent))
	}
}

func TestEventRing_SinceIsACursor(t *testing.T) {
	r := NewEventRing(4)
	for i := 1; i <= 6; i++ {
		if got := r.Add(EventEnvelope{Type: "t"}).Seq; got != uint64(i) {
			t.Fatalf("Add #%d stamped seq %d", i, got)
		}
	}
	// Ring holds seqs 3..6. Positions 0..3 would repeat forever; seqs don't.
	seqs := func(evs []EventEnvelope) []uint64 {
		var out []uint64
		for _, e := range evs {
			out = append(out, e.Seq)
		}
		return out
	}
	for _, tc := range []struct {
		after uint64
		n     int
		want  []uint64
	}{
		{0, 100, []uint64{6, 5, 4, 3}}, // cursor older than the ring: all held
		{4, 100, []uint64{6, 5}},       // only what is new
		{6, 100, nil},                  // caught up: nothing, every time
		{9, 100, nil},                  // cursor from a previous process
		{0, 2, []uint64{6, 5}},         // limit keeps the newest
	} {
		got, last := r.Since(tc.after, tc.n)
		if fmt.Sprint(seqs(got)) != fmt.Sprint(tc.want) {
			t.Errorf("Since(%d,%d) = %v, want %v", tc.after, tc.n, seqs(got), tc.want)
		}
		if last != 6 {
			t.Errorf("Since(%d,%d) last = %d, want 6", tc.after, tc.n, last)
		}
	}
	if _, last := NewEventRing(4).Since(0, 10); last != 0 {
		t.Errorf("empty ring last = %d, want 0", last)
	}
}

func TestIngestor_ListenersSeeRingSeq(t *testing.T) {
	ing := NewIngestor(DefaultIngestorConfig(), nil, nil)
	var seen []uint64
	ing.OnEvent(func(e EventEnvelope) { seen = append(seen, e.Seq) })
	ing.emit(EventEnvelope{Type: "a"})
	ing.emit(EventEnvelope{Type: "b"})
	if fmt.Sprint(seen) != "[1 2]" {
		t.Errorf("listener seqs = %v, want [1 2]", seen)
	}
	got, _ := ing.EventsSince(1, 10)
	if len(got) != 1 || got[0].Seq != 2 || got[0].Type != "b" {
		t.Errorf("EventsSince(1) = %+v, want only seq 2", got)
	}
}

// === Ingestor Tests ===

// mockWotanClient implements WotanSubscriber for testing.
type mockWotanClient struct {
	channels map[string]chan *wotanClient.Message
	mu       sync.Mutex
}

func newMockWotanClient() *mockWotanClient {
	return &mockWotanClient{
		channels: make(map[string]chan *wotanClient.Message),
	}
}

func (m *mockWotanClient) Subscribe(_ context.Context, topic, _ string) (*wotanClient.Subscriber, error) {
	return &wotanClient.Subscriber{SubscriberID: "test", Status: "active"}, nil
}

func (m *mockWotanClient) StreamMessages(_ context.Context, topic string) (<-chan *wotanClient.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ch := make(chan *wotanClient.Message)
	m.channels[topic] = ch
	return ch, nil
}

func (m *mockWotanClient) Close() error { return nil }

// send returns once the reader of the topic is done with the message.
func (m *mockWotanClient) send(topic string, payload string) {
	deliver(func() chan *wotanClient.Message {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.channels[topic]
	}, &wotanClient.Message{Topic: topic, Payload: payload})
}

// deliver waits for the topic's stream, hands the message over, then a nil,
// which a reader skips: the channel has no buffer, so once that is taken the
// message has been dealt with.
func deliver(stream func() chan *wotanClient.Message, msg *wotanClient.Message) {
	deadline := time.After(20 * time.Second)
	for stream() == nil {
		select {
		case <-deadline:
			panic("no reader ever opened " + msg.Topic)
		case <-time.After(time.Millisecond):
		}
	}
	for _, m := range []*wotanClient.Message{msg, nil} {
		select {
		case stream() <- m:
		case <-deadline:
			panic("the reader of " + msg.Topic + " takes nothing")
		}
	}
}

func TestIngestor_PacketIngestion(t *testing.T) {
	mock := newMockWotanClient()
	config := DefaultIngestorConfig()
	config.ExpireInterval = time.Hour // Don't expire during test
	ing := NewIngestor(config, mock, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var received []EventEnvelope
	var mu sync.Mutex
	ing.OnEvent(func(e EventEnvelope) {
		mu.Lock()
		received = append(received, e)
		mu.Unlock()
	})

	if err := ing.Start(ctx); err != nil {
		t.Fatalf("start error: %v", err)
	}

	pkt := PacketEvent{
		TimestampNs: uint64(time.Now().UnixNano()),
		TraceID:     TraceID{High: 1, Low: 2},
		FlowKey:     FlowKey{SrcAddr: "10.0.0.1", DstAddr: "10.0.0.2", SrcPort: 80, DstPort: 443, Protocol: 6},
		PacketLen:   1500,
		Action:      ActionPass,
		Direction:   DirectionIngress,
	}
	data, _ := json.Marshal(pkt)
	mock.send("traces.packet", string(data))

	stats := ing.Stats()
	if stats.PacketsIngested != 1 {
		t.Errorf("packets_ingested = %d, want 1", stats.PacketsIngested)
	}
	if ing.FlowGraph().ActiveFlowCount() != 1 {
		t.Errorf("active flows = %d, want 1", ing.FlowGraph().ActiveFlowCount())
	}

	mu.Lock()
	if len(received) != 1 {
		t.Errorf("listener received %d events, want 1", len(received))
	} else if received[0].Type != "packet" {
		t.Errorf("event type = %q, want packet", received[0].Type)
	}
	mu.Unlock()
}

func TestIngestor_LatencyIngestion(t *testing.T) {
	mock := newMockWotanClient()
	config := DefaultIngestorConfig()
	config.ExpireInterval = time.Hour
	ing := NewIngestor(config, mock, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := ing.Start(ctx); err != nil {
		t.Fatalf("start error: %v", err)
	}

	lat := LatencyEvent{
		TimestampNs: uint64(time.Now().UnixNano()),
		LatencyNs:   500000,
		Operation:   OpTcpSend,
		PID:         1234,
	}
	data, _ := json.Marshal(lat)
	mock.send("traces.latency", string(data))

	stats := ing.Stats()
	if stats.LatencyIngested != 1 {
		t.Errorf("latency_ingested = %d, want 1", stats.LatencyIngested)
	}

	p := ing.LatencyHistogram().GetPercentiles(OpTcpSend, 1*time.Second)
	if p.SampleCount != 1 {
		t.Errorf("sample_count = %d, want 1", p.SampleCount)
	}
	if p.P50Ns != 500000 {
		t.Errorf("P50 = %d, want 500000", p.P50Ns)
	}
}

func TestIngestor_FlowIngestion(t *testing.T) {
	mock := newMockWotanClient()
	config := DefaultIngestorConfig()
	config.ExpireInterval = time.Hour
	ing := NewIngestor(config, mock, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := ing.Start(ctx); err != nil {
		t.Fatalf("start error: %v", err)
	}

	fe := FlowEvent{
		TimestampNs: uint64(time.Now().UnixNano()),
		FlowKey:     FlowKey{SrcAddr: "10.0.0.1", DstAddr: "10.0.0.2", SrcPort: 80, DstPort: 443, Protocol: 6},
		FlowState:   FlowState{State: StateEstablished, PacketsIn: 100, BytesIn: 150000},
		EventType:   FlowNew,
	}
	data, _ := json.Marshal(fe)
	mock.send("traces.flow", string(data))

	stats := ing.Stats()
	if stats.FlowsIngested != 1 {
		t.Errorf("flows_ingested = %d, want 1", stats.FlowsIngested)
	}
	if ing.FlowGraph().ActiveFlowCount() != 1 {
		t.Errorf("active flows = %d, want 1", ing.FlowGraph().ActiveFlowCount())
	}
}

func TestIngestor_ParseErrors(t *testing.T) {
	mock := newMockWotanClient()
	config := DefaultIngestorConfig()
	config.ExpireInterval = time.Hour
	ing := NewIngestor(config, mock, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := ing.Start(ctx); err != nil {
		t.Fatalf("start error: %v", err)
	}

	mock.send("traces.packet", "not valid json")

	stats := ing.Stats()
	if stats.ParseErrors != 1 {
		t.Errorf("parse_errors = %d, want 1", stats.ParseErrors)
	}
}

func TestIngestor_RecentEvents(t *testing.T) {
	mock := newMockWotanClient()
	config := DefaultIngestorConfig()
	config.EventBufferSize = 5
	config.ExpireInterval = time.Hour
	ing := NewIngestor(config, mock, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := ing.Start(ctx); err != nil {
		t.Fatalf("start error: %v", err)
	}

	// Send 3 packets
	for i := 0; i < 3; i++ {
		pkt := PacketEvent{
			TimestampNs: uint64(time.Now().UnixNano()),
			FlowKey:     FlowKey{SrcAddr: "10.0.0.1", DstAddr: "10.0.0.2", SrcPort: uint16(i + 1), DstPort: 443, Protocol: 6},
			PacketLen:   100,
			Direction:   DirectionIngress,
		}
		data, _ := json.Marshal(pkt)
		mock.send("traces.packet", string(data))
	}

	recent := ing.RecentEvents(10)
	if len(recent) != 3 {
		t.Errorf("recent events = %d, want 3", len(recent))
	}
}

func TestIngestor_BatchedFlowArray(t *testing.T) {
	mock := newMockWotanClient()
	config := DefaultIngestorConfig()
	config.ExpireInterval = time.Hour
	ing := NewIngestor(config, mock, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := ing.Start(ctx); err != nil {
		t.Fatalf("start error: %v", err)
	}

	// Simulate trace-collector batch: JSON array of flow events
	flows := []FlowEvent{
		{
			TimestampNs: uint64(time.Now().UnixNano()),
			FlowKey:     FlowKey{SrcAddr: "10.0.0.1", DstAddr: "10.0.0.2", SrcPort: 80, DstPort: 443, Protocol: 6},
			FlowState:   FlowState{State: StateEstablished, PacketsIn: 10, BytesIn: 1500},
			EventType:   FlowNew,
		},
		{
			TimestampNs: uint64(time.Now().UnixNano()),
			FlowKey:     FlowKey{SrcAddr: "10.0.0.3", DstAddr: "10.0.0.4", SrcPort: 9090, DstPort: 80, Protocol: 6},
			FlowState:   FlowState{State: StateEstablished, PacketsIn: 5, BytesIn: 800},
			EventType:   FlowNew,
		},
		{
			TimestampNs: uint64(time.Now().UnixNano()),
			FlowKey:     FlowKey{SrcAddr: "10.0.0.5", DstAddr: "10.0.0.6", SrcPort: 22, DstPort: 22, Protocol: 6},
			FlowState:   FlowState{State: "new", PacketsIn: 1, BytesIn: 64},
			EventType:   FlowNew,
		},
	}
	data, _ := json.Marshal(flows)
	mock.send("traces.flow", string(data))

	stats := ing.Stats()
	if stats.FlowsIngested != 3 {
		t.Errorf("flows_ingested = %d, want 3", stats.FlowsIngested)
	}
	if ing.FlowGraph().ActiveFlowCount() != 3 {
		t.Errorf("active flows = %d, want 3", ing.FlowGraph().ActiveFlowCount())
	}
}

func TestIngestor_BatchedPacketArray(t *testing.T) {
	mock := newMockWotanClient()
	config := DefaultIngestorConfig()
	config.ExpireInterval = time.Hour
	ing := NewIngestor(config, mock, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := ing.Start(ctx); err != nil {
		t.Fatalf("start error: %v", err)
	}

	// JSON array of packet events (as trace-collector sends them)
	packets := []PacketEvent{
		{TimestampNs: uint64(time.Now().UnixNano()), FlowKey: FlowKey{SrcAddr: "10.0.0.1", DstAddr: "10.0.0.2", SrcPort: 80, DstPort: 443, Protocol: 6}, PacketLen: 100, Direction: DirectionIngress},
		{TimestampNs: uint64(time.Now().UnixNano()), FlowKey: FlowKey{SrcAddr: "10.0.0.3", DstAddr: "10.0.0.4", SrcPort: 22, DstPort: 22, Protocol: 6}, PacketLen: 64, Direction: DirectionEgress},
	}
	data, _ := json.Marshal(packets)
	mock.send("traces.packet", string(data))

	stats := ing.Stats()
	if stats.PacketsIngested != 2 {
		t.Errorf("packets_ingested = %d, want 2", stats.PacketsIngested)
	}
}

func TestIngestor_BatchedLatencyArray(t *testing.T) {
	mock := newMockWotanClient()
	config := DefaultIngestorConfig()
	config.ExpireInterval = time.Hour
	ing := NewIngestor(config, mock, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := ing.Start(ctx); err != nil {
		t.Fatalf("start error: %v", err)
	}

	latencies := []LatencyEvent{
		{TimestampNs: uint64(time.Now().UnixNano()), LatencyNs: 1500000, Operation: OpTcpSend},
		{TimestampNs: uint64(time.Now().UnixNano()), LatencyNs: 2500000, Operation: OpTcpRecv},
	}
	data, _ := json.Marshal(latencies)
	mock.send("traces.latency", string(data))

	stats := ing.Stats()
	if stats.LatencyIngested != 2 {
		t.Errorf("latency_ingested = %d, want 2", stats.LatencyIngested)
	}
}

// === Concurrency Tests ===

func TestFlowGraph_Concurrent(t *testing.T) {
	fg := NewFlowGraph(FlowGraphConfig{MaxFlows: 100})

	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				fg.IngestPacket(&PacketEvent{
					TimestampNs: uint64(time.Now().UnixNano()),
					FlowKey:     FlowKey{SrcAddr: "10.0.0.1", DstAddr: "10.0.0.2", SrcPort: uint16(id), DstPort: uint16(j), Protocol: 6},
					PacketLen:   100,
					Direction:   DirectionIngress,
				})
			}
		}(i)
	}

	// Concurrent reads
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				_ = fg.GetActiveFlows()
				_ = fg.Stats()
				fg.Expire()
			}
		}()
	}

	wg.Wait()
	if n := fg.ActiveFlowCount(); n != 100 {
		t.Errorf("%d flows of 1000 kept, want the 100 of MaxFlows", n)
	}
}

func TestLatencyHistogram_Concurrent(t *testing.T) {
	lh := NewLatencyHistogram(LatencyHistogramConfig{})

	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				lh.Ingest(&LatencyEvent{
					TimestampNs: uint64(time.Now().UnixNano()),
					LatencyNs:   uint64(j * 1000),
					Operation:   OpTcpSend,
				})
			}
		}()
	}

	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				_ = lh.GetPercentiles(OpTcpSend, 1*time.Second)
				_ = lh.GetAllPercentiles()
				lh.Expire()
			}
		}()
	}

	wg.Wait()
	if n := lh.Stats().TotalSamples["tcp_send"]; n != 1000 {
		t.Errorf("%d samples counted, want 1000", n)
	}
}

// Flows and samples past their time leave by themselves.
func TestIngestor_ExpiresOnItsOwn(t *testing.T) {
	cfg := DefaultIngestorConfig()
	cfg.FlowTTL, cfg.LatencyWindows, cfg.ExpireInterval = 20*time.Millisecond, []time.Duration{20 * time.Millisecond}, 5*time.Millisecond
	ing := NewIngestor(cfg, newMockWotanClient(), nil)
	ing.dispatch("traces.packet", `{"flow_key":{"src_addr":"10.0.0.1","dst_addr":"10.0.0.2","src_port":1,"dst_port":2,"protocol":6},"packet_len":64}`)
	ing.dispatch("traces.latency", `{"latency_ns":5,"operation":"tcp_send"}`)
	held := func() (int, int) {
		lh := ing.latency
		lh.mu.Lock()
		defer lh.mu.Unlock()
		ing.flows.mu.Lock()
		defer ing.flows.mu.Unlock()
		return len(ing.flows.flows), len(lh.windows[OpTcpSend][20*time.Millisecond].samples)
	}
	if f, l := held(); f != 1 || l != 1 {
		t.Fatalf("holds %d flows and %d samples, want one of each", f, l)
	}
	if err := ing.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		f, l := held()
		if f == 0 && l == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("still holds %d flows and %d samples; both live 20 ms", f, l)
		}
	}
}

// === New Topic Routing Tests (S41) ===

func TestIngestor_ComputeHopDispatch(t *testing.T) {
	mock := newMockWotanClient()
	config := DefaultIngestorConfig()
	config.ExpireInterval = time.Hour
	ing := NewIngestor(config, mock, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var received []EventEnvelope
	var mu sync.Mutex
	ing.OnEvent(func(e EventEnvelope) {
		mu.Lock()
		received = append(received, e)
		mu.Unlock()
	})

	if err := ing.Start(ctx); err != nil {
		t.Fatalf("start error: %v", err)
	}

	mock.send("compute.hop", `{"hop_id":3,"insn_count":1024,"timestamp_ns":1234567890}`)

	stats := ing.Stats()
	if stats.ComputeIngested != 1 {
		t.Errorf("compute_ingested = %d, want 1", stats.ComputeIngested)
	}

	mu.Lock()
	if len(received) != 1 {
		t.Errorf("listener received %d events, want 1", len(received))
	} else if received[0].Type != "compute" {
		t.Errorf("event type = %q, want compute", received[0].Type)
	}
	mu.Unlock()
}

func TestIngestor_ComputeMissDispatch(t *testing.T) {
	mock := newMockWotanClient()
	config := DefaultIngestorConfig()
	config.ExpireInterval = time.Hour
	ing := NewIngestor(config, mock, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := ing.Start(ctx); err != nil {
		t.Fatalf("start error: %v", err)
	}

	mock.send("compute.miss", `{"address":65536,"type":"rom"}`)

	stats := ing.Stats()
	if stats.ComputeIngested != 1 {
		t.Errorf("compute_ingested = %d, want 1", stats.ComputeIngested)
	}
}

func TestIngestor_ComputeHaltDispatch(t *testing.T) {
	mock := newMockWotanClient()
	config := DefaultIngestorConfig()
	config.ExpireInterval = time.Hour
	ing := NewIngestor(config, mock, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := ing.Start(ctx); err != nil {
		t.Fatalf("start error: %v", err)
	}

	mock.send("compute.halt", `{"reason":"ebreak","insn_count":59800000}`)

	stats := ing.Stats()
	if stats.ComputeIngested != 1 {
		t.Errorf("compute_ingested = %d, want 1", stats.ComputeIngested)
	}
}

func TestIngestor_AnamnesisFlowDispatch(t *testing.T) {
	mock := newMockWotanClient()
	config := DefaultIngestorConfig()
	config.ExpireInterval = time.Hour
	ing := NewIngestor(config, mock, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := ing.Start(ctx); err != nil {
		t.Fatalf("start error: %v", err)
	}

	// Anamnesis birth event in FlowEvent-compatible format
	flow := `{"timestamp_ns":1234567890,"flow_key":{"src_addr":"10.0.1.0","dst_addr":"10.0.1.1","src_port":1024,"dst_port":443,"protocol":6},"flow_state":{"state":"new","packets_in":1,"bytes_in":1500},"event_type":"new"}`
	mock.send("anamnesis.birth", flow)

	stats := ing.Stats()
	if stats.AnamnesisIngested != 1 {
		t.Errorf("anamnesis_ingested = %d, want 1", stats.AnamnesisIngested)
	}
}

func TestIngestor_AnamnesisRawDispatch(t *testing.T) {
	mock := newMockWotanClient()
	config := DefaultIngestorConfig()
	config.ExpireInterval = time.Hour
	ing := NewIngestor(config, mock, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := ing.Start(ctx); err != nil {
		t.Fatalf("start error: %v", err)
	}

	// Anamnesis anomaly event in raw format
	mock.send("anamnesis.anomaly", `{"event_type":"anomaly","hop_id":5,"severity":"warning"}`)

	stats := ing.Stats()
	if stats.AnamnesisIngested != 1 {
		t.Errorf("anamnesis_ingested = %d, want 1", stats.AnamnesisIngested)
	}
}

func TestIngestor_UnknownTopicDispatch(t *testing.T) {
	mock := newMockWotanClient()
	config := DefaultIngestorConfig()
	config.ExpireInterval = time.Hour
	ing := NewIngestor(config, mock, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var received []EventEnvelope
	var mu sync.Mutex
	ing.OnEvent(func(e EventEnvelope) {
		mu.Lock()
		received = append(received, e)
		mu.Unlock()
	})

	if err := ing.Start(ctx); err != nil {
		t.Fatalf("start error: %v", err)
	}

	// Dispatch directly since Start() won't subscribe to unknown topics
	ing.dispatch("custom.unknown.topic", `{"key":"value"}`)

	stats := ing.Stats()
	if stats.UnknownTopics != 1 {
		t.Errorf("unknown_topics = %d, want 1", stats.UnknownTopics)
	}
	if stats.ParseErrors != 0 {
		t.Errorf("parse_errors = %d, want 0", stats.ParseErrors)
	}

	mu.Lock()
	if len(received) != 1 {
		t.Errorf("listener received %d events, want 1", len(received))
	} else if received[0].Type != "unknown" {
		t.Errorf("event type = %q, want unknown", received[0].Type)
	}
	mu.Unlock()
}

func TestIngestor_UnknownTopicBadJSON(t *testing.T) {
	mock := newMockWotanClient()
	config := DefaultIngestorConfig()
	config.ExpireInterval = time.Hour
	ing := NewIngestor(config, mock, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := ing.Start(ctx); err != nil {
		t.Fatalf("start error: %v", err)
	}

	// Bad JSON on unknown topic — should increment parse errors, not crash
	ing.dispatch("custom.bad", "not json at all")

	stats := ing.Stats()
	if stats.ParseErrors != 1 {
		t.Errorf("parse_errors = %d, want 1", stats.ParseErrors)
	}
	if stats.UnknownTopics != 0 {
		t.Errorf("unknown_topics = %d, want 0", stats.UnknownTopics)
	}
}

// The *_ingested counters run from ingestor creation; uptime_seconds is that
// window, so a rate is counters / uptime and not counters / page age.
func TestIngestorStats_UptimeCoversCounterWindow(t *testing.T) {
	ing := NewIngestor(DefaultIngestorConfig(), nil, nil)
	ing.created = time.Now().Add(-90 * time.Second)

	b, err := json.Marshal(ing.Stats())
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	up, ok := got["uptime_seconds"].(float64)
	if !ok || up < 90 || up > 95 {
		t.Errorf("uptime_seconds = %v, want ~90", got["uptime_seconds"])
	}
}

// An event's envelope time is when it happened, as the flow graph and the
// latency windows already read it. Packet and flow timestamp_ns is
// bpf_ktime_get_ns() (time since boot), and the envelope took it as Unix
// time: /api/v1/ebpf/events and the stream stamped live packets 1970-01-11.
func TestIngestor_EnvelopeTimeIsObservedTime(t *testing.T) {
	ing := NewIngestor(DefaultIngestorConfig(), nil, nil)
	before := time.Now()
	ing.dispatch("traces.packet", `[{"timestamp_ns":888379526520896,"trace_id":{"high":0,"low":0},"flow_key":{"src_addr":"127.0.0.1","dst_addr":"127.0.0.1","src_port":56636,"dst_port":18001,"protocol":6},"packet_len":4366,"action":"pass","direction":"ingress"}]`)
	ing.dispatch("traces.flow", `[{"timestamp_ns":857754687850080,"flow_key":{"src_addr":"127.0.0.1","dst_addr":"127.0.0.1","src_port":19005,"dst_port":51738,"protocol":6},"flow_state":{"state":"established"},"event_type":"new"}]`)
	wall := time.Now().Add(-2 * time.Second)
	ing.dispatch("traces.latency", fmt.Sprintf(`{"timestamp_ns":%d,"latency_ns":98879,"operation":"tcp_send"}`, wall.UnixNano()))

	evs := ing.RecentEvents(3)
	if len(evs) != 3 {
		t.Fatalf("events = %d, want 3", len(evs))
	}
	for _, e := range evs[1:] { // packet, flow: boot-relative stamps
		if e.Timestamp.Before(before) || e.Timestamp.After(time.Now()) {
			t.Errorf("%s envelope time %v, want arrival time (now)", e.Type, e.Timestamp)
		}
	}
	if !evs[0].Timestamp.Equal(time.Unix(0, wall.UnixNano())) {
		t.Errorf("latency envelope time %v, want its wall-clock timestamp_ns %v", evs[0].Timestamp, wall)
	}
}

// cmd/perf-benchmark's e2e-trace publishes its packet on bench.perf.packet
// (never on traces.packet); the ingestor must consume it like any
// packet so the measured path is the one a real event takes.
func TestIngestor_BenchTopicIsAPacketTopic(t *testing.T) {
	found := false
	for _, tp := range Topics {
		if tp == "bench.perf.packet" {
			found = true
		}
	}
	if !found {
		t.Fatal("bench.perf.packet is not an ingestor topic")
	}
	ing := NewIngestor(DefaultIngestorConfig(), newMockWotanClient(), nil)
	ing.dispatch("bench.perf.packet", `{"timestamp_ns":1,"trace_id":{"high":18446744073709551615,"low":7},"flow_key":{"src_addr":"198.18.0.1","dst_addr":"198.18.0.2","src_port":40000,"dst_port":9,"protocol":17},"packet_len":64,"action":"pass","direction":"ingress"}`)
	events, _ := ing.EventsSince(0, 10)
	if len(events) != 1 || events[0].Topic != "bench.perf.packet" || events[0].Type != "packet" {
		t.Fatalf("events %+v", events)
	}
	pe, ok := events[0].Data.(*PacketEvent)
	if !ok || pe.TraceID.High != 18446744073709551615 || pe.TraceID.Low != 7 {
		t.Fatalf("data %#v", events[0].Data)
	}
}

// The percentiles are those of the calls, not of the messages (ADR-162's
// review, R2): one busy process, 3% of its calls slow, as the collector adds
// them up.
func TestLatencyHistogram_WeighsByCalls(t *testing.T) {
	lh := NewLatencyHistogram(LatencyHistogramConfig{})
	at := uint64(time.Now().Add(-time.Second).UnixNano())
	for pid := range uint32(20) { // messages of five moments, crossing
		for w := range uint64(5) {
			lh.Ingest(&LatencyEvent{TimestampNs: at - w*2_000_000, PID: pid, Operation: OpTcpRecv, LatencyNs: 900,
				Buckets: [][2]uint64{{503_316_480, 30}, {928, 970}}, LowestNs: 901, HighestNs: 500_000_000})
		}
	}
	p := lh.GetPercentiles(OpTcpRecv, time.Minute)
	if p.SampleCount != 100_000 || p.P50Ns != 928 || p.P90Ns != 928 || p.P99Ns != 500_000_000 || p.MinNs != 901 || p.MaxNs != 500_000_000 || p.MeanNs < 15_000_000 || p.MeanNs > 15_200_000 {
		t.Errorf("%+v", p)
	}
	if n := len(lh.windows[OpTcpRecv][time.Minute].samples); n != 10 {
		t.Errorf("%d samples kept for 5 moments of two lengths", n)
	}
	if n := lh.Stats().TotalSamples["tcp_recv"]; n != 100_000 {
		t.Errorf("total %d", n)
	}
	// One call is exact; an empty bucket is none; a collector from before
	// buckets is one call a message.
	lh = NewLatencyHistogram(LatencyHistogramConfig{})
	lh.Ingest(&LatencyEvent{TimestampNs: at, Operation: OpTcpConnect, LatencyNs: 1001, Buckets: [][2]uint64{{992, 1}, {5, 0}}, LowestNs: 1001, HighestNs: 1001})
	if p := lh.GetPercentiles(OpTcpConnect, time.Minute); p.SampleCount != 1 || p.P50Ns != 1001 || p.P99Ns != 1001 || p.MinNs != 1001 || p.MeanNs != 1001 {
		t.Errorf("one call: %+v", p)
	}
	lh.Ingest(&LatencyEvent{TimestampNs: at, Operation: OpTcpAccept, LatencyNs: 7, HighestNs: 900})
	if p := lh.GetPercentiles(OpTcpAccept, time.Minute); p.SampleCount != 1 || p.MaxNs != 7 {
		t.Errorf("without buckets: %+v", p)
	}
}

func TestParseLatencyEventBoundsItsBuckets(t *testing.T) {
	for n, ok := range map[int]bool{maxLatencyEventBuckets: true, maxLatencyEventBuckets + 1: false} {
		raw := `{"operation":"tcp_send","buckets":[` + strings.Repeat(`[1,1],`, n-1) + `[1,1]]}`
		if e, err := ParseLatencyEvent([]byte(raw)); (err == nil) != ok || (ok && len(e.Buckets) != n) {
			t.Errorf("%d buckets: %v", n, err)
		}
	}
}
