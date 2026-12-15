// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build linux

// latency_events.go — latency by operation, from the LATENCY_EVENTS ring.
//
// The probe sends one event for every measured call and says which operation
// it was (ADR-162). Nobody read the ring: every latency on the dashboard came
// from LATENCY_MAP, whose key holds no operation, and was called tcp_send.
//
// Events are added up in this process and published once a window, so a busy
// host costs a few messages and not thousands. Past a number of events a
// second the rest of that second is counted and not added up.

package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/cilium/ebpf/ringbuf"
	"github.com/rs/zerolog/log"

	"unheaded/pkg/metrics/auto"
	"unheaded/pkg/metrics/prom"
)

const (
	// latencyEventSize is ebpf/common's LatencyEvent.
	latencyEventSize = 48

	// latencyWindow is how often what was added up is published, as often as
	// LATENCY_MAP was swept.
	latencyWindow = 2 * time.Second

	// maxLatencyGroups bounds a window's memory: one group a (operation,
	// process, trace).
	maxLatencyGroups = 8192

	// envLatencyEventsPerSec is the cap's key (ADR-162 L3).
	envLatencyEventsPerSec     = "TRACE_LATENCY_EVENTS_PER_SEC"
	defaultLatencyEventsPerSec = 10000
)

// latencyOperations are ebpf/common's LatencyOperation, by its number.
var latencyOperations = [...]string{"tcp_send", "tcp_recv", "tcp_connect", "tcp_accept"}

var (
	latencyEventsRead = auto.NewCounterVec(prom.CounterOpts{
		Name: "unheaded_latency_events_read_total",
		Help: "Latency measurements read from the probe's ring, by operation",
	}, []string{"operation"})

	latencyEventsDropped = auto.NewCounterVec(prom.CounterOpts{
		Name: "unheaded_latency_events_dropped_total",
		Help: "Latency measurements read and not used: past TRACE_LATENCY_EVENTS_PER_SEC, or past the groups one window holds. What the probe itself could not put on the ring is trace_collector_latency_probe_events_total{stat=\"events_dropped\"}",
	}, []string{"operation"})

	latencyEventsRefused = auto.NewCounterVec(prom.CounterOpts{
		Name: "unheaded_latency_events_refused_total",
		Help: "Records on the ring that are no latency event: size (not zero means the probe object and the collector are from different builds) or operation",
	}, []string{"reason"})
)

// latencyEventsPerSecFromEnv reads the cap. A value that is no number, or out
// of its range, stops the start.
func latencyEventsPerSecFromEnv() (int, error) {
	v := os.Getenv(envLatencyEventsPerSec)
	if v == "" {
		return defaultLatencyEventsPerSec, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > 10_000_000 {
		return 0, fmt.Errorf("%s=%q: want a number from 1 to 10000000", envLatencyEventsPerSec, v)
	}
	return n, nil
}

// latencyEvent is one measured call.
type latencyEvent struct {
	TraceHigh, TraceLow uint64
	PID, TID            uint32
	LatencyNS           uint64
	Operation           uint8
}

var errLatencyEventSize = errors.New("not the size of a latency event")

// decodeLatencyEvent reads a record of the ring, of exactly its size. The
// time in it is the kernel's clock since boot; the window stamps its own.
func decodeLatencyEvent(b []byte) (latencyEvent, error) {
	if len(b) != latencyEventSize {
		return latencyEvent{}, fmt.Errorf("%w: %d bytes, want %d", errLatencyEventSize, len(b), latencyEventSize)
	}
	return latencyEvent{
		TraceHigh: binary.NativeEndian.Uint64(b[8:16]),
		TraceLow:  binary.NativeEndian.Uint64(b[16:24]),
		PID:       binary.NativeEndian.Uint32(b[24:28]),
		TID:       binary.NativeEndian.Uint32(b[28:32]),
		LatencyNS: binary.NativeEndian.Uint64(b[32:40]),
		Operation: b[40],
	}, nil
}

type latencyGroup struct {
	operation           uint8
	pid                 uint32
	traceHigh, traceLow uint64
}

type latencySum struct {
	tid                  uint32
	latest, lowest, most uint64
	samples              uint64
}

// latencyRing is what the collector uses of a ringbuf.Reader.
type latencyRing interface {
	ReadInto(*ringbuf.Record) error
	SetDeadline(time.Time)
}

// latencyCollector adds events up and publishes them. It is used from one
// goroutine.
type latencyCollector struct {
	publish func([]byte)
	perSec  int
	now     func() time.Time

	groups map[latencyGroup]*latencySum
	second int64 // the second being counted, and how many it had
	taken  int
}

func newLatencyCollector(perSec int, publish func([]byte)) *latencyCollector {
	return &latencyCollector{publish: publish, perSec: perSec, now: time.Now, groups: map[latencyGroup]*latencySum{}}
}

// add takes one record of the ring.
func (c *latencyCollector) add(raw []byte) {
	e, err := decodeLatencyEvent(raw)
	if err != nil {
		latencyEventsRefused.WithLabelValues("size").Inc()
		return
	}
	if int(e.Operation) >= len(latencyOperations) {
		// Never a name of our own for it.
		latencyEventsRefused.WithLabelValues("operation").Inc()
		return
	}
	name := latencyOperations[e.Operation]
	latencyEventsRead.WithLabelValues(name).Inc()
	if s := c.now().Unix(); s != c.second {
		c.second, c.taken = s, 0
	}
	if c.taken >= c.perSec {
		latencyEventsDropped.WithLabelValues(name).Inc()
		return
	}
	c.taken++
	g := latencyGroup{operation: e.Operation, pid: e.PID, traceHigh: e.TraceHigh, traceLow: e.TraceLow}
	sum := c.groups[g]
	if sum == nil {
		if len(c.groups) >= maxLatencyGroups {
			latencyEventsDropped.WithLabelValues(name).Inc()
			return
		}
		sum = &latencySum{lowest: e.LatencyNS}
		c.groups[g] = sum
	}
	sum.tid, sum.latest = e.TID, e.LatencyNS
	sum.lowest, sum.most = min(sum.lowest, e.LatencyNS), max(sum.most, e.LatencyNS)
	sum.samples++
}

// flush publishes the window, one message a group, as the dashboard's
// LatencyEvent: its latest sample, and the lowest, the most and the number of
// them beside it, stamped with wall-clock time.
func (c *latencyCollector) flush() {
	at := c.now().UnixNano()
	for g, s := range c.groups {
		b, err := json.Marshal(map[string]any{
			"timestamp_ns": at,
			"operation":    latencyOperations[g.operation],
			"latency_ns":   s.latest,
			"min_rtt_ns":   s.lowest,
			"max_rtt_ns":   s.most,
			"samples":      s.samples,
			"pid":          g.pid,
			"tid":          s.tid,
			"trace_id":     map[string]uint64{"high": g.traceHigh, "low": g.traceLow},
		})
		if err != nil {
			continue
		}
		c.publish(b)
	}
	clear(c.groups)
}

// run reads the ring until it is closed or ctx is done. The ring is read as
// fast as it fills, over the cap too: what stays on it makes the probe drop.
func (c *latencyCollector) run(ctx context.Context, ring latencyRing) {
	var rec ringbuf.Record
	next := time.Now().Add(latencyWindow)
	for ctx.Err() == nil {
		if !time.Now().Before(next) {
			c.flush()
			next = time.Now().Add(latencyWindow)
		}
		ring.SetDeadline(next)
		switch err := ring.ReadInto(&rec); {
		case err == nil:
			c.add(rec.RawSample)
		case errors.Is(err, os.ErrDeadlineExceeded):
		case errors.Is(err, ringbuf.ErrClosed):
			return
		default:
			log.Warn().Err(err).Msg("latency events: read failed")
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
		}
	}
}
