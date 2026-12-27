// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package auth

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// A line that a full disk cut in half does not take the next one with it. The
// disk is this process's file size limit, so the test runs alone.
func TestAHalfLineSpoilsNoOther(t *testing.T) {
	forgetShared()
	path := filepath.Join(t.TempDir(), "audit.log")
	l, err := NewFileAuditLogger(path, "svc")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	l.Log(AuditEvent{EventType: "one", Result: "denied"})
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	var old syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &old); err != nil {
		t.Fatal(err)
	}
	full := old
	full.Cur = uint64(st.Size()) + 20
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &full); err != nil {
		t.Skipf("no file size limit here: %v", err)
	}
	failures := auditWriteFailures.Value()
	l.Log(AuditEvent{EventType: "two", Result: "denied"})
	l.Log(AuditEvent{EventType: "three", Result: "denied"})
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &old); err != nil {
		t.Fatal(err)
	}
	if auditWriteFailures.Value() != failures+2 {
		t.Fatalf("%v lines counted lost, want 2", auditWriteFailures.Value()-failures)
	}
	l.Log(AuditEvent{EventType: "four", Result: "denied"})
	l.Log(AuditEvent{EventType: "five", Result: "denied"})
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var read []string
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		var e AuditEvent
		if json.Unmarshal([]byte(line), &e) == nil {
			read = append(read, e.EventType)
		}
	}
	if got := strings.Join(read, " "); got != "one four five" {
		t.Fatalf("read back %q of %q", got, raw)
	}
}
