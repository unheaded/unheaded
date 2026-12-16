// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build linux

// latency_events.go — latency by operation, from the LATENCY_EVENTS ring.
//
// The probe sends one event for every measured call and says which operation
// it was (ADR-162). Nobody read the ring: every latency on the dashboard came
// from LATENCY_MAP, whose key holds no operation, and was called tcp_send.
//
// Events are added up in this process and published once a window, with how
// many calls took about how long, so a busy host costs a few messages and the
// dashboard's percentiles are still those of every call. Past a number of
// events a second of one operation, the rest of that second is counted and not
// added up.

package main

import (
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/bits"
	"os"
	"slices"
	"strconv"
	"time"
	"unsafe"

	"github.com/cilium/ebpf/ringbuf"
	"github.com/rs/zerolog/log"

	"unheaded/pkg/metrics/auto"
	"unheaded/pkg/metrics/prom"
	"unheaded/pkg/protocol/bpfschema"
)

const (
	latencyEventSize = bpfschema.LatencyEventSize

	// latencyWindow is how often what was added up is published, as often as
	// LATENCY_MAP was swept. A window lasts longer while the one before it is
	// still on its way out.
	latencyWindow = 2 * time.Second

	// maxLatencyHold is the longest a window goes on: what is older would be
	// shown as of now. Its calls are then counted as dropped.
	maxLatencyHold = 30 * time.Second

	// maxLatencyGroups and maxLatencyBuckets bound a window's memory: one
	// group an (operation, process, trace), and in it a bucket for each
	// length of time that was seen.
	maxLatencyGroups  = 8192
	maxLatencyBuckets = 65536

	// envLatencyEventsPerSec is the cap's key (ADR-162 L3). Each operation has
	// the whole of it: a flood of sends must not hide the one slow connect.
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
		Help: "Latency measurements read and not used: past TRACE_LATENCY_EVENTS_PER_SEC of one operation, or past what one window holds. What the probe itself could not put on the ring is trace_collector_latency_probe_events_total{stat=\"events_dropped\"}",
	}, []string{"operation"})

	latencyEventsRefused = auto.NewCounterVec(prom.CounterOpts{
		Name: "unheaded_latency_events_refused_total",
		Help: "Records on the ring that are no latency event: size (not zero means the probe object and the collector are from different builds) or operation",
	}, []string{"reason"})

	latencyMeasured = auto.NewGaugeVec(prom.GaugeOpts{
		Name: "unheaded_latency_operation_measured",
		Help: "1 while the probe measures this operation on this host, 0 when it cannot: its programs are not in the object or not attached, or (tcp_accept) the kernel is older than 6.10",
	}, []string{"operation"})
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

var errLatencyEventSize = errors.New("not the size of a latency event")

// decodeLatencyEvent reads a record of the ring, of exactly its size. The
// time in it is the kernel's clock since boot; the window stamps its own.
func decodeLatencyEvent(b []byte) (e bpfschema.LatencyEvent, err error) {
	if len(b) != latencyEventSize {
		return e, fmt.Errorf("%w: %d bytes, want %d", errLatencyEventSize, len(b), latencyEventSize)
	}
	e.TimestampNs = binary.NativeEndian.Uint64(b[unsafe.Offsetof(e.TimestampNs):])
	e.TraceID[0] = binary.NativeEndian.Uint64(b[unsafe.Offsetof(e.TraceID):])
	e.TraceID[1] = binary.NativeEndian.Uint64(b[unsafe.Offsetof(e.TraceID)+8:])
	e.PID = binary.NativeEndian.Uint32(b[unsafe.Offsetof(e.PID):])
	e.TID = binary.NativeEndian.Uint32(b[unsafe.Offsetof(e.TID):])
	e.LatencyNs = binary.NativeEndian.Uint64(b[unsafe.Offsetof(e.LatencyNs):])
	e.Operation = b[latencyOperationAt]
	return e, nil
}

const latencyOperationAt = unsafe.Offsetof(bpfschema.LatencyEvent{}.Operation)

// latencyBucket is the length of time a latency is counted under: the middle
// of an eighth of its power of two, at most 1/16 from it, and itself below 16.
// The dashboard needs no table: what it gets is a time and how often.
func latencyBucket(ns uint64) uint64 {
	if ns < 16 {
		return ns
	}
	width := uint64(1) << (bits.Len64(ns) - 4)
	return ns&^(width-1) | width>>1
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
	buckets              map[uint64]uint64 // latencyBucket to how many
}

// latencyWindowed is one window, on its way out.
type latencyWindowed struct {
	at     time.Time
	groups map[latencyGroup]*latencySum
}

// latencyRing is what the collector uses of a ringbuf.Reader.
type latencyRing interface {
	ReadInto(*ringbuf.Record) error
	SetDeadline(time.Time)
}

// latencyCollector adds events up and publishes them. Reading and publishing
// are two goroutines: a publish waits for Wotan, and the ring fills in a few
// milliseconds.
type latencyCollector struct {
	publish func([]byte)
	perSec  int
	now     func() time.Time

	groups  map[latencyGroup]*latencySum
	buckets int       // in all groups
	began   time.Time // the window
	second  int64     // the second being counted, and how many of each it had
	taken   [len(latencyOperations)]int

	// What happened since count was last called. A metric by its label costs
	// more than everything else done with an event.
	read, dropped  [len(latencyOperations)]uint64
	badSize, badOp uint64
}

func newLatencyCollector(perSec int, publish func([]byte)) *latencyCollector {
	return &latencyCollector{publish: publish, perSec: perSec, now: time.Now, groups: map[latencyGroup]*latencySum{}}
}

// add takes one record of the ring. Past the cap it costs a look at the size
// and one byte.
func (c *latencyCollector) add(raw []byte, now time.Time) {
	if len(raw) != latencyEventSize {
		c.badSize++
		return
	}
	op := raw[latencyOperationAt]
	if int(op) >= len(latencyOperations) {
		c.badOp++ // never a name of our own for it
		return
	}
	c.read[op]++
	if s := now.Unix(); s != c.second {
		c.second, c.taken = s, [len(latencyOperations)]int{}
	}
	if c.taken[op] >= c.perSec {
		c.dropped[op]++
		return
	}
	c.taken[op]++
	e, err := decodeLatencyEvent(raw)
	if err != nil {
		c.badSize++
		return
	}
	g := latencyGroup{operation: op, pid: e.PID, traceHigh: e.TraceID[0], traceLow: e.TraceID[1]}
	sum, bucket := c.groups[g], latencyBucket(e.LatencyNs)
	if sum == nil {
		if len(c.groups) >= maxLatencyGroups || c.buckets >= maxLatencyBuckets {
			c.dropped[op]++
			return
		}
		sum = &latencySum{lowest: e.LatencyNs, buckets: map[uint64]uint64{}}
		c.groups[g] = sum
	}
	if _, ok := sum.buckets[bucket]; !ok {
		if c.buckets >= maxLatencyBuckets {
			c.dropped[op]++
			return
		}
		c.buckets++
	}
	sum.buckets[bucket]++
	sum.tid, sum.latest = e.TID, e.LatencyNs
	sum.lowest, sum.most = min(sum.lowest, e.LatencyNs), max(sum.most, e.LatencyNs)
	sum.samples++
}

// count moves what happened to the metrics.
func (c *latencyCollector) count() {
	for op, name := range latencyOperations {
		latencyEventsRead.WithLabelValues(name).Add(float64(c.read[op]))
		latencyEventsDropped.WithLabelValues(name).Add(float64(c.dropped[op]))
	}
	latencyEventsRefused.WithLabelValues("size").Add(float64(c.badSize))
	latencyEventsRefused.WithLabelValues("operation").Add(float64(c.badOp))
	c.read, c.dropped, c.badSize, c.badOp = [len(latencyOperations)]uint64{}, [len(latencyOperations)]uint64{}, 0, 0
}

// take ends the window and begins another.
func (c *latencyCollector) take(now time.Time) latencyWindowed {
	w := latencyWindowed{at: now, groups: c.groups}
	c.groups, c.buckets, c.began = map[latencyGroup]*latencySum{}, 0, now
	return w
}

// emit publishes a window, one message a group, as the dashboard's
// LatencyEvent: how many calls took how long, and the latest, the lowest and
// the most beside it, stamped with the window's wall-clock time.
func (c *latencyCollector) emit(w latencyWindowed) {
	for g, s := range w.groups {
		buckets := make([][2]uint64, 0, len(s.buckets))
		for ns, n := range s.buckets {
			buckets = append(buckets, [2]uint64{ns, n})
		}
		slices.SortFunc(buckets, func(a, b [2]uint64) int { return cmp.Compare(a[0], b[0]) })
		b, err := json.Marshal(map[string]any{
			"timestamp_ns": w.at.UnixNano(),
			"operation":    latencyOperations[g.operation],
			"latency_ns":   s.latest,
			"min_rtt_ns":   s.lowest,
			"max_rtt_ns":   s.most,
			"samples":      s.samples,
			"buckets":      buckets,
			"pid":          g.pid,
			"tid":          s.tid,
			"trace_id":     map[string]uint64{"high": g.traceHigh, "low": g.traceLow},
		})
		if err != nil {
			continue
		}
		c.publish(b)
	}
}

// run reads the ring until it is closed or ctx is done. The ring is read as
// fast as it fills, over the cap too: what stays on it makes the probe drop,
// and which operation that was nobody knows.
func (c *latencyCollector) run(ctx context.Context, ring latencyRing) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	out := make(chan latencyWindowed)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case w := <-out:
				c.emit(w)
			}
		}
	}()
	var rec ringbuf.Record
	c.began = c.now()
	next := c.began.Add(latencyWindow)
	for ctx.Err() == nil {
		now := c.now()
		if !now.Before(next) {
			select {
			case out <- latencyWindowed{at: now, groups: c.groups}:
				c.take(now)
			default: // the last one is not out yet: this one goes on
				if now.Sub(c.began) >= maxLatencyHold {
					for g, s := range c.take(now).groups {
						c.dropped[g.operation] += s.samples
					}
				}
			}
			c.count()
			next = now.Add(latencyWindow)
		}
		ring.SetDeadline(next)
		switch err := ring.ReadInto(&rec); {
		case err == nil:
			c.add(rec.RawSample, now)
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

// readLatencyEvents reads the loaded probe's ring in the background until ctx
// is done, and says on /metrics which operations it measures. A nil kl is a
// probe that is switched off or was refused: it measures none.
func readLatencyEvents(ctx context.Context, kl *LatencyKprobeLoader, perSec int, publish func([]byte)) error {
	for _, name := range latencyOperations {
		latencyMeasured.WithLabelValues(name).Set(0)
	}
	if kl == nil {
		return errors.New("latency-probe is not loaded")
	}
	em := kl.EventsMap()
	if em == nil {
		return errors.New("the latency-probe object has no LATENCY_EVENTS ring")
	}
	ring, err := ringbuf.NewReader(em)
	if err != nil {
		return fmt.Errorf("read the LATENCY_EVENTS ring: %w", err)
	}
	for op, name := range latencyOperations {
		if kl.measures(op) {
			latencyMeasured.WithLabelValues(name).Set(1)
		}
	}
	go func() {
		defer func() { _ = ring.Close() }()
		newLatencyCollector(perSec, publish).run(ctx, ring)
	}()
	return nil
}
