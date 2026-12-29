// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package auth

import (
	"io"
	"path/filepath"
	"testing"
)

// What one audit line costs. Every authenticated request of every service
// pays for one, so these stay in the tree:
//
//	go test -run '^$' -bench 'BenchmarkAuditLog' -benchmem ./pkg/auth/
//
// The event is what an accepted service token leaves; the timestamp is the
// logger's own, as in a service.
var benchAuditEvent = AuditEvent{
	EventType: AuditAuthenticated,
	Result:    resultAllowed,
	Subject:   "dashboard-backend",
	Endpoint:  "/api/v1/topics/system.health.reports/messages",
	Method:    "POST",
	IP:        "10.10.10.20",
	Client:    "10.10.10.20",
	Via:       "direct",
}

// benchAuditFile is a logger on a rotating file small enough that a long
// run stays a few MiB on the temp filesystem; it rotates as a real one does.
func benchAuditFile(b *testing.B) *AuditLogger {
	b.Helper()
	f, err := openRotatingFile(filepath.Join(b.TempDir(), "audit.log"), 4<<20, 2)
	if err != nil {
		b.Fatal(err)
	}
	l := NewAuditLogger(f, "bench")
	b.Cleanup(func() { _ = l.Close() })
	return l
}

// BenchmarkAuditLogDiscard is the line before the write: stamp, encode, lock.
func BenchmarkAuditLogDiscard(b *testing.B) {
	l := NewAuditLogger(io.Discard, "bench")
	b.ReportAllocs()
	for b.Loop() {
		l.Log(benchAuditEvent)
	}
}

// BenchmarkAuditLogFile is the whole line, one write to the file each.
func BenchmarkAuditLogFile(b *testing.B) {
	l := benchAuditFile(b)
	b.ReportAllocs()
	for b.Loop() {
		l.Log(benchAuditEvent)
	}
}

// BenchmarkAuditLogParallel is the same from every thread at once, as a
// service under load logs.
func BenchmarkAuditLogParallel(b *testing.B) {
	l := benchAuditFile(b)
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			l.Log(benchAuditEvent)
		}
	})
}
