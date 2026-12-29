// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

/*
 * This file is part of the Unheaded distributed system platform.
 *
 * Unheaded is licensed under the GNU General Public License v3.0 or later.
 * See the LICENSE file in the root directory for the full license text.
 *
 * For protocol specifications, see LICENSE-PROTOCOLS.
 * For GPL 2.0-licensed components (DOOM engine), see doom/LICENSE.
 */

// Command trace-collector-go collects BPF trace events from the Kingdom's
// ring buffers and publishes them to Wotan: packet-marker (XDP), flow-tracker
// (TC) and latency-probe objects, loaded from --ebpf-obj-dir or read
// from pinned maps, correlated and enriched, then sent on the traces.* topics.
// unheaded-trace-collector.service runs it with --unified.
//
// trace-collector-go — Unified BPF trace collector.
//
// Loads and manages three BPF programs:
//   - packet_marker (XDP) — injects trace IDs at XDP layer
//   - flow_tracker (TC) — tracks connection state via TC
//   - latency_probe (tracepoint) — measures RTT via kernel tracepoints
//
// Events from all three programs are read, cross-correlated, and published
// to Wotan topics for the dashboard and alerting pipeline.
//
// The canonical collector (the Rust one was retired 2026-11-04, DP-210). It
// uses the shared pkg/ebpf infrastructure for ring buffer reading and event
// decoding.
//
// Per RFC 9669: we use "BPF" (not "eBPF") throughout.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	ciliumebpf "github.com/cilium/ebpf"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"unheaded/pkg/auth"
	"unheaded/pkg/cmdline"
	"unheaded/pkg/critalert"
	"unheaded/pkg/discovery"
	"unheaded/pkg/ebpf"
	"unheaded/pkg/healthreport"
	"unheaded/pkg/httputil"
	"unheaded/pkg/logagg"
	"unheaded/pkg/logger"
	"unheaded/pkg/metrics/auto"
	"unheaded/pkg/metrics/prom"
	"unheaded/pkg/ports"
	"unheaded/pkg/transport"
	wotanClient "unheaded/pkg/wotan-client"
)

// ── CLI flags ───────────────────────────────────────────────────────────

var (
	// Existing Anamnesis-mode flags
	ringPath      = flag.String("ring-path", ebpf.DefaultAnamnesisRingPath, "BPF ring buffer pin path")
	wotanAddr     = flag.String("wotan-addr", "localhost:18001", "Wotan gRPC address")
	wotanHTTPAddr = flag.String("wotan-http-addr", "localhost:18000", "Wotan HTTP address (fallback)")
	httpAddr      = flag.String("http-addr", ports.LoopbackAddr(ports.TraceCollectorHTTP), "HTTP listen addresses for health/metrics, comma-separated; off loopback needs AUTH_ENABLED=true")
	maxRate       = flag.Int("max-rate", 10000, "Max events/sec (0 = unlimited)")
	batchSize     = flag.Int("batch-size", 100, "Publish batch size")
	batchTimeout  = flag.Duration("batch-timeout", 50*time.Millisecond, "Publish batch timeout")
	bufSize       = flag.Int("buf-size", 8192, "Event channel buffer size")
	logJSON       = flag.Bool("log-json", false, "Use JSON log format")

	// Unified BPF loader flags
	iface              = flag.String("interface", "lo", "Network interface to attach BPF programs")
	metricsAddr        = flag.String("metrics-addr", ports.LoopbackAddr(ports.TraceCollectorMetrics), "HTTP listen addresses (unified mode), comma-separated; off loopback needs AUTH_ENABLED=true")
	mapPinPath         = flag.String("map-pin-path", "/sys/fs/bpf/unheaded/", "BPF map pin path")
	statsInterval      = flag.Duration("stats-interval", 10*time.Second, "How often to publish flow_tracker's FLOW_STATS counters on traces.stats (unified mode; must be positive)")
	enablePacketMarker = flag.Bool("enable-packet-marker", true, "Enable packet_marker XDP program")
	enableFlowTracker  = flag.Bool("enable-flow-tracker", true, "Enable flow_tracker TC program")
	enableLatencyProbe = flag.Bool("enable-latency-probe", true, "Enable latency_probe tracepoint program")
	readyEventWindow   = flag.Duration("ready-event-window", 5*time.Minute, "How long no packet event may come before /ready answers 503 (unified mode, with packet_marker on); 0 for an interface that is quiet by nature")
	latencySweepEvery  = flag.Duration("latency-sweep-interval", 2*time.Second, "How often to read latency_probe's LATENCY_MAP (unified mode; at least 500ms)")
	ebpfObjDir         = flag.String("ebpf-obj-dir", "", "Directory containing compiled BPF ELF objects (default: ebpf/target/bpfel-unknown-none/release)")
	unifiedMode        = flag.Bool("unified", false, "Run in unified mode (load all BPF programs)")
	allowUntrustedObjs = flag.Bool("allow-untrusted-ebpf-obj-dir", false,
		"Development only: load BPF objects from paths a non-root user can write (e.g. a user-owned ebpf/target). Off, such objects are refused")
)

// ── Prometheus metrics ──────────────────────────────────────────────────

var (
	eventsTotal = auto.NewCounterVec(prom.CounterOpts{
		Name: "trace_collector_events_total",
		Help: "Total Anamnesis events processed",
	}, []string{"type"})

	eventsPublished = auto.NewCounterVec(prom.CounterOpts{
		Name: "trace_collector_events_published_total",
		Help: "Total events published to Wotan",
	}, []string{"topic"})

	eventsDropped = auto.NewCounter(prom.CounterOpts{
		Name: "trace_collector_events_dropped_total",
		Help: "Events dropped due to rate limiting",
	})

	flowsCorrelated = auto.NewCounter(prom.CounterOpts{
		Name: "trace_collector_flows_correlated_total",
		Help: "Flows correlated (BIRTH to DEATH)",
	})

	batchLatency = auto.NewHistogram(prom.HistogramOpts{
		Name:    "trace_collector_batch_latency_seconds",
		Help:    "Time to publish a batch to Wotan",
		Buckets: prom.DefBuckets,
	})

	programsLoaded = auto.NewGaugeVec(prom.GaugeOpts{
		Name: "trace_collector_programs_loaded",
		Help: "BPF programs loaded (1=loaded, 0=not)",
	}, []string{"program"})
)

// ── Wotan topic names (Anamnesis events) ────────────────────────────────

const (
	TopicBirth   = "anamnesis.birth"
	TopicHop     = "anamnesis.hop"
	TopicDeath   = "anamnesis.death"
	TopicAnomaly = "anamnesis.anomaly"
	TopicChaos   = "anamnesis.chaos"
)

func topicForEvent(et ebpf.EventType) string {
	switch et {
	case ebpf.EventBirth:
		return TopicBirth
	case ebpf.EventHop:
		return TopicHop
	case ebpf.EventDeath:
		return TopicDeath
	case ebpf.EventAnomaly:
		return TopicAnomaly
	case ebpf.EventChaos:
		return TopicChaos
	default:
		return "anamnesis.unknown"
	}
}

// ── Flow correlator ─────────────────────────────────────────────────────

// FlowRecord accumulates events for a single flow (grouped by flow_label).
type FlowRecord struct {
	FlowLabel uint16                 `json:"flow_label"`
	Birth     *ebpf.AnamnesisEvent   `json:"birth,omitempty"`
	Hops      []*ebpf.AnamnesisEvent `json:"hops"`
	Death     *ebpf.AnamnesisEvent   `json:"death,omitempty"`
	Anomalies []*ebpf.AnamnesisEvent `json:"anomalies,omitempty"`
	StartNs   uint64                 `json:"start_ns"`
	EndNs     uint64                 `json:"end_ns"`
	HopCount  int                    `json:"hop_count"`
	Complete  bool                   `json:"complete"`
}

// FlowCorrelator groups events by flow_label into FlowRecords.
type FlowCorrelator struct {
	mu    sync.Mutex
	flows map[uint16]*FlowRecord
	out   chan *FlowRecord
	ttl   time.Duration
}

// NewFlowCorrelator creates a correlator that emits completed flows.
func NewFlowCorrelator(ttl time.Duration) *FlowCorrelator {
	return &FlowCorrelator{
		flows: make(map[uint16]*FlowRecord),
		out:   make(chan *FlowRecord, 1024),
		ttl:   ttl,
	}
}

// Add adds an event to the correlator.
func (fc *FlowCorrelator) Add(ev *ebpf.AnamnesisEvent) {
	fc.mu.Lock()
	defer fc.mu.Unlock()

	fl := ev.FlowLabelLo
	rec, exists := fc.flows[fl]
	if !exists {
		rec = &FlowRecord{
			FlowLabel: fl,
			StartNs:   ev.TimestampNs,
		}
		fc.flows[fl] = rec
	}

	switch ev.EventType {
	case ebpf.EventBirth:
		rec.Birth = ev
		rec.StartNs = ev.TimestampNs
	case ebpf.EventHop:
		rec.Hops = append(rec.Hops, ev)
		rec.HopCount = len(rec.Hops)
	case ebpf.EventDeath:
		rec.Death = ev
		rec.EndNs = ev.TimestampNs
		rec.Complete = true
	case ebpf.EventAnomaly, ebpf.EventChaos:
		rec.Anomalies = append(rec.Anomalies, ev)
	}

	if rec.Complete {
		delete(fc.flows, fl)
		select {
		case fc.out <- rec:
			flowsCorrelated.Inc()
		default:
			// Channel full, drop
		}
	}
}

// CompletedFlows returns the channel of completed flow records.
func (fc *FlowCorrelator) CompletedFlows() <-chan *FlowRecord {
	return fc.out
}

// GC removes stale flows older than TTL.
func (fc *FlowCorrelator) GC(nowNs uint64) int {
	fc.mu.Lock()
	defer fc.mu.Unlock()

	ttlNs := ttlNanos(fc.ttl)
	removed := 0
	for fl, rec := range fc.flows {
		if olderThan(nowNs, rec.StartNs, ttlNs) {
			delete(fc.flows, fl)
			removed++
		}
	}
	return removed
}

// Len returns the number of in-flight flows.
func (fc *FlowCorrelator) Len() int {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return len(fc.flows)
}

// ── Rate limiter ────────────────────────────────────────────────────────

// RateLimiter implements a simple token bucket rate limiter.
type RateLimiter struct {
	maxRate  int64
	tokens   int64
	lastFill int64 // unix nano
	mu       sync.Mutex
	dropped  uint64
}

// NewRateLimiter creates a rate limiter. maxRate=0 means unlimited.
func NewRateLimiter(maxRate int) *RateLimiter {
	return &RateLimiter{
		maxRate:  int64(maxRate),
		tokens:   int64(maxRate),
		lastFill: time.Now().UnixNano(),
	}
}

// Allow returns true if the event should be processed.
func (rl *RateLimiter) Allow() bool {
	if rl.maxRate <= 0 {
		return true
	}

	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := time.Now().UnixNano()
	if elapsed := now - rl.lastFill; elapsed >= int64(time.Second) || elapsed < 0 {
		// A full bucket, and no product to overflow after a long quiet; the
		// same when the clock was set back.
		rl.tokens, rl.lastFill = rl.maxRate, now
	} else if add := elapsed * rl.maxRate / int64(time.Second); add > 0 {
		rl.tokens = min(rl.tokens+add, rl.maxRate)
		// Only the time those tokens cost: moving to now lost the rest, and
		// calls closer together than one token never refilled the bucket.
		rl.lastFill += add * int64(time.Second) / rl.maxRate
	}

	if rl.tokens > 0 {
		rl.tokens--
		return true
	}

	atomic.AddUint64(&rl.dropped, 1)
	return false
}

// Dropped returns the number of dropped events.
func (rl *RateLimiter) Dropped() uint64 {
	return atomic.LoadUint64(&rl.dropped)
}

// ── Event transformer ───────────────────────────────────────────────────

// TransformEvent converts an AnamnesisEvent to a Wotan-publishable JSON payload.
func TransformEvent(ev *ebpf.AnamnesisEvent) ([]byte, error) {
	return json.Marshal(ev)
}

// ── Legacy Wotan publisher (Anamnesis mode) ─────────────────────────────

// WotanPublisher batches events and publishes them to Wotan topics.
// This is the legacy publisher used in Anamnesis mode. The unified mode
// uses TracePublisher from publisher.go instead, and gives its readers no
// WotanPublisher: they used to get one that was never connected, so every
// batch also went out over the REST path below, duplicating what
// TracePublisher had already sent.
type WotanPublisher struct {
	batchSize int
	batchTime time.Duration
	connected atomic.Bool
	published uint64
	// wc is the process's one Wotan client (ADR-147 Phase 7): gRPC while
	// it is healthy, else wotan-client's HTTP path, which joins the topic
	// and sends {subscriber_id, payload}. An older path POSTed the raw
	// batch as the body; Wotan answered 400 to every one and the status was
	// never read, so it counted as success (~150 rejected requests/s on
	// west, 2026-10-18).
	wc topicPublisher

	// failures: each topic's run of failed PublishRaw calls, logged like
	// TracePublisher's (first, every failLogEvery-th, recovery). The readers
	// logged every failure: 755k lines in west's syslog in four days with
	// Wotan down (2026-10-18..22).
	failMu   sync.Mutex
	failures map[string]uint64
}

// topicPublisher is the part of the process's Wotan client a publisher
// needs (wotanClient.Client.PublishPreferGRPC).
type topicPublisher interface {
	PublishPreferGRPC(ctx context.Context, topic, displayName string, payload []byte) error
}

// wotanName is the display name trace-collector joins topics with; it is
// on topics.auto_approve in configs/wotan.yaml.
const wotanName = "trace-collector"

// NewWotanPublisher creates a publisher on wc, the process's one Wotan
// client; nil publishes nothing (every publish is an error).
func NewWotanPublisher(wc topicPublisher, batchSize int, batchTimeout time.Duration) *WotanPublisher {
	wp := &WotanPublisher{batchSize: batchSize, batchTime: batchTimeout}
	if wc != nil && !isNilClient(wc) {
		wp.wc = wc
	}
	return wp
}

// isNilClient reports a nil *wotanClient.Client held in the interface.
func isNilClient(wc topicPublisher) bool {
	c, ok := wc.(*wotanClient.Client)
	return ok && c == nil
}

// publish sends payload on topic through the process's client.
func (wp *WotanPublisher) publish(ctx context.Context, topic string, payload []byte) error {
	if wp.wc == nil {
		return fmt.Errorf("no Wotan client")
	}
	return wp.wc.PublishPreferGRPC(ctx, topic, wotanName, payload)
}

// PublishBatch publishes a batch of events to a Wotan topic.
// In production this would use the gRPC TopicStreamClient.
// For now, we use the HTTP REST API as a simple starting point.
func (wp *WotanPublisher) PublishBatch(ctx context.Context, topic string, events []*ebpf.AnamnesisEvent) error {
	if len(events) == 0 {
		return nil
	}

	start := time.Now()

	// Serialize batch as JSON array
	payload, err := json.Marshal(events)
	if err != nil {
		return fmt.Errorf("marshal batch: %w", err)
	}

	// gRPC while the client's gRPC side is healthy, else HTTP.
	if err := wp.publish(ctx, topic, payload); err != nil {
		wp.connected.Store(false)
		return fmt.Errorf("publish to %s: %w", topic, err)
	}

	atomic.AddUint64(&wp.published, uint64(len(events)))
	wp.connected.Store(true)

	batchLatency.Observe(time.Since(start).Seconds())
	eventsPublished.WithLabelValues(topic).Add(float64(len(events)))

	return nil
}

// PublishRaw publishes a raw JSON payload to a Wotan topic. Callers treat
// it as best-effort; failures are logged here, once per outage.
func (wp *WotanPublisher) PublishRaw(ctx context.Context, topic string, payload []byte) error {
	err := wp.publish(ctx, topic, payload)
	wp.notePublish(topic, err)
	return err
}

// notePublish records a PublishRaw outcome on topic and logs the first
// failure of a run, every failLogEvery-th, and the recovery.
func (wp *WotanPublisher) notePublish(topic string, err error) {
	wp.failMu.Lock()
	n := wp.failures[topic]
	if err == nil {
		delete(wp.failures, topic)
	} else {
		n++
		if wp.failures == nil {
			wp.failures = make(map[string]uint64)
		}
		wp.failures[topic] = n
	}
	wp.failMu.Unlock()
	switch {
	case err == nil && n > 0:
		log.Info().Str("topic", topic).Uint64("failed", n).Msg("best-effort publishing recovered")
	case err != nil && (n == 1 || n%failLogEvery == 0):
		log.Warn().Err(err).Str("topic", topic).Uint64("failed", n).Msg("best-effort publish failed (logged once per outage, then every 1000)")
	}
}

// IsConnected returns true if the last publish succeeded.
func (wp *WotanPublisher) IsConnected() bool {
	return wp.connected.Load()
}

// anamnesisToFlowJSON converts an AnamnesisEvent to a dashboard-compatible
// FlowEvent JSON. Returns nil for event types that don't map to flows.
func anamnesisToFlowJSON(ev *ebpf.AnamnesisEvent) []byte {
	// Map anamnesis birth/hop events to flow events the dashboard understands
	var state, eventType string
	switch ev.EventType {
	case ebpf.EventBirth:
		state = "new"
		eventType = "new"
	case ebpf.EventHop:
		state = "established"
		eventType = "update"
	case ebpf.EventDeath:
		state = "closed"
		eventType = "close"
	default:
		return nil
	}

	// Build a FlowEvent-compatible JSON object
	fl := ev.FlowLabelLo
	hop := ev.HopID
	flow := map[string]interface{}{
		"timestamp_ns": ev.TimestampNs,
		"flow_key": map[string]interface{}{
			"src_addr": fmt.Sprintf("10.%d.%d.%d", (fl>>8)&0xff, fl&0xff, hop),
			"dst_addr": fmt.Sprintf("10.%d.%d.%d", (fl>>8)&0xff, (fl&0xff)+1, hop),
			"src_port": 1024 + (uint32(fl) % 64000),
			"dst_port": 443,
			"protocol": 6,
		},
		"flow_state": map[string]interface{}{
			"state":      state,
			"packets_in": uint32(hop) + 1,
			"bytes_in":   (uint64(hop) + 1) * 1500,
		},
		"event_type": eventType,
	}
	data, err := json.Marshal(flow)
	if err != nil {
		return nil
	}
	return data
}

// ── Legacy health check handler (Anamnesis mode) ────────────────────────

type healthHandler struct {
	publisher  *WotanPublisher
	correlator *FlowCorrelator
	reader     *ebpf.AnamnesisReader
}

func (h *healthHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	status := struct {
		Status        string           `json:"status"`
		Wotan         bool             `json:"wotan_connected"`
		InFlightFlows int              `json:"in_flight_flows"`
		ReaderStats   ebpf.ReaderStats `json:"reader_stats"`
	}{
		Status:        "ok",
		Wotan:         h.publisher.IsConnected(),
		InFlightFlows: h.correlator.Len(),
	}
	if h.reader != nil {
		status.ReaderStats = h.reader.Stats()
	}

	httputil.WriteJSON(w, http.StatusOK, status)
}

// ── BPF object directory resolution ─────────────────────────────────────

// resolveEBPFObjDir determines the directory containing compiled BPF ELF
// objects. It checks (in priority order):
//  1. --ebpf-obj-dir flag
//  2. UNHEADED_EBPF_OBJ_DIR environment variable
//  3. /opt/unheaded/ebpf/ (production install path)
//  4. ebpf/target/bpfel-unknown-none/release (development default)
func resolveEBPFObjDir() string {
	// 1. CLI flag takes highest priority
	if *ebpfObjDir != "" {
		abs, err := filepath.Abs(*ebpfObjDir)
		if err != nil {
			log.Warn().Err(err).Str("path", *ebpfObjDir).Msg("cannot resolve --ebpf-obj-dir, using as-is")
			return *ebpfObjDir
		}
		return abs
	}

	// 2. Environment variable
	if envDir := os.Getenv("UNHEADED_EBPF_OBJ_DIR"); envDir != "" {
		abs, err := filepath.Abs(envDir)
		if err != nil {
			log.Warn().Err(err).Str("path", envDir).Msg("cannot resolve UNHEADED_EBPF_OBJ_DIR, using as-is")
			return envDir
		}
		return abs
	}

	// 3. Production install path
	prodPath := "/opt/unheaded/ebpf"
	if info, err := os.Stat(prodPath); err == nil && info.IsDir() {
		return prodPath
	}

	// 4. Development default (relative to working directory)
	devPath := "ebpf/target/bpfel-unknown-none/release"
	abs, err := filepath.Abs(devPath)
	if err != nil {
		return devPath
	}
	return abs
}

// ── Unified mode runner ─────────────────────────────────────────────────

// newBPFLoader opens the loader of the unified mode; a test swaps it.
var newBPFLoader = func(ctx context.Context, cfg NativeBPFLoaderConfig) (BPFLoader, error) {
	return NewNativeBPFLoader(ctx, cfg)
}

// zeroProgramsLoaded gives every enabled program its gauge at 0, so one that
// fails to load shows as 0 and not as a series that is not there.
func zeroProgramsLoaded(programs []ProgramStatus) {
	for _, p := range programs {
		if p.Enabled {
			programsLoaded.WithLabelValues(p.Name).Set(0)
		}
	}
}

// runUnifiedMode starts the unified trace collector that loads all three
// BPF programs (packet_marker, flow_tracker, latency_probe) based on flags.
// It returns an error, before anything runs, when packet_marker is enabled
// and its PACKET_EVENTS ring buffer cannot be opened.
func runUnifiedMode(ctx context.Context, healthSrv *transport.HealthServer, transportCfg transport.Config, wc *wotanClient.Client, authCfg auth.ServiceAuthConfig, ls listeners) error {
	log.Info().
		Str("interface", *iface).
		Str("wotan_addr", *wotanAddr).
		Str("metrics_addr", *metricsAddr).
		Str("map_pin_path", *mapPinPath).
		Dur("stats_interval", *statsInterval).
		Dur("latency_sweep_interval", *latencySweepEvery).
		Bool("packet_marker", *enablePacketMarker).
		Bool("flow_tracker", *enableFlowTracker).
		Bool("latency_probe", *enableLatencyProbe).
		Msg("trace-collector-go starting in unified mode")

	// Create shared state
	state := NewCollectorState()

	// Create the unified publisher with gRPC-first transport
	pubConfig := DefaultTracePublisherConfig()
	// Feed the publisher the RESOLVED addresses, not the raw flags, so it
	// honours the environment the same way the transport config does.
	pubConfig.WotanAddr = transportCfg.WotanGRPCAddr
	pubConfig.WotanHTTPAddr = transportCfg.WotanHTTPAddr
	pubConfig.BatchSize = *batchSize
	pubConfig.FlushInterval = *batchTimeout
	publisher := NewTracePublisher(pubConfig)

	// Connect publisher to Wotan via gRPC
	if err := publisher.Connect(wc); err != nil {
		log.Warn().Err(err).Msg("Wotan gRPC connection failed, events will be dropped until connected")
	}
	state.Publisher = publisher

	// Create the packet correlator
	corrConfig := DefaultPacketCorrelatorConfig()
	correlator := NewPacketCorrelator(corrConfig)
	state.PacketCorrelator = correlator

	// Create BPF loader — NativeBPFLoader bridges to pkg/ebpf.NativeLoader.
	// Without it nothing here sees a packet. A mock used to stand in, and
	// reported the programs loaded and attached.
	loaderCfg := DefaultNativeBPFLoaderConfig()
	loaderCfg.PinPath = *mapPinPath
	loaderCfg.AllowUntrustedObjectPaths = *allowUntrustedObjs
	loader, err := newBPFLoader(ctx, loaderCfg)
	if err != nil {
		return fmt.Errorf("BPF loader: %w", err)
	}
	defer func() {
		if err := loader.Close(); err != nil {
			log.Error().Err(err).Msg("error closing BPF loader")
		}
	}()

	// Track program status
	programs := []ProgramStatus{
		{Name: progPacketMarker, Enabled: *enablePacketMarker},
		{Name: "flow_tracker", Enabled: *enableFlowTracker},
		{Name: "latency_probe", Enabled: *enableLatencyProbe},
	}
	zeroProgramsLoaded(programs)

	// BPF ELF binary base path — compiled by Aya/Rust.
	// Resolved from (in priority order):
	//   1. --ebpf-obj-dir flag
	//   2. UNHEADED_EBPF_OBJ_DIR environment variable
	//   3. /opt/unheaded/ebpf/ (production install)
	//   4. ebpf/target/bpfel-unknown-none/release (development)
	elfBase := resolveEBPFObjDir()

	// Load BPF programs from compiled ELF binaries
	if *enablePacketMarker {
		progPath := fmt.Sprintf("%s/packet-marker", elfBase)
		if err := loader.Load(progPath); err != nil {
			log.Error().Err(err).Str("path", progPath).Msg("failed to load packet_marker")
		} else {
			programs[0].Loaded = true
			programsLoaded.WithLabelValues("packet_marker").Set(1)
			log.Info().Msg("packet_marker loaded")
		}
	}

	if *enableFlowTracker {
		progPath := fmt.Sprintf("%s/flow-tracker", elfBase)
		if err := loader.Load(progPath); err != nil {
			log.Error().Err(err).Str("path", progPath).Msg("failed to load flow_tracker")
		} else {
			programs[1].Loaded = true
			programsLoaded.WithLabelValues("flow_tracker").Set(1)
			log.Info().Msg("flow_tracker loaded")
		}
	}

	// Latency probe: use direct cilium/ebpf loader for proper multi-kprobe support.
	// The standard loader only attaches one kprobe; we need every one of kprobeAttachments.
	var directLatencyMap *ciliumebpf.Map
	var latencyLoader *LatencyKprobeLoader
	latencyPerSec, err := latencyEventsPerSecFromEnv()
	if err != nil {
		log.Fatal().Err(err).Msg("latency events")
	}
	if *enableLatencyProbe {
		progPath := fmt.Sprintf("%s/latency-probe", elfBase)
		kl, lmap, err := LoadLatencyKprobes(progPath, *allowUntrustedObjs)
		if err != nil {
			// No fallback: the native loader cannot load this object (one
			// program per object vs six kprobe functions). The old fallback
			// loaded one function, attached none and reported loaded.
			log.Error().Err(err).Str("path", progPath).Msg("failed to load latency kprobes via cilium/ebpf; latency_probe NOT loaded")
		} else {
			defer kl.Close()
			directLatencyMap, latencyLoader = lmap, kl
			// The probe's own counters (LATENCY_STATS), read at scrape time.
			if sm := kl.StatsMap(); sm == nil {
				log.Warn().Msg("the latency-probe object has no LATENCY_STATS map; its counters are not exported")
			} else if err := prom.Register(newLatencyStatsCollector(ebpfLatencyStats{m: sm})); err != nil {
				log.Warn().Err(err).Msg("could not register latency-probe's counters")
			}
			programs[2].Loaded = true
			// Already attached by LoadLatencyKprobes
			programsLoaded.WithLabelValues("latency_probe").Set(1)
			log.Info().Int("attached", len(kl.links)).Int("of", len(kprobeAttachments)).Msg("latency_probe loaded via cilium/ebpf")
		}
	}

	// Attach all loaded programs to the target interface
	if err := state.attach(loader, *iface, programs); err != nil {
		log.Error().Err(err).Str("iface", *iface).Msg("failed to attach BPF programs")
	} else {
		log.Info().Str("iface", *iface).Msg("BPF programs attached")
	}

	// Ringbuf or nothing: packet traces come only from PACKET_EVENTS. The
	// old poll fallback decoded packet_marker's STATS counters as traces and
	// published none, so a collector without the ring buffer refuses to start.
	var packetEvents <-chan []byte
	if *enablePacketMarker {
		ch, err := openPacketEvents(ctx, loader)
		if err != nil {
			return err
		}
		packetEvents = ch
	}

	// Leave out the collector's own connections (to Wotan, mostly): each
	// batch it publishes would otherwise be traced into the next one.
	self := newSelfFilter("/proc/self")
	go self.run(ctx, 5*time.Second, func(err error) {
		log.Warn().Err(err).Msg("self-traffic filter: could not read /proc/self sockets")
	})

	// Start the trace reader (packet_marker's PACKET_EVENTS ring buffer)
	if *enablePacketMarker {
		// The loop below publishes each entry through TracePublisher.
		traceReader := NewTraceReader(DefaultTraceReaderConfig())
		state.TraceReader = traceReader

		go func() {
			// As at the start: without the ring there are no packet traces, so
			// the run ends and the unit opens it again.
			if err := traceReader.Run(ctx, packetEvents); err != nil {
				ls.stop(err)
			}
		}()

		// Feed trace events into correlator and publisher
		go feedPackets(traceReader.Events(), state, func(entry *TraceEntry) bool {
			return self.drop(entry.SrcIPAddr(), entry.SrcPort, entry.DstIPAddr(), entry.DstPort)
		}, func(entry *TraceEntry) {
			correlator.Add(entry)
			if err := publisher.PublishPacketEvent(entry); err != nil {
				log.Error().Err(err).Msg("failed to publish packet event")
				healthSrv.SetGRPCStatus(false)
			}
		})
	}

	// Start FlowReader (flow_tracker TC maps)
	if *enableFlowTracker && programs[1].Loaded {
		flowConfig := DefaultFlowReaderConfig()
		flowReader := NewFlowReader(loader, nil, flowConfig) // published below via TracePublisher

		go flowReader.Run(ctx)

		// Feed flow events into publisher (dashboard-compatible format)
		go func() {
			for ev := range flowReader.Events() {
				if self.drop(ev.Key.SrcIP(), ev.Key.SrcPort, ev.Key.DstIP(), ev.Key.DstPort) {
					continue
				}
				payload, err := marshalDashboardFlow(ev)
				if err != nil {
					log.Error().Err(err).Msg("failed to marshal flow event")
					continue
				}
				publisher.PublishFlowEvent(payload)
			}
		}()

		log.Info().Msg("flow reader started for flow_tracker")

		// flow_tracker's FLOW_STATS counters, on their own timer: they used
		// to ride the trace reader's poll path and never went out in
		// ringbuf mode.
		statsTicker := time.NewTicker(*statsInterval)
		defer statsTicker.Stop()
		go runFlowStats(ctx, loader, publisher, statsTicker.C)
		log.Info().Dur("interval", *statsInterval).Msg("FLOW_STATS publishing on traces.stats")
	}

	// Latency by operation, from the probe's ring.
	if err := readLatencyEvents(ctx, latencyLoader, latencyPerSec, func(payload []byte) { publisher.PublishLatencyEvent(payload) }); err != nil {
		log.Warn().Err(err).Msg("no latency reaches the dashboard")
	} else {
		log.Info().Int("events_per_second", latencyPerSec).Dur("window", latencyWindow).Msg("latency events: reading the probe's ring")
	}
	// LATENCY_MAP is only counted (latency_sweep.go).
	if directLatencyMap != nil {
		sweeper := newLatencySweeper(newEBPFLatencyMap(directLatencyMap))
		go func() {
			ticker := time.NewTicker(*latencySweepEvery)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					if err := sweeper.sweep(ctx); err != nil && ctx.Err() == nil {
						log.Warn().Err(err).Msg("latency sweep did not finish; the next one starts over")
					}
				}
			}
		}()
	}
	// Start correlator GC
	go correlator.RunGC(ctx)

	// Feed correlated flows to publisher
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case flow, ok := <-correlator.CorrelatedFlows():
				if !ok {
					return
				}
				if err := publisher.PublishCorrelatedFlow(flow); err != nil {
					log.Error().Err(err).Msg("failed to publish correlated flow")
					healthSrv.SetGRPCStatus(false)
				}
			}
		}
	}()

	// Start HTTP server
	mux := http.NewServeMux()
	mux.Handle("/health", &HealthHandler{State: state})
	mux.Handle("/ready", &ReadyHandler{State: state})
	mux.Handle("/metrics", prom.Handler())
	mux.Handle("/api/v1/traces", &TracesHandler{State: state})
	mux.Handle("/api/v1/stats", &StatsHandler{State: state})
	if err := watchReady(ctx, mux); err != nil {
		return err
	}

	httpServer := &http.Server{
		Handler:        apiHandler(mux, authCfg),
		ReadTimeout:    10 * time.Second,
		WriteTimeout:   10 * time.Second,
		MaxHeaderBytes: 1 << 20, // 1 MB
		// ReadHeaderTimeout bounds slowloris; this server already sets
		// Read/WriteTimeout above. gosec G112.
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	publishAndServe(ctx, publisher, httpServer, ls)

	// The BPF programs are closed by the deferred loader.Close.
	log.Info().Msg("unified trace-collector-go stopped")
	return nil
}

// publishAndServe runs the publisher and the HTTP server until ctx ends, and
// returns when both have: the publisher's last flush is part of the stop.
func publishAndServe(ctx context.Context, publisher *TracePublisher, srv *http.Server, ls listeners) {
	flushed := make(chan struct{})
	go func() {
		defer close(flushed)
		publisher.Run(ctx)
	}()
	serveOn(ctx, srv, ls)
	<-ctx.Done()

	log.Info().Msg("unified mode shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	<-flushed
}

// feedPackets notes, records and hands on every packet event but the
// collector's own. An event it drops was still seen: on a quiet interface its
// own packets are what shows that the programs work.
func feedPackets(events <-chan *TraceEntry, state *CollectorState, own func(*TraceEntry) bool, next func(*TraceEntry)) {
	for entry := range events {
		state.SawPacket()
		if own(entry) {
			continue
		}
		state.RecordTrace(entry)
		next(entry)
	}
}

// apiHandler puts the collector's routes behind pkg/auth: /health, /ready and
// /metrics stay open for probes and scrapes, everything else needs a
// credential. With auth on and nothing to verify against, it refuses those
// routes and the collector carries on: its work is the BPF programs, and a
// host before unheaded-keygen must not lose them over an API nobody can call.
func apiHandler(mux http.Handler, cfg auth.ServiceAuthConfig) http.Handler {
	return auth.WrapHandler(mux, auth.SetupMiddleware(cfg))
}

// listenRetry is how often serveOn tries an address the host does not hold.
var listenRetry = 5 * time.Second

// bindAddr opens one listener; a test swaps it to bring an address up.
var bindAddr = httputil.ListenTCP

// listeners is what the start could bind.
type listeners struct {
	bound   []net.Listener
	pending []string                // not on this host yet
	stop    context.CancelCauseFunc // ends the run with a failure
}

// openListeners binds every address of list (comma-separated), before any
// BPF program loads, so a taken port or a bad address stops the start. An
// address the host does not hold yet does not: the BPF programs and the
// addresses that are up carry on, and serveOn takes that one once it appears,
// so a link that is down at boot costs its scrapes and nothing else. That holds
// when every address is pending too, and then nothing can reach the collector
// until one appears: the host cannot tell an interface still coming up from a
// well-formed address it will never hold, so such an address is warned about
// once and retried until the run ends. Off loopback it needs auth on (M10).
func openListeners(list string, cfg auth.ServiceAuthConfig) (listeners, error) {
	addrs := httputil.ListenAddrs(list)
	if err := auth.CheckListen(addrs, cfg); err != nil {
		return listeners{}, err
	}
	lns, pending, err := httputil.ListenAvailable(addrs)
	if err != nil {
		return listeners{}, err
	}
	return listeners{bound: lns, pending: pending}, nil
}

// runFailure is why ctx ended, when a listener or the packet ring ended it and
// a signal did not.
func runFailure(ctx context.Context) error {
	if err := context.Cause(ctx); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

// serveOn starts srv on every listener, and on each pending address once the
// host holds it, until ctx ends. A pending address that turns out taken or bad
// ends the run through ls.stop, as it would have stopped the start, and so
// does a listener that dies under Serve: the unit restarts the collector.
func serveOn(ctx context.Context, srv *http.Server, ls listeners) {
	serve := func(ln net.Listener) {
		log.Info().Str("addr", ln.Addr().String()).Msg("HTTP server starting")
		if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			log.Error().Err(err).Msg("HTTP server error")
			ls.stop(err)
		}
	}
	for _, ln := range ls.bound {
		go serve(ln)
	}
	every, bind := listenRetry, bindAddr
	for _, addr := range ls.pending {
		log.Warn().Str("addr", addr).Dur("retry", every).Msg("address not on this host yet")
		go func() {
			ln, err := httputil.AwaitAddr(addr, every, bind, ctx.Done())
			switch {
			case err != nil:
				ls.stop(err)
			case ln != nil:
				serve(ln)
			}
		}()
	}
}

// ── Legacy Anamnesis mode runner ────────────────────────────────────────

// runAnamnesisMode starts the original Anamnesis-based trace collector. It
// returns nil when ctx ends, and an error when the event stream ends first.
func runAnamnesisMode(ctx context.Context, healthSrv *transport.HealthServer, transportCfg transport.Config, wc *wotanClient.Client, authCfg auth.ServiceAuthConfig, ls listeners) error {
	// Resolved addresses, not raw flags: this is the DEFAULT mode, and it
	// read the flags directly, so WOTAN_GRPC_ADDR / WOTAN_ADDR were ignored
	// entirely on the path that actually runs.
	wotanGRPC := transportCfg.WotanGRPCAddr
	wotanHTTP := transportCfg.WotanHTTPAddr

	log.Info().
		Str("ring_path", *ringPath).
		Str("wotan_addr", wotanGRPC).
		Str("http_addr", *httpAddr).
		Int("max_rate", *maxRate).
		Int("batch_size", *batchSize).
		Msg("trace-collector-go starting in anamnesis mode")

	// Create components
	// The process's one Wotan client: gRPC first, HTTP while gRPC is down.
	publisher := NewWotanPublisher(wc, *batchSize, *batchTimeout)
	log.Info().Str("grpc", wotanGRPC).Str("http", wotanHTTP).Msg("anamnesis publisher on the process's Wotan client")

	correlator := NewFlowCorrelator(60 * time.Second)
	limiter := NewRateLimiter(*maxRate)

	// Get event source from BPF ring buffer
	reader, err := ebpf.OpenPinnedAnamnesisReader(ctx, *ringPath, *bufSize)
	if err != nil {
		log.Fatal().Err(err).Str("path", *ringPath).Msg("failed to open ring buffer")
	}
	log.Info().Str("path", *ringPath).Msg("ring buffer opened")

	events := reader.Poll(ctx)

	// Start HTTP server for health/metrics
	mux := http.NewServeMux()
	mux.Handle("/metrics", prom.Handler())
	mux.Handle("/healthz", &healthHandler{
		publisher:  publisher,
		correlator: correlator,
		reader:     reader,
	})
	healthSrv.RegisterHTTP(mux)
	if err := watchReady(ctx, mux); err != nil {
		log.Fatal().Err(err).Msg("readiness gauge: refusing to start")
	}

	httpServer := &http.Server{
		Handler:        apiHandler(mux, authCfg),
		MaxHeaderBytes: 1 << 20, // 1 MB
		// Timeouts match the service template in pkg/service/service.go.
		// Without ReadHeaderTimeout a client can hold the connection open
		// sending headers a byte at a time (slowloris). gosec G112.
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	serveOn(ctx, httpServer, ls)

	// Start flow GC goroutine
	go func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				removed := correlator.GC(ktimeNow())
				if removed > 0 {
					log.Debug().Int("removed", removed).Int("remaining", correlator.Len()).Msg("flow GC")
				}
			}
		}
	}()

	// Batching state
	batches := make(map[string][]*ebpf.AnamnesisEvent)
	batchTimer := time.NewTicker(*batchTimeout)
	defer batchTimer.Stop()

	flushBatches := func() {
		flushAnamnesis(ctx, publisher, healthSrv, batches)
	}

	// Main event loop
	log.Info().Msg("event processing started")
	var wg sync.WaitGroup

	// Process completed flows (log them)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case flow, ok := <-correlator.CompletedFlows():
				if !ok {
					return
				}
				log.Debug().
					Uint16("flow_label", flow.FlowLabel).
					Int("hops", flow.HopCount).
					Bool("complete", flow.Complete).
					Msg("flow completed")
			}
		}
	}()

	// Main event processing loop
	for {
		select {
		case <-ctx.Done():
			log.Info().Msg("shutting down...")
			flushBatches()
			_ = httpServer.Shutdown(context.Background())
			wg.Wait()

			stats := reader.Stats()
			log.Info().
				Uint64("events_read", stats.EventsRead).
				Uint64("events_dropped", stats.EventsDropped).
				Uint64("decode_errors", stats.DecodeErrors).
				Uint64("rate_limited", limiter.Dropped()).
				Msg("final stats")
			return nil

		case ev, ok := <-events:
			if !ok {
				flushBatches()
				return streamEnded(ctx, *ringPath)
			}

			// Rate limit
			if !limiter.Allow() {
				eventsDropped.Inc()
				continue
			}

			// Count by type
			eventsTotal.WithLabelValues(ev.EventType.String()).Inc()

			// Correlate
			correlator.Add(ev)

			// Batch for publishing to anamnesis topics
			topic := topicForEvent(ev.EventType)
			batches[topic] = append(batches[topic], ev)

			// Also publish as a flow event in the dashboard's shape, on
			// traces.flow (the one flow topic since ADR-147 Phase 10).
			if dashPayload := anamnesisToFlowJSON(ev); dashPayload != nil {
				_ = publisher.PublishRaw(ctx, TopicTracesFlow, dashPayload)
			}

			// Flush if batch full
			for t, b := range batches {
				if len(b) >= *batchSize {
					publishAnamnesis(ctx, publisher, healthSrv, t, b)
					delete(batches, t)
				}
			}

		case <-batchTimer.C:
			flushBatches()
		}
	}
}

// lastFlush bounds the flush of a shutdown, of either mode.
const lastFlush = 5 * time.Second

// flushAnamnesis sends every batch and empties the map. At a shutdown ctx is
// done and nothing sent under it arrives: that flush has a time of its own.
func flushAnamnesis(ctx context.Context, wp *WotanPublisher, healthSrv *transport.HealthServer, batches map[string][]*ebpf.AnamnesisEvent) {
	if ctx.Err() != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), lastFlush)
		defer cancel()
	}
	for topic, evs := range batches {
		publishAnamnesis(ctx, wp, healthSrv, topic, evs)
		delete(batches, topic)
	}
}

// publishAnamnesis sends one batch and tells the health server how it went,
// good or bad: /health used to stay degraded after one failure until restart.
func publishAnamnesis(ctx context.Context, wp *WotanPublisher, healthSrv *transport.HealthServer, topic string, evs []*ebpf.AnamnesisEvent) {
	if len(evs) == 0 {
		return
	}
	err := wp.PublishBatch(ctx, topic, evs)
	if err != nil {
		log.Error().Err(err).Str("topic", topic).Int("count", len(evs)).Msg("publish failed")
	}
	healthSrv.SetGRPCStatus(err == nil)
}

// streamEnded is what a closed event stream means: nothing once ctx has ended,
// a failure before that, so the unit (Restart=on-failure) starts again.
func streamEnded(ctx context.Context, what string) error {
	if ctx.Err() != nil {
		return nil
	}
	return fmt.Errorf("%s: the event stream ended", what)
}

// ── Main ────────────────────────────────────────────────────────────────

// runCollector is the run itself, in the mode the flags chose. It returns when
// ctx ends, or at once with the reason it cannot start; a test swaps it to
// reach the end of main without BPF programs.
var runCollector = func(ctx context.Context, healthSrv *transport.HealthServer, transportCfg transport.Config, wc *wotanClient.Client, authCfg auth.ServiceAuthConfig, ls listeners) error {
	if *unifiedMode {
		return runUnifiedMode(ctx, healthSrv, transportCfg, wc, authCfg, ls)
	}
	return runAnamnesisMode(ctx, healthSrv, transportCfg, wc, authCfg, ls)
}

func main() {
	spec := cmdline.Spec{
		Name:     "trace-collector-go",
		Purpose:  "Collect BPF trace events from the Kingdom's ring buffers and publish them to Wotan.",
		Examples: []string{"trace-collector-go", "trace-collector-go --interface eth0 --wotan-addr localhost:18001"},
	}
	cmdline.Parse(spec)
	if *statsInterval <= 0 {
		cmdline.Fail(spec, "--stats-interval must be positive, not %v", *statsInterval)
	}
	if err := checkLatencySweepInterval(*latencySweepEvery); err != nil {
		cmdline.Fail(spec, "%v", err)
	}
	wotanClient.InitServiceIdentity("trace-collector") // ADR-103 §6: every Wotan call carries trace-collector's service token

	// Configure logging
	logger.MustStart("trace-collector-go")
	if *logJSON {
		zerolog.TimeFieldFormat = zerolog.TimeFormatUnixMs
	} else {
		log.Logger = log.Output(zerolog.ConsoleWriter{Out: os.Stderr, TimeFormat: time.RFC3339})
	}

	// Transport config: defaults → env → flag overrides.
	//
	// "flag overrides" means a flag that was actually passed. Assigning
	// unconditionally let the "localhost:18001" default overwrite
	// WOTAN_GRPC_ADDR from the environment, which is how the comment and the
	// code disagreed.
	transportCfg := transport.DefaultConfig()
	transport.ConfigFromEnv(&transportCfg)
	if transport.FlagWasSet("wotan-addr") {
		transportCfg.WotanGRPCAddr = *wotanAddr
	}
	if transport.FlagWasSet("wotan-http-addr") {
		transportCfg.WotanHTTPAddr = *wotanHTTPAddr
	}

	// Unified health server for transport-aware readiness
	healthSrv := transport.NewHealthServer("trace-collector")

	// The process's one Wotan client (ADR-147 Phase 7): trace publishing,
	// log forwarding, discovery and health reports share it.
	wc, err := transport.NewWotanClient(transportCfg)
	if err != nil {
		log.Warn().Err(err).Msg("Wotan client: traces, log forwarding, discovery and health reports off")
	} else {
		defer func() { _ = wc.Close() }() // process exit: nothing buffered that a close error could lose
	}

	// Log aggregation publisher — forwards structured logs to Wotan
	var logConn transport.Connection
	if *wotanAddr != "" && wc != nil {
		var err error
		if logConn, err = logagg.Connect(context.Background(), wc, transportCfg.WotanHTTPAddr, "trace-collector"); err != nil {
			// best-effort: logs stay local, but say why so a nil here is not silent
			log.Warn().Err(err).Msg("log aggregation: no transport connection; logs not forwarded")
			logConn = nil
		}
	}
	logPublisher := logagg.NewPublisher("trace-collector", logConn)
	// Surface log-forwarding health on /metrics (promhttp default registry).
	prom.MustRegister(logPublisher.Collectors()...)
	log.Logger = log.Logger.Hook(logPublisher)

	// Create context with signal handling
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)

	// The port that actually serves: unified mode serves only --metrics-addr
	// (16671); it used to announce 16670 regardless.
	listenList := *httpAddr
	if *unifiedMode {
		listenList = *metricsAddr
	}
	authCfg := auth.LoadServiceAuthConfig("trace-collector")
	ls, err := openListeners(listenList, authCfg)
	if err != nil {
		log.Fatal().Err(err).Msg("refusing to start")
	}
	ls.stop = cancel

	// Service discovery: announced on Wotan's system.discovery topic (best-effort)
	announceAddr := httputil.ListenAddrs(listenList)[0]
	critalert.Attach(ctx, wc, wotanName) // ADR-147 Phase 8: state on /metrics
	discovery.Start(ctx, wc, "trace-collector", ports.PortOf(announceAddr, ports.TraceCollectorHTTP))
	healthreport.StartService(ctx, wc, "trace-collector", healthreport.HealthURL(announceAddr, ports.PortOf(announceAddr, ports.TraceCollectorHTTP))) // ADR-029: a vote on Akira's ballot

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		sig := <-sigCh
		log.Info().Str("signal", sig.String()).Msg("shutdown signal received")
		cancel(nil)
	}()

	if err := runCollector(ctx, healthSrv, transportCfg, wc, authCfg, ls); err != nil {
		log.Fatal().Err(err).Msg("refusing to start")
	}
	if err := runFailure(ctx); err != nil {
		log.Fatal().Err(err).Msg("stopped by a listener or reader failure")
	}
}
