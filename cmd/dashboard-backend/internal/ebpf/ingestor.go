// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package ebpf

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"unheaded/pkg/logger"
	wotanClient "unheaded/pkg/wotan-client"
)

// IngestorConfig configures the eBPF event ingestor.
type IngestorConfig struct {
	// FlowTTL is the TTL for active flows (default: 30s).
	FlowTTL time.Duration
	// MaxFlows is the maximum tracked flows (default: 65536).
	MaxFlows int
	// LatencyWindows are the time windows for latency percentiles.
	LatencyWindows []time.Duration
	// MaxLatencySamples per window per operation (default: 10000).
	MaxLatencySamples int
	// ExpireInterval is how often to run TTL expiration (default: 5s).
	ExpireInterval time.Duration
	// EventBufferSize is the size of the recent events ring buffer.
	EventBufferSize int
}

// DefaultIngestorConfig returns sensible defaults.
func DefaultIngestorConfig() IngestorConfig {
	return IngestorConfig{
		FlowTTL:           30 * time.Second,
		MaxFlows:          65536,
		LatencyWindows:    []time.Duration{1 * time.Second, 10 * time.Second, 60 * time.Second},
		MaxLatencySamples: 10000,
		ExpireInterval:    5 * time.Second,
		EventBufferSize:   1000,
	}
}

// WotanSubscriber abstracts the Wotan client interface needed by the ingestor.
// Both wotanClient.Client and wotanClient.TopicStreamClient satisfy this.
type WotanSubscriber interface {
	Subscribe(ctx context.Context, topic, displayName string) (*wotanClient.Subscriber, error)
	StreamMessages(ctx context.Context, topic string) (<-chan *wotanClient.Message, error)
	Close() error
}

// Ingestor subscribes to eBPF Wotan topics and feeds events into
// the flow graph, latency histogram, and event buffer.
type Ingestor struct {
	config    IngestorConfig
	log       *logger.Logger
	client    WotanSubscriber
	flows     *FlowGraph
	latency   *LatencyHistogram
	events    *EventRing
	listeners []func(EventEnvelope)
	// msgListeners see each message as it arrives, before it is parsed:
	// the server's trace view reads traces.* through them (ADR-147
	// Phase 10: one subscription per topic, fanned out in the process).
	msgListeners []func(topic, payload string, at time.Time)
	listMu       sync.RWMutex
	rejoin       time.Duration // between two tries to join a topic
	created      time.Time     // start of the counters' window

	// Counters
	packetsIngested   atomic.Int64
	flowsIngested     atomic.Int64
	latencyIngested   atomic.Int64
	syscallIngested   atomic.Int64
	computeIngested   atomic.Int64
	anamnesisIngested atomic.Int64
	unknownTopics     atomic.Int64
	parseErrors       atomic.Int64
}

// EventEnvelope wraps a typed eBPF event for listener dispatch.
type EventEnvelope struct {
	// Seq is assigned by the EventRing on insert: 1, 2, 3... for the life of
	// the process. Pollers page with it; a ring position is not a cursor.
	Seq       uint64      `json:"seq"`
	Topic     string      `json:"topic"`
	Type      string      `json:"type"` // "packet", "flow", "latency", "syscall"
	Timestamp time.Time   `json:"timestamp"`
	Data      interface{} `json:"data"`
}

// EventRing is a bounded ring buffer of recent eBPF events.
type EventRing struct {
	events  []EventEnvelope
	size    int
	lastSeq uint64
	mu      sync.RWMutex
}

// NewEventRing creates a new event ring buffer.
func NewEventRing(size int) *EventRing {
	return &EventRing{
		events: make([]EventEnvelope, 0, size),
		size:   size,
	}
}

// Add stamps the event with the next sequence number, appends it (evicting
// the oldest if full) and returns the stamped event.
func (r *EventRing) Add(e EventEnvelope) EventEnvelope {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lastSeq++
	e.Seq = r.lastSeq
	r.events = append(r.events, e)
	if len(r.events) > r.size {
		r.events = r.events[len(r.events)-r.size:]
	}
	return e
}

// Since returns up to n of the newest events with Seq > afterSeq, newest
// first, and the last sequence number assigned. A poller passes back the
// highest Seq it has seen; lastSeq below that means the process restarted
// and the poller should start again from 0.
func (r *EventRing) Since(afterSeq uint64, n int) ([]EventEnvelope, uint64) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []EventEnvelope
	for i := len(r.events) - 1; i >= 0 && len(out) < n; i-- {
		if r.events[i].Seq <= afterSeq {
			break
		}
		out = append(out, r.events[i])
	}
	return out, r.lastSeq
}

// Recent returns up to n most recent events, newest first.
func (r *EventRing) Recent(n int) []EventEnvelope {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if n > len(r.events) {
		n = len(r.events)
	}
	if n == 0 {
		return nil
	}
	out := make([]EventEnvelope, n)
	for i := 0; i < n; i++ {
		out[i] = r.events[len(r.events)-1-i]
	}
	return out
}

// Count returns the number of buffered events.
func (r *EventRing) Count() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.events)
}

// NewIngestor creates a new eBPF event ingestor.
func NewIngestor(config IngestorConfig, client WotanSubscriber, log *logger.Logger) *Ingestor {
	if log == nil {
		log = logger.New(io.Discard)
	}
	return &Ingestor{
		config: config,
		log:    log,
		client: client,
		flows: NewFlowGraph(FlowGraphConfig{
			TTL:      config.FlowTTL,
			MaxFlows: config.MaxFlows,
		}),
		latency: NewLatencyHistogram(LatencyHistogramConfig{
			Windows:    config.LatencyWindows,
			MaxSamples: config.MaxLatencySamples,
		}),
		events:  NewEventRing(config.EventBufferSize),
		rejoin:  5 * time.Second,
		created: time.Now(),
	}
}

// OnEvent registers a listener for all incoming eBPF events.
func (ing *Ingestor) OnEvent(fn func(EventEnvelope)) {
	ing.listMu.Lock()
	defer ing.listMu.Unlock()
	ing.listeners = append(ing.listeners, fn)
}

// OnMessage registers a listener for every message on every ingestor topic,
// raw, with the time Wotan stamped it (now when it carries none). It runs
// inline on the topic's stream before the ingestor parses the message, so
// it must not block.
func (ing *Ingestor) OnMessage(fn func(topic, payload string, at time.Time)) {
	ing.listMu.Lock()
	defer ing.listMu.Unlock()
	ing.msgListeners = append(ing.msgListeners, fn)
}

// Topics are the Wotan topics the ingestor consumes. Nothing else in the
// dashboard should subscribe to them, or the page gets each event twice:
// the trace view reads traces.* through OnMessage. The trace-collector
// publishes each trace event once, on traces.* (ADR-147 Phase 10; the
// ebpf.{packet,flow,latency}.events mirrors are gone).
var Topics = []string{
	"traces.packet",
	"traces.flow",
	"traces.latency",
	"ebpf.syscall.events",
	"compute.hop",
	"compute.miss",
	"compute.halt",
	"compute.syscall",
	"anamnesis.birth",
	"anamnesis.hop",
	"anamnesis.death",
	"anamnesis.anomaly",
	"anamnesis.chaos",
	// cmd/perf-benchmark -scenario e2e-trace (M-089): a synthetic packet
	// between RFC 2544 benchmark addresses, so the measured path is a real
	// event's without publishing on traces.packet.
	"bench.perf.packet",
}

// Start begins ingesting events from every topic until ctx ends.
func (ing *Ingestor) Start(ctx context.Context) error {
	for _, topic := range Topics {
		go ing.streamTopic(ctx, topic)
	}

	// Start expiration loop
	go ing.expirationLoop(ctx)

	return nil
}

// join subscribes to topic and opens its stream, and tries again until it
// has one: Wotan may come up after the dashboard. nil means ctx ended.
func (ing *Ingestor) join(ctx context.Context, topic string) <-chan *wotanClient.Message {
	for failed := false; ; {
		_, err := ing.client.Subscribe(ctx, topic, "dashboard-backend")
		if err == nil {
			var ch <-chan *wotanClient.Message
			if ch, err = ing.client.StreamMessages(ctx, topic); err == nil {
				ing.log.Info().Str("topic", topic).Msg("subscribed to ebpf topic")
				return ch
			}
		}
		if !failed {
			failed = true
			ing.log.Warn().Err(err).Str("topic", topic).Msg("cannot stream ebpf topic; retrying")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(ing.rejoin):
		}
	}
}

// streamTopic streams messages from a single topic and dispatches them.
func (ing *Ingestor) streamTopic(ctx context.Context, topic string) {
	ch := ing.join(ctx, topic)
	if ch == nil {
		return
	}

	for {
		select {
		case <-ctx.Done():
			return
		case msg, ok := <-ch:
			if !ok {
				return
			}
			if msg == nil {
				continue
			}
			ing.notifyMessage(topic, msg)
			ing.dispatch(topic, msg.Payload)
		}
	}
}

// notifyMessage hands one raw message to the OnMessage listeners.
func (ing *Ingestor) notifyMessage(topic string, msg *wotanClient.Message) {
	ing.listMu.RLock()
	ls := ing.msgListeners
	ing.listMu.RUnlock()
	if len(ls) == 0 {
		return
	}
	at := msg.CreatedAt
	if at.IsZero() {
		at = time.Now()
	}
	for _, fn := range ls {
		fn(topic, msg.Payload, at)
	}
}

// dispatch parses and routes an event based on the topic.
// Payloads may be single JSON objects or batched arrays from the
// trace-collector's batch publisher. Arrays are unwrapped and each
// element is dispatched individually.
func (ing *Ingestor) dispatch(topic string, payload string) {
	data := []byte(strings.TrimSpace(payload))

	// Detect JSON arrays (batched events) and unwrap them.
	if len(data) > 0 && data[0] == '[' {
		var batch []json.RawMessage
		if err := json.Unmarshal(data, &batch); err != nil {
			ing.parseErrors.Add(1)
			return
		}
		for _, item := range batch {
			ing.dispatchSingle(topic, item)
		}
		return
	}

	ing.dispatchSingle(topic, data)
}

// dispatchSingle parses and routes a single JSON event object.
func (ing *Ingestor) dispatchSingle(topic string, data []byte) {
	switch {
	case strings.Contains(topic, "packet"):
		e, err := ParsePacketEvent(data)
		if err != nil {
			ing.parseErrors.Add(1)
			return
		}
		ing.flows.IngestPacket(e)
		ing.packetsIngested.Add(1)
		ing.emit(EventEnvelope{
			Topic:     topic,
			Type:      "packet",
			Timestamp: observedAt(e.TimestampNs, time.Now()),
			Data:      e,
		})

	case strings.Contains(topic, "flow"):
		e, err := ParseFlowEvent(data)
		if err != nil {
			ing.parseErrors.Add(1)
			return
		}
		ing.flows.IngestFlow(e)
		ing.flowsIngested.Add(1)
		ing.emit(EventEnvelope{
			Topic:     topic,
			Type:      "flow",
			Timestamp: observedAt(e.TimestampNs, time.Now()),
			Data:      e,
		})

	case strings.Contains(topic, "latency"):
		e, err := ParseLatencyEvent(data)
		if err != nil {
			ing.parseErrors.Add(1)
			return
		}
		ing.latency.Ingest(e)
		ing.latencyIngested.Add(1)
		ing.emit(EventEnvelope{
			Topic:     topic,
			Type:      "latency",
			Timestamp: observedAt(e.TimestampNs, time.Now()),
			Data:      e,
		})

	case strings.Contains(topic, "syscall"):
		e, err := ParseSyscallEvent(data)
		if err != nil {
			ing.parseErrors.Add(1)
			return
		}
		ing.syscallIngested.Add(1)
		ing.emit(EventEnvelope{
			Topic:     topic,
			Type:      "syscall",
			Timestamp: observedAt(e.TimestampNs, time.Now()),
			Data:      e,
		})

	case strings.HasPrefix(topic, "compute."):
		// Compute events (hop, miss, halt, syscall) are generic JSON payloads
		// from the Doom/Monad subsystem. Store as raw map for display.
		var raw map[string]interface{}
		if err := json.Unmarshal(data, &raw); err != nil {
			ing.parseErrors.Add(1)
			return
		}
		ing.computeIngested.Add(1)
		ing.emit(EventEnvelope{
			Topic:     topic,
			Type:      "compute",
			Timestamp: time.Now(),
			Data:      raw,
		})

	case strings.HasPrefix(topic, "anamnesis."):
		// Anamnesis events are flow-lifecycle events (birth, hop, death, anomaly, chaos).
		// Try to parse as FlowEvent first (trace-collector may bridge them).
		e, err := ParseFlowEvent(data)
		if err != nil {
			// Fallback: store as raw JSON for display
			var raw map[string]interface{}
			if err2 := json.Unmarshal(data, &raw); err2 != nil {
				ing.parseErrors.Add(1)
				return
			}
			ing.anamnesisIngested.Add(1)
			ing.emit(EventEnvelope{
				Topic:     topic,
				Type:      "anamnesis",
				Timestamp: time.Now(),
				Data:      raw,
			})
			return
		}
		ing.flows.IngestFlow(e)
		ing.anamnesisIngested.Add(1)
		ing.emit(EventEnvelope{
			Topic:     topic,
			Type:      "anamnesis",
			Timestamp: observedAt(e.TimestampNs, time.Now()),
			Data:      e,
		})

	default:
		// Unknown topic — log and count, don't silently drop
		var raw map[string]interface{}
		if err := json.Unmarshal(data, &raw); err != nil {
			ing.parseErrors.Add(1)
			return
		}
		ing.unknownTopics.Add(1)
		ing.log.Warn().Str("topic", topic).Msg("unknown topic received")
		ing.emit(EventEnvelope{
			Topic:     topic,
			Type:      "unknown",
			Timestamp: time.Now(),
			Data:      raw,
		})
	}
}

// emit adds the event to the ring buffer and notifies all listeners.
func (ing *Ingestor) emit(env EventEnvelope) {
	env = ing.events.Add(env)

	ing.listMu.RLock()
	listeners := make([]func(EventEnvelope), len(ing.listeners))
	copy(listeners, ing.listeners)
	ing.listMu.RUnlock()

	for _, fn := range listeners {
		fn(env)
	}
}

// expirationLoop periodically expires stale flows and latency samples.
func (ing *Ingestor) expirationLoop(ctx context.Context) {
	ticker := time.NewTicker(ing.config.ExpireInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			expired := ing.flows.Expire()
			ing.latency.Expire()
			if expired > 0 {
				ing.log.Debug().Int("expired_flows", expired).Msg("expired stale flows")
			}
		}
	}
}

// FlowGraph returns the underlying flow graph.
func (ing *Ingestor) FlowGraph() *FlowGraph {
	return ing.flows
}

// LatencyHistogram returns the underlying latency histogram.
func (ing *Ingestor) LatencyHistogram() *LatencyHistogram {
	return ing.latency
}

// RecentEvents returns the most recent n events.
func (ing *Ingestor) RecentEvents(n int) []EventEnvelope {
	return ing.events.Recent(n)
}

// EventsSince returns up to n of the newest events after afterSeq and the
// last sequence number assigned; see EventRing.Since.
func (ing *Ingestor) EventsSince(afterSeq uint64, n int) ([]EventEnvelope, uint64) {
	return ing.events.Since(afterSeq, n)
}

// Stats returns ingestor statistics.
func (ing *Ingestor) Stats() IngestorStats {
	return IngestorStats{
		PacketsIngested:   ing.packetsIngested.Load(),
		FlowsIngested:     ing.flowsIngested.Load(),
		LatencyIngested:   ing.latencyIngested.Load(),
		SyscallIngested:   ing.syscallIngested.Load(),
		ComputeIngested:   ing.computeIngested.Load(),
		AnamnesisIngested: ing.anamnesisIngested.Load(),
		UnknownTopics:     ing.unknownTopics.Load(),
		ParseErrors:       ing.parseErrors.Load(),
		FlowStats:         ing.flows.Stats(),
		LatencyStats:      ing.latency.Stats(),
		EventsBuffered:    ing.events.Count(),
		UptimeSeconds:     time.Since(ing.created).Seconds(),
	}
}

// IngestorStats holds ingestor statistics for the /api/v1/ebpf/stats endpoint.
type IngestorStats struct {
	PacketsIngested   int64          `json:"packets_ingested"`
	FlowsIngested     int64          `json:"flows_ingested"`
	LatencyIngested   int64          `json:"latency_ingested"`
	SyscallIngested   int64          `json:"syscall_ingested"`
	ComputeIngested   int64          `json:"compute_ingested"`
	AnamnesisIngested int64          `json:"anamnesis_ingested"`
	UnknownTopics     int64          `json:"unknown_topics"`
	ParseErrors       int64          `json:"parse_errors"`
	FlowStats         FlowGraphStats `json:"flow_stats"`
	LatencyStats      LatencyStats   `json:"latency_stats"`
	EventsBuffered    int            `json:"events_buffered"`
	// UptimeSeconds is how long the counters above have been counting.
	UptimeSeconds float64 `json:"uptime_seconds"`
}

// MarshalJSON implements json.Marshaler for IngestorStats.
func (s IngestorStats) MarshalJSON() ([]byte, error) {
	type Alias IngestorStats
	return json.Marshal(Alias(s))
}
