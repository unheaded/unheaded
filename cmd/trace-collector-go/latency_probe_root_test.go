// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build linux

package main

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/cilium/ebpf/ringbuf"
)

func loadLatencyProbe(t *testing.T) *LatencyKprobeLoader {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("needs root (CAP_BPF)")
	}
	obj := os.Getenv("LATENCY_PROBE_OBJ")
	if obj == "" {
		t.Skip("latency-probe not built: LATENCY_PROBE_OBJ is unset")
	}
	kl, _, err := LoadLatencyKprobes(obj, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(kl.Close)
	if len(kl.links) != len(kprobeAttachments) {
		t.Fatalf("%d of %d programs attached", len(kl.links), len(kprobeAttachments))
	}
	return kl
}

// What main starts: from the kernel's ring to a published message, for an
// operation each.
func TestLatencyProbeReachesThePublisher(t *testing.T) {
	kl := loadLatencyProbe(t)
	got := make(chan publishedLatency, 1024)
	if err := readLatencyEvents(t.Context(), kl, 10000, func(b []byte) {
		var p publishedLatency
		if err := json.Unmarshal(b, &p); err != nil {
			t.Error(err)
		}
		if p.PID == uint32(os.Getpid()) {
			got <- p
		}
	}); err != nil {
		t.Fatal(err)
	}
	for _, name := range latencyOperations {
		if v := latencyMeasured.WithLabelValues(name).Value(); v != 1 {
			t.Errorf("%s measured: %v", name, v)
		}
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		if c, err := ln.Accept(); err == nil {
			_, _ = c.Write([]byte("ping"))
			_ = c.Close()
		}
	}()
	c, err := net.Dial("tcp4", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadFull(c, make([]byte, 4))
	_ = c.Close()
	want := map[string]bool{"tcp_send": true, "tcp_recv": true, "tcp_connect": true, "tcp_accept": true}
	for deadline := time.After(4 * latencyWindow); len(want) > 0; {
		select {
		case p := <-got:
			if p.Samples == 0 || len(p.Buckets) == 0 || p.Lowest == 0 || p.Most < p.Lowest {
				t.Errorf("%+v", p)
			}
			delete(want, p.Operation)
		case <-deadline:
			t.Fatalf("nothing published of %v", want)
		}
	}
}

// The probe in the kernel, on this process's own connections: each operation
// measured under its own name, an accept that does not block among them, and
// one that blocks not measured. Needs root and a built object, and attaches
// kprobes for as long as it runs; scripts/test-go-root.sh runs it.
func TestLatencyProbeMeasures(t *testing.T) {
	kl := loadLatencyProbe(t)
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
				out[name] = append(out[name], time.Duration(e.LatencyNs))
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
		// A start this thread left behind, of a call whose return was missed,
		// is not this call's.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		key := struct {
			PidTgid uint64
			Op      uint8
			_       [7]byte
		}{PidTgid: uint64(pid)<<32 | uint64(syscall.Gettid()), Op: 3}
		if err := kl.collection.Maps["INFLIGHT"].Put(key, [2]uint64{1, 0}); err != nil {
			done <- err
			return
		}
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
	if n, _, err := stats.stat(13); err != nil || n != 0 {
		t.Errorf("inflight_failed %d, %v", n, err)
	}
}
