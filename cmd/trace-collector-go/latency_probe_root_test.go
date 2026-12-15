// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build linux

package main

import (
	"errors"
	"io"
	"net"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/cilium/ebpf/ringbuf"
)

// The probe in the kernel, on this process's own connections: each operation
// measured under its own name, an accept that does not block among them, and
// one that blocks not measured. Needs root, a built object, and attaches
// kprobes for as long as it runs:
//
//	go test -c -o /tmp/tc.test ./cmd/trace-collector-go &&
//	sudo LATENCY_PROBE_OBJ=<latency-probe> /tmp/tc.test -test.run TestLatencyProbeMeasures -test.v
func TestLatencyProbeMeasures(t *testing.T) {
	obj := os.Getenv("LATENCY_PROBE_OBJ")
	if os.Geteuid() != 0 || obj == "" {
		t.Skip("needs root and LATENCY_PROBE_OBJ")
	}
	kl, _, err := LoadLatencyKprobes(obj, true)
	if err != nil {
		t.Fatal(err)
	}
	defer kl.Close()
	if len(kl.links) != len(kprobeAttachments) {
		t.Fatalf("%d of %d programs attached", len(kl.links), len(kprobeAttachments))
	}
	ring, err := ringbuf.NewReader(kl.EventsMap())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ring.Close() }()
	pid := uint32(os.Getpid())
	stats := ebpfLatencyStats{m: kl.StatsMap()}

	// mine drains the ring and returns this process's events, by operation.
	mine := func() map[string][]time.Duration {
		out := map[string][]time.Duration{}
		ring.SetDeadline(time.Now().Add(300 * time.Millisecond))
		for {
			rec, err := ring.Read()
			if errors.Is(err, os.ErrDeadlineExceeded) {
				return out
			}
			if err != nil {
				t.Fatal(err)
			}
			e, err := decodeLatencyEvent(rec.RawSample)
			if err != nil {
				t.Fatalf("the probe's own event: %v", err)
			}
			if e.PID == pid {
				name := latencyOperations[e.Operation]
				out[name] = append(out[name], time.Duration(e.LatencyNS))
			}
		}
	}
	mine()

	// Go's listener does not block: the runtime waits for it elsewhere.
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	const n = 20
	done := make(chan error, 1)
	go func() {
		for range n {
			c, err := ln.Accept()
			if err != nil {
				done <- err
				return
			}
			// Not io.Copy: between two sockets that is splice, no tcp_recvmsg.
			b := make([]byte, 4)
			_, _ = io.ReadFull(c, b)
			_, _ = c.Write(b)
			_ = c.Close()
		}
		done <- nil
	}()
	for range n {
		c, err := net.Dial("tcp4", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(c, "ping"); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(c, make([]byte, 4)); err != nil {
			t.Fatal(err)
		}
		_ = c.Close()
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got := mine()
	for op, least := range map[string]int{"tcp_accept": n, "tcp_connect": n, "tcp_send": 2 * n, "tcp_recv": 2 * n} {
		if len(got[op]) < least {
			t.Errorf("%s: %d events for %d calls", op, len(got[op]), least)
		}
		for _, d := range got[op] {
			if d <= 0 || d > time.Second {
				t.Errorf("%s took %s", op, d)
			}
		}
		if len(got[op]) > 0 {
			t.Logf("%-11s %3d events, the first %s", op, len(got[op]), got[op][0])
		}
	}
	if len(got["tcp_accept"]) != n {
		t.Errorf("%d accepts measured for %d connections: a call that took none was counted", len(got["tcp_accept"]), n)
	}

	// A blocking accept: half a second of waiting is no latency.
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Close(fd) }()
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Listen(fd, 1); err != nil {
		t.Fatal(err)
	}
	sa, err := syscall.Getsockname(fd)
	if err != nil {
		t.Fatal(err)
	}
	skipped, _, err := stats.stat(12)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		c, _, err := syscall.Accept(fd)
		if err == nil {
			_ = syscall.Close(c)
		}
		done <- err
	}()
	time.Sleep(500 * time.Millisecond)
	c, err := net.DialTCP("tcp4", nil, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: sa.(*syscall.SockaddrInet4).Port})
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := mine(); len(got["tcp_accept"]) != 0 {
		t.Errorf("a blocking accept was measured: %v", got["tcp_accept"])
	}
	if now, _, err := stats.stat(12); err != nil || now <= skipped {
		t.Errorf("accept_skipped %d -> %d, %v", skipped, now, err)
	}
}
