// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"io"
	"os"
	"sync"
	"testing"
)

// testLog is where the process's log goes for the whole test run. A test that
// reads the log turns it to a buffer and never replaces log.Logger itself:
// a server's readiness check goes on in the background and logs too.
var testLog = switchWriter{to: os.Stderr}

type switchWriter struct {
	mu sync.Mutex
	to io.Writer
}

func (s *switchWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.to.Write(p)
}

func (s *switchWriter) turn(to io.Writer) (before io.Writer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	before, s.to = s.to, to
	return before
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (l *lockedBuffer) Reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.b.Reset()
}

// captureLog sends the log to a buffer until the test ends.
func captureLog(t *testing.T) *lockedBuffer {
	t.Helper()
	buf := &lockedBuffer{}
	before := testLog.turn(buf)
	t.Cleanup(func() { testLog.turn(before) })
	return buf
}
