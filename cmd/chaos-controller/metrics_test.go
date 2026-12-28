// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/logger"
	"unheaded/pkg/ports"
)

// The metrics listener gives the figures an alert reads and none of the API.
func TestServeMetrics_FiguresAndNothingElse(t *testing.T) {
	h := newHarness(t, true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	lns, err := serveMetrics(ctx, "127.0.0.1:0", h.s.Registry(), logger.New(io.Discard))
	if err != nil || len(lns) != 1 {
		t.Fatalf("%d listeners, %v", len(lns), err)
	}
	base := "http://" + lns[0].Addr().String()
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(base + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	for _, want := range []string{"chaos_reverts_failing 0", "chaos_revert_failures_total 0"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("/metrics lacks %q", want)
		}
	}
	for _, path := range []string{"/api/v1/chaos/experiments", "/api/v1/chaos/abort", "/health", "/metrics"} {
		resp, err := client.Post(base+path, "application/json", strings.NewReader(body1m))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound && resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("POST %s = %d, want 404 or 405", path, resp.StatusCode)
		}
	}
	if n := len(h.s.List()); n != 0 {
		t.Errorf("%d experiments started through the metrics listener", n)
	}
	cancel()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		c, err := net.Dial("tcp", lns[0].Addr().String())
		if err != nil {
			break
		}
		_ = c.Close()
		if time.Now().After(end) {
			t.Fatal("the listener outlived the controller")
		}
	}
}

const body1m = `{"name":"x","type":"network_delay","target":{"kind":"lxd","id":"a"},"schedule":{"duration":"1m"}}`

// Unset there is none; a taken port stops the start; an address that is not on
// the host yet does not.
func TestServeMetrics_WhatStopsTheStart(t *testing.T) {
	h := newHarness(t, true)
	log := logger.New(io.Discard)
	if lns, err := serveMetrics(t.Context(), "", h.s.Registry(), log); err != nil || len(lns) != 0 {
		t.Errorf("unset: %d listeners, %v", len(lns), err)
	}
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	if _, err := serveMetrics(t.Context(), taken.Addr().String(), h.s.Registry(), log); err == nil {
		t.Error("a taken port was accepted")
	}
	if b, err := os.ReadFile("/proc/sys/net/ipv4/ip_nonlocal_bind"); err != nil || strings.TrimSpace(string(b)) != "0" {
		t.Skip("this host binds addresses it does not hold (ip_nonlocal_bind)")
	}
	lns, err := serveMetrics(t.Context(), "127.0.0.1:0,192.0.2.1:19021", h.s.Registry(), log)
	if err != nil || len(lns) != 1 {
		t.Errorf("with an address that is not here: %d listeners, %v", len(lns), err)
	}
}

// The drop-in, the scrape job and the port register name one address and port.
func TestServeMetrics_WestsDropInMatchesTheScrape(t *testing.T) {
	const addr = "[fd00:dead:beef::1]:19021"
	if got := ports.PortOf(addr, 0); got != ports.ChaosMetrics {
		t.Fatalf("ports.ChaosMetrics = %d, want %d", ports.ChaosMetrics, got)
	}
	for file, want := range map[string]string{
		"../../deploy/systemd/unheaded-chaos-controller.service.d/west-metrics.conf": "Environment=CHAOS_METRICS_ADDR=" + addr,
		"../../config/victoria/scrape.yml":                                           `targets: ["` + addr + `"]`,
	} {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), want) {
			t.Errorf("%s lacks %s", file, want)
		}
	}
	c := loadConfig(func(k string) string {
		return map[string]string{"CHAOS_METRICS_ADDR": addr}[k]
	})
	if c.metricsAddr != addr {
		t.Errorf("CHAOS_METRICS_ADDR read as %q", c.metricsAddr)
	}
}
