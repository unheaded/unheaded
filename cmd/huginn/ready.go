// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"unheaded/pkg/httputil"
	"unheaded/pkg/metrics"
)

// pushStalePeriods is how many push periods may pass with nothing taken
// before huginn counts as not delivering: one late push is not a fault.
const pushStalePeriods = 3

// delivery is what huginn knows of its own work. Huginn has no /ready and
// is outside the shared middleware, so its readiness gauge (ADR-116) reads
// this: it is ready when VictoriaMetrics took a push lately, where it pushes,
// and the textfile directory can be read, where it has one.
type delivery struct {
	pushEvery   time.Duration // 0: no sink to push to
	pushURL     string        // VictoriaMetrics' import endpoint
	textfileDir string        // "": none
	lastPush    atomic.Int64  // unix nanoseconds of the last push that was taken
}

// newDelivery is what huginn owes by its configuration. A sink that is
// switched on with no interval is refused: the loop would never rest.
func newDelivery(cfg Config) (*delivery, error) {
	d := &delivery{textfileDir: cfg.TextfileDir}
	if vm := cfg.Sinks.VictoriaMetrics; vm.Enabled && vm.URL != "" {
		if vm.PushInterval.Duration <= 0 {
			return nil, fmt.Errorf("sinks.victoria_metrics.push_interval is %s: want a duration above zero", vm.PushInterval.Duration)
		}
		d.pushEvery = vm.PushInterval.Duration
		d.pushURL = strings.TrimRight(vm.URL, "/") + "/api/v1/import/prometheus"
	}
	return d, nil
}

// pushLoop sends page to VictoriaMetrics now and every pushEvery until ctx
// ends, and records each push that was taken: this loop and nothing else is
// what readiness knows of the sink. With no sink it returns at once.
func (d *delivery) pushLoop(ctx context.Context, client *http.Client, page func() string, complain func(error)) {
	if d.pushEvery <= 0 {
		return
	}
	t := time.NewTicker(d.pushEvery)
	defer t.Stop()
	for ctx.Err() == nil {
		if err := pushOnce(client, d.pushURL, page()); err != nil {
			complain(err)
		} else {
			d.pushed(time.Now())
		}
		select {
		case <-ctx.Done():
		case <-t.C:
		}
	}
}

// pushed records a push VictoriaMetrics took.
func (d *delivery) pushed(at time.Time) { d.lastPush.Store(at.UnixNano()) }

func (d *delivery) ready(now time.Time) bool {
	if d.pushEvery > 0 {
		// Nothing taken yet is the year 1970: not ready until the first push.
		if now.Sub(time.Unix(0, d.lastPush.Load())) > pushStalePeriods*d.pushEvery {
			return false
		}
	}
	if d.textfileDir != "" {
		if _, err := os.ReadDir(d.textfileDir); err != nil {
			return false
		}
	}
	return true
}

// pushOnce sends one page to VictoriaMetrics' import endpoint. Only an
// answer of the 2xx class is a push that was taken.
func pushOnce(client *http.Client, url, body string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("answered %s", resp.Status)
	}
	return nil
}

// withReadiness starts huginn's readiness gauge and returns page with the
// gauge's two series after it. They go on the page a scrape reads and not
// into the push: every pushed line carries its host, these carry the
// service alone, and the scrape job names the host.
func withReadiness(ctx context.Context, d *delivery, page func() string) (func() string, error) {
	reg := metrics.NewRegistry()
	err := httputil.WatchReady(ctx, "huginn", reg, func(context.Context) (bool, bool) {
		return d.ready(time.Now()), true
	})
	if err != nil {
		return nil, err
	}
	return func() string {
		var b bytes.Buffer
		b.WriteString(page())
		_ = reg.Gather(&b) // two gauges read from memory: no error to have
		return b.String()
	}, nil
}
