// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// One TestProvoke_<Kind> for each kind the warden evaluates: the kind's own
// failure, planted on a host where the row was present, is reported, in the
// textfile a rule reads, in the journal and in the status file.
// pkg/expectations reads these names (TestBuiltIsTrue): a kind counts as
// built for the warden only while its test is here.

// provoke runs a good cycle, plants the failure, and holds the next cycles to
// a finding of that signal. cycles is how many looks the kind needs.
func provoke(t *testing.T, h *host, signal string, cycles int, plant func()) {
	t.Helper()
	kind := strings.Split(signal, "/")[1]
	line := fmt.Sprintf("unheaded_expectation_missing{signal=%q,kind=%q} ", signal, kind)
	read := func() string {
		raw, err := os.ReadFile(h.path("textfile/warden.prom"))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	if o := h.finish()[signal]; o.State != statePresent {
		t.Fatalf("before the failure is planted %s is %s (%s), want present", signal, o.State, o.Reason)
	}
	if !strings.Contains(read(), line+"0\n") {
		t.Fatalf("before the failure is planted warden.prom has no line %s0", line)
	}
	plant()
	var o outcome
	for range cycles {
		h.tick(time.Minute)
		o = h.finish()[signal]
	}
	if o.State != stateMissing || o.Since == 0 || o.Reason == "" {
		t.Errorf("%s after its failure was planted: %+v, want missing, with a time and a reason", signal, o)
	}
	if !strings.Contains(read(), line+"1\n") {
		t.Errorf("warden.prom has no line %s1", line)
	}
	if n := strings.Count(h.logs.String(), `"signal":"`+signal+`"`); n != 1 || !strings.Contains(h.logs.String(), "finding opened") {
		t.Errorf("%d journal lines for %s, want one that says the finding opened:\n%s", n, signal, h.logs.String())
	}
	status, err := os.ReadFile(h.path("state/status.json"))
	if err != nil || !strings.Contains(string(status), `"signal":"`+signal+`","kind":"`+kind+`","state":"missing"`) {
		t.Errorf("status.json does not hold %s as missing (%v)", signal, err)
	}
}

func TestProvoke_Unit(t *testing.T) {
	h := newHost(t)
	h.restart(unitRow("app", "enabled"))
	h.units["app.service"] = running
	provoke(t, h, "west/unit/app", 1, func() { h.units["app.service"] = crashed })
}

func TestProvoke_Timer(t *testing.T) {
	h := newHost(t)
	h.restart(timerRow("backup", "cadence: 15m"))
	h.timer("backup", h.now.Unix()-60)
	// It stays active and enabled, and simply does not fire again.
	provoke(t, h, "west/timer/backup", 31, func() {})
}

func TestProvoke_Container(t *testing.T) {
	h := newHost(t)
	h.restart(containerRow("unheaded-wotan"))
	state := func(running string) {
		h.write("textfile/host_state.prom", ctr("unheaded-wotan", running, 1, 3)+"unheaded_host_state_docker_ok 1\n", -time.Minute)
	}
	state("running")
	// The case the first cut of the warden called present: Docker's own
	// boolean still says running while the container restarts in a loop.
	provoke(t, h, "west/container/unheaded-wotan", 1, func() { state("restarting") })
}

func TestProvoke_File(t *testing.T) {
	h := newHost(t)
	h.restart(h.fileRow("LATEST", "min_volume: 1"))
	h.write("files/LATEST", "2026-12-25T03:39:44Z\n", time.Hour)
	// The backup stops: nothing rewrites the file, and a day and two hours pass.
	provoke(t, h, "west/file/LATEST", 1, func() { h.tick(25 * time.Hour) })
}

func TestProvoke_Ready(t *testing.T) {
	h := newHost(t)
	s := newSite(t, nil)
	h.restart(readyRow("dashboard-backend", s.URL, ""))
	// Case (a): the service stays up and healthy, and says it cannot work.
	provoke(t, h, "west/ready/dashboard-backend", 3, func() { s.answer(503, `{"status":"not ready","error":"wotan down"}`) })
	if !strings.Contains(h.logs.String(), "wotan down") {
		t.Errorf("the finding does not say what the service said:\n%s", h.logs.String())
	}
}

func TestProvoke_Page(t *testing.T) {
	h := newHost(t)
	s := newSite(t, nil)
	h.restart(pageRow("zhen-app", s.URL, ""))
	// Case (c): the front listens, and nothing is behind its socket.
	provoke(t, h, "west/page/zhen-app", 1, func() { s.answer(502, "") })
}

func TestProvoke_Scrape(t *testing.T) {
	h := newHost(t)
	s := newSite(t, nil)
	s.answer(200, "up 1\n")
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	h.restart(scrapeRow("alert-mailer", s.URL), "--http-timeout", "300ms")
	// Case (d): /metrics is accepted and never answered.
	provoke(t, h, "west/scrape/alert-mailer", 1, func() {
		s.handler = func(http.ResponseWriter, *http.Request) { <-release }
	})
}

func TestProvoke_LogSource(t *testing.T) {
	h := newHost(t)
	relay := newSite(t, nil)
	relay.answer(200, fmt.Sprintf("syslog_relay_source_last_seen_timestamp_seconds{source=\"pihole/dns\"} %d\n", h.now.Unix()-60))
	h.restart(unitRow("app", "enabled"), "--relay-metrics", relay.URL+"/metrics")
	h.units["app.service"] = running
	// Case (e): the source goes quiet; the relay stays up and says when it last heard it.
	provoke(t, h, "pihole/log-source/dns", 61, func() {})
}

func TestProvoke_Job(t *testing.T) {
	h := newHost(t)
	s := newSite(t, nil)
	s.answer(200, fmt.Sprintf("sched_last_success_seconds{schedule=\"nightly\"} %d\nsched_job_refused{schedule=\"nightly\"} 0\n", h.now.Unix()-3600))
	h.restart(row("job", "any", "match: \"*\"\nseries: sched_last_success_seconds\nrefused: sched_job_refused\nurl: "+s.URL+"/metrics\nmax_silence: 14d"))
	// Case (i): the scheduler beats, and a job is refused.
	provoke(t, h, "west/job/any", 1, func() {
		s.answer(200, fmt.Sprintf("sched_last_success_seconds{schedule=\"nightly\"} %d\nsched_job_refused{schedule=\"nightly\"} 1\n", h.now.Unix()-3600))
	})
}
