// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// Package metrics holds Wotan's Prometheus metrics (HTTP requests, messages
// created and deleted, and the rest) and the functions that record them.
package metrics

import (
	"strconv"
	"time"

	"unheaded/pkg/metrics/auto"
	"unheaded/pkg/metrics/prom"
)

// Metrics holds all Prometheus metrics
type Metrics struct {
	// HTTP metrics
	HTTPRequestsTotal   *prom.CounterVec
	HTTPRequestDuration *prom.HistogramVec
	HTTPRequestSize     *prom.HistogramVec
	HTTPResponseSize    *prom.HistogramVec

	// Room metrics
	RoomsTotal        prom.Gauge
	RoomMessagesTotal *prom.CounterVec
	RoomBufferSize    *prom.GaugeVec
	RoomBufferUsage   *prom.GaugeVec
	RoomBufferBytes   *prom.GaugeVec
	RoomBufferWrapped *prom.CounterVec
	// Every room together, against --buffer-bytes-total.
	RoomBuffersFootprint prom.Gauge
	RoomBufferEvicted    prom.Counter
	// The signed topics' part of it, evicted from last.
	RoomBuffersSigned    prom.Gauge
	RoomBufferSignedLost prom.Counter

	// Member metrics
	MembersTotal       *prom.GaugeVec
	MembersPending     prom.Gauge
	MembersApproved    prom.Gauge
	MemberJoinRequests *prom.CounterVec

	// Message metrics
	MessagesCreated     *prom.CounterVec
	MessagesDeleted     *prom.CounterVec
	MessageDeleteFailed *prom.CounterVec

	// gRPC streaming metrics
	StreamsActive      *prom.GaugeVec
	StreamsTotal       *prom.CounterVec
	StreamMessagesSent *prom.CounterVec
	StreamErrors       *prom.CounterVec

	// System metrics
	GoroutinesActive prom.Gauge
	MemoryAllocated  prom.Gauge
}

var defaultMetrics *Metrics

// Initialize creates and registers all Prometheus metrics
func Initialize(namespace string) *Metrics {
	m := &Metrics{
		// HTTP metrics
		HTTPRequestsTotal: auto.NewCounterVec(
			prom.CounterOpts{
				Namespace: namespace,
				Name:      "http_requests_total",
				Help:      "Total number of HTTP requests",
			},
			[]string{"method", "path", "status"},
		),
		HTTPRequestDuration: auto.NewHistogramVec(
			prom.HistogramOpts{
				Namespace: namespace,
				Name:      "http_request_duration_seconds",
				Help:      "HTTP request duration in seconds",
				Buckets:   prom.LatencyBuckets,
			},
			[]string{"method", "path", "status"},
		),
		HTTPRequestSize: auto.NewHistogramVec(
			prom.HistogramOpts{
				Namespace: namespace,
				Name:      "http_request_size_bytes",
				Help:      "HTTP request size in bytes",
				Buckets:   prom.ExponentialBuckets(100, 10, 8),
			},
			[]string{"method", "path"},
		),
		HTTPResponseSize: auto.NewHistogramVec(
			prom.HistogramOpts{
				Namespace: namespace,
				Name:      "http_response_size_bytes",
				Help:      "HTTP response size in bytes",
				Buckets:   prom.ExponentialBuckets(100, 10, 8),
			},
			[]string{"method", "path"},
		),

		// Room metrics
		RoomsTotal: auto.NewGauge(
			prom.GaugeOpts{
				Namespace: namespace,
				Name:      "rooms_total",
				Help:      "Total number of active rooms",
			},
		),
		RoomMessagesTotal: auto.NewCounterVec(
			prom.CounterOpts{
				Namespace: namespace,
				Name:      "room_messages_total",
				Help:      "Total messages in each room",
			},
			[]string{"room_id"},
		),
		RoomBufferSize: auto.NewGaugeVec(
			prom.GaugeOpts{
				Namespace: namespace,
				Name:      "room_buffer_size",
				Help:      "Ring buffer size for each room",
			},
			[]string{"room_id"},
		),
		RoomBufferUsage: auto.NewGaugeVec(
			prom.GaugeOpts{
				Namespace: namespace,
				Name:      "room_buffer_usage",
				Help:      "Current ring buffer usage for each room",
			},
			[]string{"room_id"},
		),
		RoomBufferBytes: auto.NewGaugeVec(
			prom.GaugeOpts{
				Namespace: namespace,
				Name:      "room_buffer_bytes",
				Help:      "Payload bytes held in each room's ring buffer (bounded by --buffer-bytes)",
			},
			[]string{"room_id"},
		),
		RoomBuffersFootprint: auto.NewGauge(
			prom.GaugeOpts{
				Namespace: namespace,
				Name:      "room_buffers_footprint_bytes",
				Help:      "Content plus per-message overhead held by every room together (bounded by --buffer-bytes-total)",
			},
		),
		RoomBufferEvicted: auto.NewCounter(
			prom.CounterOpts{
				Namespace: namespace,
				Name:      "room_buffer_total_evicted_total",
				Help:      "Messages dropped, oldest of the largest rooms first, to keep every room together within --buffer-bytes-total",
			},
		),
		RoomBuffersSigned: auto.NewGauge(
			prom.GaugeOpts{
				Namespace: namespace,
				Name:      "room_buffers_signed_footprint_bytes",
				Help:      "The part of room_buffers_footprint_bytes held by signed topics, which are evicted from last",
			},
		),
		RoomBufferSignedLost: auto.NewCounter(
			prom.CounterOpts{
				Namespace: namespace,
				Name:      "room_buffer_signed_evicted_total",
				Help:      "Messages dropped from signed topics because those alone were over --buffer-bytes-total (also counted in room_buffer_total_evicted_total)",
			},
		),
		RoomBufferWrapped: auto.NewCounterVec(
			prom.CounterOpts{
				Namespace: namespace,
				Name:      "room_buffer_wrapped_total",
				Help:      "Number of times ring buffer wrapped for each room",
			},
			[]string{"room_id"},
		),

		// Member metrics
		MembersTotal: auto.NewGaugeVec(
			prom.GaugeOpts{
				Namespace: namespace,
				Name:      "members_total",
				Help:      "Total members by status",
			},
			[]string{"status"},
		),
		MembersPending: auto.NewGauge(
			prom.GaugeOpts{
				Namespace: namespace,
				Name:      "members_pending",
				Help:      "Number of pending member requests",
			},
		),
		MembersApproved: auto.NewGauge(
			prom.GaugeOpts{
				Namespace: namespace,
				Name:      "members_approved",
				Help:      "Number of approved members",
			},
		),
		MemberJoinRequests: auto.NewCounterVec(
			prom.CounterOpts{
				Namespace: namespace,
				Name:      "member_join_requests_total",
				Help:      "Total member join requests",
			},
			[]string{"room_id", "result"},
		),

		// Message metrics
		MessagesCreated: auto.NewCounterVec(
			prom.CounterOpts{
				Namespace: namespace,
				Name:      "messages_created_total",
				Help:      "Total messages created",
			},
			[]string{"room_id"},
		),
		MessagesDeleted: auto.NewCounterVec(
			prom.CounterOpts{
				Namespace: namespace,
				Name:      "messages_deleted_total",
				Help:      "Total messages deleted",
			},
			[]string{"room_id"},
		),
		MessageDeleteFailed: auto.NewCounterVec(
			prom.CounterOpts{
				Namespace: namespace,
				Name:      "messages_delete_failed_total",
				Help:      "Total failed message deletion attempts",
			},
			[]string{"room_id", "reason"},
		),

		// gRPC streaming metrics
		StreamsActive: auto.NewGaugeVec(
			prom.GaugeOpts{
				Namespace: namespace,
				Name:      "streams_active",
				Help:      "Number of active gRPC streams",
			},
			[]string{"room_id"},
		),
		StreamsTotal: auto.NewCounterVec(
			prom.CounterOpts{
				Namespace: namespace,
				Name:      "streams_total",
				Help:      "Total gRPC streams created",
			},
			[]string{"room_id"},
		),
		StreamMessagesSent: auto.NewCounterVec(
			prom.CounterOpts{
				Namespace: namespace,
				Name:      "stream_messages_sent_total",
				Help:      "Total messages sent via streams",
			},
			[]string{"room_id", "event_type"},
		),
		StreamErrors: auto.NewCounterVec(
			prom.CounterOpts{
				Namespace: namespace,
				Name:      "stream_errors_total",
				Help:      "Total stream errors",
			},
			[]string{"room_id", "error_type"},
		),

		// System metrics
		GoroutinesActive: auto.NewGauge(
			prom.GaugeOpts{
				Namespace: namespace,
				Name:      "goroutines_active",
				Help:      "Number of active goroutines",
			},
		),
		MemoryAllocated: auto.NewGauge(
			prom.GaugeOpts{
				Namespace: namespace,
				Name:      "memory_allocated_bytes",
				Help:      "Memory allocated in bytes",
			},
		),
	}

	defaultMetrics = m
	initPackageVars(m)
	return m
}

// Get returns the default metrics instance
func Get() *Metrics {
	return defaultMetrics
}

// RecordHTTPRequest records HTTP request metrics
func (m *Metrics) RecordHTTPRequest(method, path string, statusCode int, duration time.Duration) {
	status := prom.Labels{
		"method": method,
		"path":   path,
		// The class digit as text. string(rune(code/100)) was U+0002, not "2".
		"status": strconv.Itoa(statusCode/100) + "xx",
	}
	m.HTTPRequestsTotal.With(status).Inc()
	m.HTTPRequestDuration.With(status).Observe(duration.Seconds())
}

// RecordMessageCreated records message creation
func (m *Metrics) RecordMessageCreated(roomID string, overwritten bool) {
	m.MessagesCreated.WithLabelValues(roomID).Inc()
	if overwritten {
		m.RoomBufferWrapped.WithLabelValues(roomID).Inc()
	}
}

// RecordMessageDeleted records message deletion
func (m *Metrics) RecordMessageDeleted(roomID string, success bool, reason string) {
	if success {
		m.MessagesDeleted.WithLabelValues(roomID).Inc()
	} else {
		m.MessageDeleteFailed.WithLabelValues(roomID, reason).Inc()
	}
}

// UpdateRoomBufferMetrics updates room buffer usage metrics
func (m *Metrics) UpdateRoomBufferMetrics(roomID string, size, usage, bytes int) {
	m.RoomBufferSize.WithLabelValues(roomID).Set(float64(size))
	m.RoomBufferUsage.WithLabelValues(roomID).Set(float64(usage))
	m.RoomBufferBytes.WithLabelValues(roomID).Set(float64(bytes))
}

// RecordStreamCreated records stream creation
func (m *Metrics) RecordStreamCreated(roomID string) {
	m.StreamsActive.WithLabelValues(roomID).Inc()
	m.StreamsTotal.WithLabelValues(roomID).Inc()
}

// RecordStreamClosed records stream closure
func (m *Metrics) RecordStreamClosed(roomID string) {
	m.StreamsActive.WithLabelValues(roomID).Dec()
}

// RecordStreamMessage records message sent via stream
func (m *Metrics) RecordStreamMessage(roomID, eventType string) {
	m.StreamMessagesSent.WithLabelValues(roomID, eventType).Inc()
}

// RecordStreamError records stream error
func (m *Metrics) RecordStreamError(roomID, errorType string) {
	m.StreamErrors.WithLabelValues(roomID, errorType).Inc()
}

// Package-level metric accessors for convenience
var (
	// HTTP metrics
	HTTPRequestsTotal   *prom.CounterVec
	HTTPRequestDuration *prom.HistogramVec
	HTTPRequestSize     *prom.HistogramVec
	HTTPResponseSize    *prom.HistogramVec

	// Room metrics
	RoomsTotal        prom.Gauge
	RoomMessagesTotal *prom.CounterVec
	RoomBufferSize    *prom.GaugeVec
	RoomBufferUsage   *prom.GaugeVec
	RoomBufferWrapped *prom.CounterVec

	// Member metrics
	MembersTotal       *prom.GaugeVec
	MembersPending     prom.Gauge
	MembersApproved    prom.Gauge
	MemberJoinRequests *prom.CounterVec

	// Message metrics
	MessagesCreated     *prom.CounterVec
	MessagesDeleted     *prom.CounterVec
	MessageDeleteFailed *prom.CounterVec

	// gRPC streaming metrics
	StreamsActive      *prom.GaugeVec
	StreamsTotal       *prom.CounterVec
	StreamMessagesSent *prom.CounterVec
	StreamErrors       *prom.CounterVec

	// System metrics
	GoroutinesActive prom.Gauge
	MemoryAllocated  prom.Gauge
)

// initPackageVars initializes package-level variables
func initPackageVars(m *Metrics) {
	HTTPRequestsTotal = m.HTTPRequestsTotal
	HTTPRequestDuration = m.HTTPRequestDuration
	HTTPRequestSize = m.HTTPRequestSize
	HTTPResponseSize = m.HTTPResponseSize

	RoomsTotal = m.RoomsTotal
	RoomMessagesTotal = m.RoomMessagesTotal
	RoomBufferSize = m.RoomBufferSize
	RoomBufferUsage = m.RoomBufferUsage
	RoomBufferWrapped = m.RoomBufferWrapped

	MembersTotal = m.MembersTotal
	MembersPending = m.MembersPending
	MembersApproved = m.MembersApproved
	MemberJoinRequests = m.MemberJoinRequests

	MessagesCreated = m.MessagesCreated
	MessagesDeleted = m.MessagesDeleted
	MessageDeleteFailed = m.MessageDeleteFailed

	StreamsActive = m.StreamsActive
	StreamsTotal = m.StreamsTotal
	StreamMessagesSent = m.StreamMessagesSent
	StreamErrors = m.StreamErrors

	GoroutinesActive = m.GoroutinesActive
	MemoryAllocated = m.MemoryAllocated
}
