// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"unheaded/pkg/expectations"
)

// testRow is a row as the registry would hand it over, for a refusal the
// registry's own loader makes first.
func testRow(kind, match string) expectations.Row {
	return expectations.Row{Signal: "west/" + kind + "/x", Host: "west", Kind: kind, Match: match, Scope: "system"}
}

// The tests of the independent review of 2026-12-25 (findings W1 to W15 of
// $S/review-warden.md). Each was seen red on the code as reviewed; the
// reviewer's own probes, which passed while a fault was real, are its first
// eleven.

// ctr is one container as host-state-textfile.sh writes it. Docker itself
// calls a container that restarts in a loop "running" in its old boolean, so
// the running line says 1 for it too: the state line is what tells them apart.
func ctr(name, state string, exit, restarts int) string {
	running := 0
	if state == "running" || state == "restarting" {
		running = 1
	}
	return fmt.Sprintf("unheaded_container_running{name=%q,project=\"p\",service=\"s\"} %d\nunheaded_container_state{name=%q,state=%q} 1\nunheaded_container_exit_code{name=%q} %d\nunheaded_container_restart_count{name=%q} %d\n",
		name, running, name, state, name, exit, name, restarts)
}

func (h *host) containers(lines ...string) {
	h.t.Helper()
	h.write("textfile/host_state.prom", strings.Join(lines, "")+"unheaded_host_state_docker_ok 1\n", 0)
}

// W1: a container that restarts in a loop is not present. Docker keeps
// Running true while Status is restarting; only the state Docker itself calls
// running is present, and a restart count that rose since the last look is a
// finding in its own words.
func TestW1_ContainerInARestartLoopIsNotPresent(t *testing.T) {
	h := newHost(t)
	rows := ""
	for _, n := range []string{"up", "loop", "paused", "dead", "created", "odd", "old", "twice", "many", "nan"} {
		rows += containerRow(n)
	}
	h.start(rows)
	h.containers(ctr("up", "running", 0, 0), ctr("loop", "restarting", 1, 7), ctr("paused", "paused", 0, 0), ctr("dead", "dead", 137, 0), ctr("created", "created", 0, 0),
		ctr("odd", "Running\"} 1\nforged 1", 0, 0),
		"unheaded_container_running{name=\"old\",project=\"p\",service=\"s\"} 1\nunheaded_container_exit_code{name=\"old\"} 0\n", // a collector that does not say the state yet
		ctr("twice", "running", 0, 0), "unheaded_container_state{name=\"twice\",state=\"restarting\"} 1\n",
		strings.Replace(ctr("many", "running", 0, 0), "state=\"running\"} 1", "state=\"running\"} 2", 1),
		strings.Replace(ctr("nan", "running", 0, 0), "state=\"running\"} 1", "state=\"running\"} NaN", 1))
	rows2 := h.cycle()
	h.want(rows2, "west/container/up", statePresent)
	h.want(rows2, "west/container/loop", stateMissing, "restarting")
	h.want(rows2, "west/container/paused", stateMissing, "paused")
	h.want(rows2, "west/container/dead", stateMissing, "dead")
	h.want(rows2, "west/container/created", stateMissing, "created")
	h.want(rows2, "west/container/odd", stateMissing, "a state docker does not name") // a word that is none of Docker's
	for _, o := range rows2 {
		if strings.Contains(o.Reason, "forged") || strings.Contains(o.Reason, "unning") && o.Signal == "west/container/odd" {
			t.Errorf("a state word of the file reached a reason as it stood: %q", o.Reason)
		}
	}

	h = newHost(t)
	h.start(rows)
	h.containers(ctr("up", "running", 0, 0), ctr("loop", "restarting", 1, 7),
		"unheaded_container_running{name=\"old\",project=\"p\",service=\"s\"} 1\nunheaded_container_exit_code{name=\"old\"} 0\n",
		ctr("twice", "running", 0, 0), "unheaded_container_state{name=\"twice\",state=\"restarting\"} 1\n",
		ctr("odd", "weird", 0, 0),
		strings.Replace(ctr("many", "running", 0, 0), "state=\"running\"} 1", "state=\"running\"} 2", 1),
		strings.Replace(ctr("nan", "running", 0, 0), "state=\"running\"} 1", "state=\"running\"} NaN", 1))
	rows2 = h.cycle()
	h.want(rows2, "west/container/up", statePresent)
	h.want(rows2, "west/container/loop", stateMissing, "restarting")
	h.want(rows2, "west/container/old", stateUnknown, "does not say its state")
	h.want(rows2, "west/container/twice", stateMissing, "restarting") // said twice and differently: the worse one holds
	h.want(rows2, "west/container/odd", stateMissing, "a state docker does not name")
	h.want(rows2, "west/container/many", stateMissing)
	h.want(rows2, "west/container/nan", stateMissing)
}

// W1: between two looks a container can die and come back and be "running"
// at both. Its restart count tells: a rise since the last look is a finding.
func TestW1_RestartCountThatRisesIsAFinding(t *testing.T) {
	h := newHost(t)
	rows := containerRow("flap")
	h.restart(rows)
	look := func(restarts int) outcome {
		h.tick(time.Minute)
		h.containers(ctr("flap", "running", 0, restarts))
		return h.finish()["west/container/flap"]
	}
	if o := look(3); o.State != statePresent {
		t.Fatalf("the first look, with restarts of before the warden: %s (%s), want present", o.State, o.Reason)
	}
	if o := look(3); o.State != statePresent {
		t.Errorf("a count that stands still: %s (%s)", o.State, o.Reason)
	}
	if o := look(5); o.State != stateMissing || !strings.Contains(o.Reason, "restarted 2 times since the last look") {
		t.Errorf("a count that rose from 3 to 5: %s (%s)", o.State, o.Reason)
	}
	h.restart(rows) // the count is kept across a restart of the warden
	if o := look(6); o.State != stateMissing || !strings.Contains(o.Reason, "restarted 1 times") {
		t.Errorf("a count that rose across a restart of the warden: %s (%s)", o.State, o.Reason)
	}
	look(6)
	if o := look(6); o.State != statePresent {
		t.Errorf("two looks with no new restart: %s (%s), want the finding closed", o.State, o.Reason)
	}
	if o := look(0); o.State != statePresent { // made anew: the count begins again
		t.Errorf("a count that fell: %s (%s)", o.State, o.Reason)
	}
	if o := look(1); o.State != stateMissing {
		t.Errorf("a rise after the count began again: %s (%s)", o.State, o.Reason)
	}
}

// A container started by hand waits only while it is cleanly not there: one
// that crashed was started (the reviewer's R36b).
func TestW1_ManualContainerThatCrashedIsMissing(t *testing.T) {
	h := newHost(t)
	manualRow := func(n string) string { return row("container", n, "match: "+n+"\nboot: manual") }
	h.start(manualRow("clean") + manualRow("crashed") + manualRow("never") + manualRow("up") + manualRow("loop"))
	h.containers(ctr("clean", "exited", 0, 0), ctr("crashed", "exited", 137, 0), ctr("up", "running", 0, 0), ctr("loop", "restarting", 0, 4))
	rows := h.cycle()
	h.want(rows, "west/container/clean", stateManual)
	h.want(rows, "west/container/never", stateManual)
	h.want(rows, "west/container/crashed", stateMissing, "exited")
	h.want(rows, "west/container/up", statePresent)
	h.want(rows, "west/container/loop", stateMissing, "restarting")
}

// W1, LXD: the cgroup is there while the container exists; it runs only
// while the cgroup holds processes and is not frozen.
func TestW1_LXDStates(t *testing.T) {
	h := newHost(t)
	lxd := func(n string) string {
		return row("container", n, "match: "+n+"\nruntime: lxd\nboot: enabled\noutside: made by hand in LXD")
	}
	h.start(lxd("runs") + lxd("frozen") + lxd("empty") + lxd("mute") + lxd("odd") + lxd("file") + lxd("gone"))
	for n, events := range map[string]string{"runs": "populated 1\nfrozen 0\n", "frozen": "populated 1\nfrozen 1\n", "empty": "populated 0\nfrozen 0\n", "odd": "populated yes\n"} {
		h.write("cgroup/lxc.payload."+n+"/cgroup.events", events, 0)
	}
	if err := os.Mkdir(h.path("cgroup/lxc.payload.mute"), 0o750); err != nil {
		t.Fatal(err)
	}
	h.write("cgroup/lxc.payload.file", "populated 1\nfrozen 0\n", 0) // a file named like the cgroup (R40b)
	rows := h.cycle()
	h.want(rows, "west/container/runs", statePresent)
	h.want(rows, "west/container/frozen", stateMissing, "frozen")
	h.want(rows, "west/container/empty", stateMissing, "no process")
	h.want(rows, "west/container/mute", stateUnknown, "cgroup.events")
	h.want(rows, "west/container/odd", stateUnknown, "cgroup.events")
	h.want(rows, "west/container/file", stateMissing, "no directory")
	h.want(rows, "west/container/gone", stateMissing, "no cgroup")
}

// fifo puts a named pipe with no writer where a file is expected, and lets
// any reader that is stuck on it go when the test ends.
func (h *host) fifo(rel string) {
	h.t.Helper()
	p := h.path(rel)
	_ = os.Remove(p)
	if err := syscall.Mkfifo(p, 0o644); err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() {
		if f, err := os.OpenFile(p, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = f.Close()
		}
	})
}

// within runs f and fails the test if it has not come back in time: the
// test must end even when the code under it does not.
func within(t *testing.T, d time.Duration, what string, f func()) bool {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
		return true
	case <-time.After(d):
		t.Errorf("%s had not come back after %s", what, d)
		return false
	}
}

// W2: nothing the warden opens can block it. Every writer of the textfile
// directory can put a named pipe where a file is read; opening one with no
// writer blocks for ever, inside a system call no deadline reaches.
func TestW2_ANamedPipeStopsNothing(t *testing.T) {
	h := newHost(t)
	h.fifo("textfile/a.prom")
	within(t, 5*time.Second, "readCapped on a named pipe", func() {
		if raw, _, err := readCapped(h.path("textfile"), "a.prom", 1<<20); err == nil || raw != nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Errorf("a named pipe was read: %q, %v", raw, err)
		}
	})

	h = newHost(t)
	h.start(containerRow("up") + userTimerRow("ok", "cadence: 30m") + row("unit", "chat", "match: chat.service\nboot: enabled\nmodule: zhen") + unitRow("app", "enabled"))
	h.units["app.service"] = running
	h.fifo("textfile/host_state.prom")
	h.fifo("textfile/user_units_1000.prom")
	h.fifo("textfile/module_zhen.prom")
	var rows map[string]outcome
	if !within(t, 10*time.Second, "a cycle over named pipes", func() { rows = h.cycle() }) {
		return
	}
	h.want(rows, "west/container/up", stateUnknown, "host_state.prom")
	h.want(rows, "west/timer/ok", stateUnknown, "user_units_1000.prom")
	h.want(rows, "west/unit/chat", stateMissing) // a pipe is no switch: the module's rows are owed
	h.want(rows, "west/unit/app", statePresent)

	// The state file too: a pipe in its place is a refused state, not a start that never ends.
	h = newHost(t)
	h.fifo("state/state.json")
	within(t, 5*time.Second, "a start over a named pipe", func() { h.restart(unitRow("app", "enabled")) })
	if h.w != nil && !h.w.stateRefused {
		t.Error("a named pipe in the state file's place was not refused")
	}
}

// W2: a link is not a file. What another writer could point anywhere is not
// followed, inside the directory or out of it.
func TestW2_ALinkInTheTextfileDirectoryIsNotFollowed(t *testing.T) {
	h := newHost(t)
	h.start(containerRow("up"))
	h.write("textfile/real.prom", ctr("up", "running", 0, 0)+"unheaded_host_state_docker_ok 1\n", 0)
	if err := os.Symlink("real.prom", h.path("textfile/host_state.prom")); err != nil {
		t.Fatal(err)
	}
	h.want(h.cycle(), "west/container/up", stateUnknown, "host_state.prom")
}

// W3: an open finding survives a boot with the time it was first seen, and
// nothing says "cleared" of a timer that did not come back. The boot grace is
// for a timer nothing is known against.
func TestW3_BootGraceDoesNotCloseAnOpenFinding(t *testing.T) {
	h := newHost(t)
	h.start(timerRow("dead", "cadence: 15m") + timerRow("fine", "cadence: 15m"))
	h.timer("dead", t0-2*3600)
	h.timer("fine", t0-60)
	o := h.cycle()["west/timer/dead"]
	if o.State != stateMissing {
		t.Fatalf("before the boot: %s (%s)", o.State, o.Reason)
	}
	first := o.Since
	h.tick(time.Hour)
	h.timer("fine", h.now.Unix()-60)
	h.cycle()
	h.tick(10 * time.Minute) // a boot: systemd names no last run after it
	h.boot, h.booted = "99999999-2222-3333-4444-555555555555", h.now.Unix()-120
	h.timer("dead", 0)
	h.timer("fine", 0)
	for i := range 4 {
		rows := h.cycle()
		if o := rows["west/timer/dead"]; o.State != stateMissing || o.Since != first {
			t.Errorf("cycle %d after the boot: %s since %d (%s), want missing since %d", i+1, o.State, o.Since, o.Reason, first)
		}
		h.want(rows, "west/timer/fine", statePresent, "inside the boot grace") // the grace still holds where nothing was wrong
		h.tick(time.Minute)
	}
	if strings.Contains(h.logs.String(), "finding cleared") || strings.Count(h.logs.String(), `"signal":"west/timer/dead"`) != 1 {
		t.Errorf("the journal over a boot:\n%s", h.logs.String())
	}
	h.tick(30 * time.Minute)
	if o := h.cycle()["west/timer/dead"]; o.State != stateMissing || o.Since != first {
		t.Errorf("after the grace: %s since %d, want missing since %d", o.State, o.Since, first)
	}
}

// The boot grace is for a timer that has not fired since the boot: one that
// did fire and then fell silent is judged by its window (the reviewer's R11).
func TestW3_NoGraceForATimerThatFiredSinceTheBoot(t *testing.T) {
	h := newHost(t)
	h.start(timerRow("often", "cadence: 1m"))
	h.booted = t0 - 10*60
	h.timer("often", t0-8*60) // two minutes after the boot, and nothing since
	h.want(h.cycle(), "west/timer/often", stateMissing, "no run for 8m")
}

// W4: a /metrics is present on 200 with a body that is the text format, whole
// and under the cap. Nothing else is an answer a scrape could use.
func TestW4_ScrapeIsPresentOnlyOnAWholeAnswer(t *testing.T) {
	h := newHost(t)
	sites := map[string]*site{}
	rows := ""
	for _, n := range []string{"fine", "empty", "notfound", "refused", "forbidden", "moved", "endless", "garbage", "torn"} {
		sites[n] = newSite(t, nil)
		rows += scrapeRow(n, sites[n].URL)
	}
	sites["fine"].answer(200, "# HELP up x\n# TYPE up gauge\nup 1\nhist_bucket{le=\"+Inf\"} 3\nt 1.798e+09\n")
	sites["empty"].answer(200, "")
	sites["notfound"].answer(404, "404 page not found\n")
	sites["refused"].answer(401, "")
	sites["forbidden"].answer(403, "")
	target := newSite(t, nil)
	target.answer(200, "up 1\n")
	sites["moved"].handler = func(rw http.ResponseWriter, r *http.Request) {
		http.Redirect(rw, r, target.URL+"/metrics", http.StatusFound)
	}
	release := make(chan struct{})
	sites["endless"].handler = func(rw http.ResponseWriter, _ *http.Request) {
		_, _ = rw.Write([]byte(strings.Repeat("# padding\n", 1024)))
		rw.(http.Flusher).Flush()
		<-release
	}
	t.Cleanup(func() { close(release) })
	sites["garbage"].answer(200, "<html><body>login</body></html>\n")
	sites["torn"].answer(200, "up 1\nhalf{a=\"1")
	h.start(rows, "--http-timeout", "400ms", "--max-metrics-bytes", "4096")
	got := h.cycle()
	h.want(got, "west/scrape/fine", statePresent)
	h.want(got, "west/scrape/empty", statePresent)
	h.want(got, "west/scrape/notfound", stateMissing, "answers 404")
	h.want(got, "west/scrape/refused", stateMissing, "answers 401")
	h.want(got, "west/scrape/forbidden", stateMissing, "answers 403")
	h.want(got, "west/scrape/moved", stateMissing, "answers 302")
	h.want(got, "west/scrape/endless", stateMissing, "longer than the cap")
	h.want(got, "west/scrape/garbage", stateMissing, "no samples")
	h.want(got, "west/scrape/torn", stateMissing, "no samples")
	if target.hits.Load() != 0 {
		t.Error("a /metrics that sends elsewhere was followed")
	}
}

// W5: a timer that fires while its service does not run. systemd moves the
// last trigger when it queues the start; a service that a Condition= skipped,
// or one still starting from a run long ago, stays "success".
func TestW5_TimerWhoseServiceDoesNotRun(t *testing.T) {
	h := newHost(t)
	h.start(timerRow("fine", "cadence: 15m") + timerRow("hung", "cadence: 15m") + timerRow("busy", "cadence: 15m") + timerRow("skipped", "cadence: 15m") +
		timerRow("asserted", "cadence: 15m") + timerRow("daemon", "cadence: 15m") + timerRow("unitless", "cadence: 15m") + timerRow("tripped", "cadence: 15m") +
		timerRow("svcresult", "cadence: 15m") + timerRow("svcfailed", "cadence: 15m"))
	for _, n := range []string{"fine", "hung", "busy", "skipped", "asserted", "daemon", "unitless", "tripped", "svcresult", "svcfailed"} {
		h.timer(n, t0-60)
	}
	set := func(name string, change func(u *fakeUnit)) {
		u := h.units[name]
		change(&u)
		h.units[name] = u
	}
	set("fine.service", func(u *fakeUnit) { u.condAt, u.left = t0-60, t0-60 })
	set("hung.service", func(u *fakeUnit) { u.active, u.sub, u.condAt, u.left = "activating", "start", t0-6*3600, t0-6*3600 })
	set("busy.service", func(u *fakeUnit) { u.active, u.sub, u.condAt, u.left = "activating", "start", t0-60, t0-60 }) // a run in progress is no fault
	set("skipped.service", func(u *fakeUnit) { u.cond, u.condAt = "no", t0-60 })
	set("asserted.service", func(u *fakeUnit) { u.assert, u.condAt = "no", t0-60 })
	set("daemon.service", func(u *fakeUnit) { u.active, u.sub, u.left = "active", "running", t0-6*3600 }) // started by its timer and meant to stay
	set("unitless.timer", func(u *fakeUnit) { u.unit = "" })                                              // R89
	set("tripped.timer", func(u *fakeUnit) { u.result = "start-limit-hit" })                              // R06
	set("svcresult.service", func(u *fakeUnit) { u.result = "exit-code" })                                // R07: inactive, and its last run failed
	set("svcfailed.service", func(u *fakeUnit) { u.active, u.sub = "failed", "failed" })                  // R08
	rows := h.cycle()
	h.want(rows, "west/timer/fine", statePresent)
	h.want(rows, "west/timer/busy", statePresent)
	h.want(rows, "west/timer/daemon", statePresent)
	h.want(rows, "west/timer/hung", stateMissing, "its service has been starting for 6h")
	h.want(rows, "west/timer/skipped", stateMissing, "a condition of its service")
	h.want(rows, "west/timer/asserted", stateMissing, "a condition of its service")
	h.want(rows, "west/timer/unitless", stateMissing, "starts no unit")
	h.want(rows, "west/timer/tripped", stateMissing, "start-limit-hit")
	h.want(rows, "west/timer/svcresult", stateMissing, "its last run failed")
	h.want(rows, "west/timer/svcfailed", stateMissing, "its last run failed")
}

// W6: case (g), the other half. A static unit has nothing to enable: it
// comes back after a boot only if something pulls it in. And a unit that
// crashes and is started again between two looks is active at both.
func TestW6_StaticUnitAndRestartLoop(t *testing.T) {
	h := newHost(t)
	rows := unitRow("slice", "enabled") + unitRow("loose", "enabled") + unitRow("flap", "enabled") + unitRow("byhand", "manual")
	h.restart(rows)
	static := fakeUnit{load: "loaded", active: "active", sub: "running", file: "static", result: "success"}
	pulled := static
	pulled.requiredBy = "a.service b.scope"
	h.units["slice.service"], h.units["loose.service"], h.units["byhand.service"] = pulled, static, static
	flap := running
	flap.restarts = 2
	h.units["flap.service"] = flap
	got := h.finish()
	h.want(got, "west/unit/slice", statePresent)
	h.want(got, "west/unit/loose", stateMissing, "static", "nothing pulls it in", "will not come back after a boot")
	h.want(got, "west/unit/byhand", statePresent) // started by hand: nobody asks that it comes back
	h.want(got, "west/unit/flap", statePresent)   // restarts of before the warden's first look are not news
	h.tick(time.Minute)
	flap.restarts = 5
	h.units["flap.service"] = flap
	h.restart(rows)
	h.want(h.finish(), "west/unit/flap", stateMissing, "restarted 3 times since the last look")
	h.tick(time.Minute)
	h.finish()
	h.tick(time.Minute)
	h.want(h.finish(), "west/unit/flap", statePresent)
	flap.restarts = 0 // a boot, or a daemon-reexec: the count begins again
	h.units["flap.service"] = flap
	h.tick(time.Minute)
	h.want(h.finish(), "west/unit/flap", statePresent)
}

// W7: a file that is fresh and empty is not present: a generator that
// truncates and then fails leaves exactly that.
func TestW7_AnEmptyFileIsNotPresent(t *testing.T) {
	h := newHost(t)
	h.start(h.fileRow("empty", "") + h.fileRow("one", ""))
	h.write("files/empty", "", time.Minute)
	h.write("files/one", "x", time.Minute)
	rows := h.cycle()
	h.want(rows, "west/file/empty", stateMissing, "empty")
	h.want(rows, "west/file/one", statePresent)
}

// W7: a row may name the account that writes its file; a file of anybody
// else's is not present. An account this host does not have cannot own a
// file here: the row is refused at the start.
func TestW7_AFileOfTheWrongAccountIsNotPresent(t *testing.T) {
	me, other := strconv.Itoa(os.Getuid()), strconv.Itoa(os.Getuid()+1)
	h := newHost(t)
	h.start(h.fileRow("mine", "account: \""+me+"\"") + h.fileRow("theirs", "account: \""+other+"\"") + h.fileRow("anyones", ""))
	for _, n := range []string{"mine", "theirs", "anyones"} {
		h.write("files/"+n, "x", time.Minute)
	}
	rows := h.cycle()
	h.want(rows, "west/file/mine", statePresent)
	h.want(rows, "west/file/theirs", stateMissing, "not written by its own account")
	h.want(rows, "west/file/anyones", statePresent)
	if err := h.try(h.fileRow("ghost", "account: no-such-account-on-this-host")); err == nil || !strings.Contains(err.Error(), "west/file/ghost") || !strings.Contains(err.Error(), "no such account") {
		t.Errorf("an account that this host does not have: %v", err)
	}
	if err := h.try(h.fileRow("root", "account: root")); err != nil { // by name, from the host's passwd
		t.Errorf("account: root: %v", err)
	}
}

// W8: a run dated ahead of now is refused. A time to come never grows old, so
// a row that believed it would be present without end.
func TestW8_ARunInTimeToComeIsNotBelieved(t *testing.T) {
	h := newHost(t)
	relay := newSite(t, nil)
	relay.answer(200, fmt.Sprintf("syslog_relay_source_last_seen_timestamp_seconds{source=\"pihole/dns\"} %d\n", t0+365*86400))
	h.start(timerRow("ahead", "cadence: 15m")+timerRow("near", "cadence: 15m")+userTimerRow("mine", "cadence: 30m")+userTimerRow("huge", "cadence: 30m"), "--relay-metrics", relay.URL+"/metrics")
	h.timer("ahead", t0+365*86400)
	h.timer("near", t0+120) // inside the clock skew: two hosts' clocks are never one
	h.write("textfile/user_units_1000.prom", fmt.Sprintf("unheaded_user_unit_failed{unit=\"mine.timer\"} 0\nunheaded_user_unit_active{unit=\"mine.timer\"} 1\nunheaded_user_timer_last_trigger_timestamp_seconds{unit=\"mine.timer\"} %d\n"+
		"unheaded_user_unit_failed{unit=\"huge.timer\"} 0\nunheaded_user_unit_active{unit=\"huge.timer\"} 1\nunheaded_user_timer_last_trigger_timestamp_seconds{unit=\"huge.timer\"} 1e300\n", t0+86400), time.Minute)
	for day := range 3 {
		rows := h.cycle()
		if day == 0 {
			h.want(rows, "west/timer/near", statePresent)
		}
		h.want(rows, "west/timer/ahead", stateUnknown, "in time to come")
		h.want(rows, "west/timer/mine", stateUnknown, "in time to come")
		h.want(rows, "west/timer/huge", stateUnknown, "in time to come") // R82
		h.want(rows, "pihole/log-source/dns", stateUnknown, "in time to come")
		h.tick(time.Minute)
		h.write("textfile/user_units_1000.prom", fmt.Sprintf("unheaded_user_unit_failed{unit=\"mine.timer\"} 0\nunheaded_user_unit_active{unit=\"mine.timer\"} 1\nunheaded_user_timer_last_trigger_timestamp_seconds{unit=\"mine.timer\"} %d\n"+
			"unheaded_user_unit_failed{unit=\"huge.timer\"} 0\nunheaded_user_unit_active{unit=\"huge.timer\"} 1\nunheaded_user_timer_last_trigger_timestamp_seconds{unit=\"huge.timer\"} 1e300\n", t0+86400), time.Minute)
	}
	// And what is unknown does not stay so: past the window it is missing.
	h.tick(31 * time.Minute)
	h.want(h.cycle(), "west/timer/ahead", stateMissing, "could not be read")
	relay.answer(200, "syslog_relay_source_last_seen_timestamp_seconds{source=\"pihole/dns\"} 1e300\n") // R83
	h.want(h.cycle(), "pihole/log-source/dns", stateUnknown, "in time to come")
}

// A textfile from time to come says nothing of now (the reviewer's R31).
func TestW8_ATextfileFromTimeToComeIsNotBelieved(t *testing.T) {
	h := newHost(t)
	h.start(containerRow("up"))
	h.write("textfile/host_state.prom", ctr("up", "running", 0, 0)+"unheaded_host_state_docker_ok 1\n", -4*time.Minute)
	h.want(h.cycle(), "west/container/up", statePresent) // inside the clock skew
	h.write("textfile/host_state.prom", ctr("up", "running", 0, 0)+"unheaded_host_state_docker_ok 1\n", -6*time.Minute)
	h.want(h.cycle(), "west/container/up", stateUnknown, "host_state.prom")
}

// W9: a start with no state file is said, in the journal and as a series: a
// first start and a deleted file look alike, and a person can tell which.
func TestW9_AStartWithNoStateIsSaid(t *testing.T) {
	h := newHost(t)
	rows := unitRow("app", "enabled")
	h.restart(rows)
	h.units["app.service"] = running
	if !strings.Contains(h.logs.String(), "no state file") {
		t.Errorf("a start with no state file left no line:\n%s", h.logs.String())
	}
	h.finish()
	prom, _ := os.ReadFile(h.path("textfile/warden.prom"))
	if !strings.Contains(string(prom), "unheaded_warden_state_found 0\n") {
		t.Errorf("the textfile does not say that no state was found:\n%s", prom)
	}
	h.logs.Reset()
	h.restart(rows)
	h.finish()
	prom, _ = os.ReadFile(h.path("textfile/warden.prom"))
	if strings.Contains(h.logs.String(), "no state file") || !strings.Contains(string(prom), "unheaded_warden_state_found 1\n") {
		t.Errorf("a start that found its state: journal %q", h.logs.String())
	}
}

// W9: a row the host has never named a run for is not present: it is not
// known, and says since when. So a lost state file cannot make a dead timer
// look alive for a whole new window; it is missing once its window has
// passed, as anything is that cannot be read.
func TestW9_NeverSeenIsNotPresent(t *testing.T) {
	h := newHost(t)
	rows := timerRow("night", "cadence: 1d\nmax_silence: 3d\nclock: host-up") + timerRow("often", "cadence: 15m")
	h.restart(rows)
	h.booted = t0 - 40*86400
	h.timer("night", 0)
	h.timer("often", 0)
	first := h.finish()
	h.want(first, "west/timer/night", stateUnknown, "never seen", "counted from the first look")
	h.want(first, "west/timer/often", stateUnknown, "never seen")
	h.tick(71 * time.Hour)
	h.want(h.finish(), "west/timer/night", stateUnknown, "never seen")
	if err := os.Remove(h.path("state/state.json")); err != nil { // somebody deletes the state
		t.Fatal(err)
	}
	h.restart(rows)
	h.tick(2 * time.Hour)
	if o := h.finish()["west/timer/night"]; o.State == statePresent {
		t.Errorf("73 h after the first look, the state deleted at 71 h: present (%s)", o.Reason)
	}
	h.tick(3*24*time.Hour + time.Minute)
	h.want(h.finish(), "west/timer/night", stateMissing)
	// Once the host names a run, the row is judged like any other.
	h.timer("night", h.now.Unix()-60)
	h.tick(time.Minute)
	h.finish()
	h.tick(time.Minute)
	h.want(h.finish(), "west/timer/night", statePresent)
}

// W11: when a cycle's time is spent before an address is asked, the row was
// not asked: that is not known, and it is not "no answer".
func TestW11_ACycleOutOfTimeAsksNothingAndSaysSo(t *testing.T) {
	h := newHost(t)
	s := newSite(t, nil)
	h.start(pageRow("front", s.URL, "") + readyRow("svc", s.URL, "") + scrapeRow("m", s.URL) + unitRow("app", "enabled"))
	h.units["app.service"] = running
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	rows := map[string]outcome{}
	for _, o := range h.w.cycle(ctx).Rows {
		rows[o.Signal] = o
	}
	for _, sig := range []string{"west/page/front", "west/ready/svc", "west/scrape/m"} {
		h.want(rows, sig, stateUnknown, "not asked", "the cycle")
	}
	if s.hits.Load() != 0 {
		t.Errorf("%d requests left after the cycle's time was spent", s.hits.Load())
	}
	if strings.Contains(h.logs.String(), "finding opened") {
		t.Errorf("a cycle out of time opened findings:\n%s", h.logs.String())
	}
}

// W12: a block is taken for the unit it names. An answer in another order,
// or under another name, is not read by position.
func TestW12_ABlockIsHeldToTheNameAsked(t *testing.T) {
	h := newHost(t)
	h.start(unitRow("a", "enabled") + unitRow("b", "enabled") + unitRow("alias", "enabled"))
	h.units["a.service"], h.units["b.service"] = running, crashed
	swapped := running
	swapped.id = "real.service"
	h.units["alias.service"] = swapped
	rows := h.cycle()
	h.want(rows, "west/unit/a", statePresent)
	h.want(rows, "west/unit/b", stateMissing)
	h.want(rows, "west/unit/alias", stateUnknown, "another name")

	h = newHost(t)
	h.start(unitRow("a", "enabled") + unitRow("b", "enabled"))
	h.garbled = "Id=b.service\nLoadState=loaded\nActiveState=active\nSubState=running\nUnitFileState=enabled\nResult=success\nNRestarts=0\n\n" +
		"Id=a.service\nLoadState=loaded\nActiveState=failed\nSubState=failed\nUnitFileState=enabled\nResult=exit-code\nNRestarts=0\n"
	rows = h.cycle()
	if rows["west/unit/a"].State == statePresent || rows["west/unit/b"].State == stateMissing {
		t.Errorf("an answer in another order was read by position: a %s, b %s", rows["west/unit/a"].State, rows["west/unit/b"].State)
	}
}

// W12: a bare template cannot run, and systemd fails the whole call over one.
func TestW12_ABareTemplateIsRefusedAtTheStart(t *testing.T) {
	h := newHost(t)
	for _, name := range []string{"x@.timer", "x@.service"} {
		kind := map[bool]string{true: "timer", false: "unit"}[strings.HasSuffix(name, ".timer")]
		it := item{row: testRow(kind, name)}
		if err := route(&it, h.config()); err == nil || !strings.Contains(err.Error(), "template") {
			t.Errorf("route(%s): %v, want a refusal", name, err)
		}
	}
}

// W13: a /ready that is down two looks of every three never has three in a
// row. It is not known for longer than its window, and that is missing.
func TestW13_AReadyThatFlapsIsFound(t *testing.T) {
	h := newHost(t)
	s := newSite(t, nil)
	h.start(readyRow("svc", s.URL, ""))
	seen := map[string]int{}
	for i := range 60 {
		if i%3 == 2 {
			s.answer(200, "")
		} else {
			s.answer(503, "wotan down")
		}
		seen[h.cycle()["west/ready/svc"].State]++
		h.tick(time.Minute)
	}
	if seen[stateMissing] < 50 || seen[statePresent] > 2 {
		t.Errorf("60 looks, down two of every three: %v, want it found after its window and held", seen)
	}
	if n := strings.Count(h.logs.String(), "finding opened"); n != 1 {
		t.Errorf("%d findings opened for one flapping service", n)
	}
	// One that comes back and stays is present again.
	s.answer(200, "")
	h.cycle()
	h.tick(time.Minute)
	h.want(h.cycle(), "west/ready/svc", statePresent)
}

// W14: a registry or a setting that does not hold is a fault no restart
// mends: its own exit code, which the unit does not restart on.
func TestW14_WhatNoRestartMendsHasItsOwnExitCode(t *testing.T) {
	h := newHost(t)
	h.write("registry.yaml", testHead+unitRow("app", "enabled")+h.fileRow("LATEST", ""), 0)
	h.write("sources.yaml", testSources, 0)
	if code, _, errout := call(append([]string{"run", "--once"}, h.args("--file-roots", "")...)...); code != 3 || !strings.Contains(errout, "west/file/LATEST") {
		t.Errorf("a row that cannot be judged: exit %d, want 3: %s", code, errout)
	}
	if code, _, _ := call(append([]string{"run", "--once"}, h.args("--registry", h.path("gone.yaml"))...)...); code != 3 {
		t.Errorf("a registry that is not there: exit %d, want 3", code)
	}
	h.write("bad.yaml", "schema: x\n", 0)
	if code, _, _ := call(append([]string{"run", "--once"}, h.args("--registry", h.path("bad.yaml"))...)...); code != 3 {
		t.Errorf("a registry that does not hold: exit %d, want 3", code)
	}
	if code, _, _ := call(append([]string{"run", "--once"}, h.args("--ca", h.path("gone.pem"))...)...); code != 3 {
		t.Errorf("a CA that is not there: exit %d, want 3", code)
	}
	unit, err := os.ReadFile("../../deploy/systemd/unheaded-warden.service")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(unit), "\nRestartPreventExitStatus=2 3\n") {
		t.Error("the unit restarts on a fault no restart mends")
	}
}

// W2: one row's read can never stall the cycle. A stat that hangs (a dead
// mount) is left behind after --read-timeout: its row is cut and says so,
// every other row is judged, the rows under the same root are cut at once
// and not each after a wait of its own, and the read is not begun again
// while it still hangs.
func TestW2_AReadThatHangsCutsItsRowOnly(t *testing.T) {
	h := newHost(t)
	h.start(h.fileRow("a", "")+h.fileRow("b", "")+h.fileRow("c", "")+unitRow("app", "enabled")+containerRow("up"), "--read-timeout", "300ms")
	h.units["app.service"] = running
	h.containers(ctr("up", "running", 0, 0))
	for _, n := range []string{"a", "b", "c"} {
		h.write("files/"+n, "x", time.Minute)
	}
	release := make(chan struct{})
	var begun atomic.Int64
	h.w.stat = func(root, rel string) (fs.FileInfo, error) {
		begun.Add(1)
		<-release
		return statIn(root, rel)
	}
	start := time.Now()
	rows := h.cycle()
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("three rows on a mount that hangs held the cycle for %s, want one read's time", d)
	}
	for _, n := range []string{"a", "b", "c"} {
		h.want(rows, "west/file/"+n, stateUnknown, "cut: reading the file did not end within 300ms")
	}
	h.want(rows, "west/unit/app", statePresent)
	h.want(rows, "west/container/up", statePresent)
	h.cycle()
	if n := begun.Load(); n != 1 {
		t.Errorf("%d reads begun on a mount that still hangs, want the one", n)
	}
	close(release) // the mount comes back
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if rows = h.cycle(); rows["west/file/a"].State == statePresent {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	h.want(rows, "west/file/a", statePresent)
	h.want(rows, "west/file/c", statePresent)

	// A textfile whose read hangs: its rows are cut, the others are judged.
	h = newHost(t)
	h.start(containerRow("up")+unitRow("app", "enabled")+row("unit", "chat", "match: chat.service\nboot: enabled\nmodule: zhen"), "--read-timeout", "300ms")
	h.units["app.service"] = running
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	h.w.readText = func(dir, name string, max int64) ([]byte, fs.FileInfo, error) {
		<-stop
		return nil, nil, os.ErrDeadlineExceeded
	}
	rows = h.cycle()
	h.want(rows, "west/container/up", stateUnknown, "cut: reading host_state.prom")
	h.want(rows, "west/unit/app", statePresent)
	h.want(rows, "west/unit/chat", stateMissing) // a switch whose read hangs says nothing: the module's rows are owed
}

// What the review's mutants passed through, each with the test it lacked.
func TestReview_ChecksThatHadNoTestOfTheirOwn(t *testing.T) {
	h := newHost(t)
	// R53, R86: never through a proxy, and a new connection each time.
	f, err := newFetcher(h.config())
	if err != nil {
		t.Fatal(err)
	}
	if tr := f.transport(""); tr.Proxy != nil || !tr.DisableKeepAlives || tr.MaxResponseHeaderBytes != maxHeader {
		t.Errorf("the transport: proxy set %v, connections kept %v, header bound %d", tr.Proxy != nil, !tr.DisableKeepAlives, tr.MaxResponseHeaderBytes)
	}
	var conns atomic.Int64
	counted := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	counted.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			conns.Add(1)
		}
	}
	counted.Start()
	t.Cleanup(counted.Close)
	for range 3 {
		f.get(context.Background(), fetch{url: counted.URL + "/", read: readNothing}, nil)
	}
	if conns.Load() != 3 {
		t.Errorf("%d connections for three requests: an old connection proves nothing about now", conns.Load())
	}
	s := newSite(t, nil)
	// R87: of a refusal no more than its first kilobyte is read.
	s.answer(503, strings.Repeat("wotan down ", 4096))
	if a := f.get(context.Background(), fetch{url: s.URL + "/ready", read: readWhy}, nil); a.status != 503 || len(a.why) != maxWhy {
		t.Errorf("a refusal of 45 kB: %d bytes kept, want %d", len(a.why), maxWhy)
	}
	// R58: the relay's address is a setting, and may carry no credential either.
	for _, bad := range []string{"http://someone@127.0.0.1:9599/metrics", "http://127.0.0.1:9599/metrics?token=x", "ftp://127.0.0.1:9599/metrics", "http://localhost:9599/metrics", "http://127.0.0.1/metrics"} {
		if err := h.try(unitRow("app", "enabled"), "--relay-metrics", bad); err == nil || !strings.Contains(err.Error(), "pihole/log-source/dns") {
			t.Errorf("--relay-metrics %s: %v, want the row that needs it refused", bad, err)
		}
	}
	// R41b: a unit of the operator's own manager, from the user-units file.
	userUnit := func(n, boot string) string { return row("unit", n, "match: "+n+".service\nscope: user\nboot: "+boot) }
	h = newHost(t)
	h.start(userUnit("up", "enabled") + userUnit("failed", "enabled") + userUnit("down", "enabled") + userUnit("gone", "enabled") + userUnit("half", "enabled") + userUnit("byhand", "manual") + userUnit("never", "manual"))
	var b strings.Builder
	for n, v := range map[string][2]int{"up": {0, 1}, "failed": {1, 0}, "down": {0, 0}, "byhand": {0, 0}} {
		fmt.Fprintf(&b, "unheaded_user_unit_failed{unit=\"%s.service\"} %d\nunheaded_user_unit_active{unit=\"%s.service\"} %d\n", n, v[0], n, v[1])
	}
	b.WriteString("unheaded_user_unit_failed{unit=\"half.service\"} 0\n")
	h.write("textfile/user_units_1000.prom", b.String(), time.Minute)
	rows := h.cycle()
	h.want(rows, "west/unit/up", statePresent)
	h.want(rows, "west/unit/failed", stateMissing, "failed")
	h.want(rows, "west/unit/down", stateMissing, "not active")
	h.want(rows, "west/unit/gone", stateMissing, "no such unit loaded")
	h.want(rows, "west/unit/half", stateUnknown, "does not say whether it is active")
	h.want(rows, "west/unit/byhand", stateManual)
	h.want(rows, "west/unit/never", stateManual)
	if len(h.calls) != 0 {
		t.Errorf("systemctl was asked about a user's units: %q", h.calls)
	}
}

// W11: a request that the end of the cycle cuts short was not answered "no":
// before the headers or in the middle of the body, it is cut, and its row is
// not known.
func TestW11_ARequestTheCycleCutIsNotNoAnswer(t *testing.T) {
	h := newHost(t)
	release := make(chan struct{})
	silent, half := newSite(t, nil), newSite(t, nil)
	t.Cleanup(func() { close(release) })
	silent.handler = func(http.ResponseWriter, *http.Request) { <-release }
	half.handler = func(rw http.ResponseWriter, _ *http.Request) {
		_, _ = rw.Write([]byte("up 1\n"))
		rw.(http.Flusher).Flush()
		<-release
	}
	f, err := newFetcher(h.config("--http-timeout", "20s"))
	if err != nil {
		t.Fatal(err)
	}
	for name, url := range map[string]string{"before the headers": silent.URL, "in the middle of the body": half.URL} {
		cycle, end := context.WithTimeout(context.Background(), 300*time.Millisecond)
		a := f.get(cycle, fetch{url: url + "/metrics", read: readMetrics}, nil)
		end()
		if !a.cut || a.err != "" {
			t.Errorf("%s: %+v, want it cut and no answer claimed", name, a)
		}
	}
	// The request's own timeout is an answer: "none in time".
	g, _ := newFetcher(h.config("--http-timeout", "300ms"))
	if a := g.get(context.Background(), fetch{url: silent.URL + "/metrics", read: readMetrics}, nil); a.cut || !strings.Contains(a.err, "no answer within 300ms") {
		t.Errorf("a request past its own timeout: %+v", a)
	}
	if a := g.get(context.Background(), fetch{url: half.URL + "/metrics", read: readMetrics}, nil); a.cut || !strings.Contains(a.err, "did not end within 300ms") {
		t.Errorf("a body past the request's own timeout: %+v", a)
	}
}

// Where a file says one thing twice and differently, the worse reading
// holds: for a gauge of "it runs" the smaller value, for a module's switch
// "on", which leaves its rows owed.
func TestReview_SaidTwiceTheWorseHolds(t *testing.T) {
	h := newHost(t)
	h.start(containerRow("up") + userTimerRow("ok", "cadence: 30m") + row("unit", "chat", "match: chat.service\nboot: enabled\nmodule: zhen"))
	h.write("textfile/host_state.prom", ctr("up", "running", 0, 0)+"unheaded_host_state_docker_ok 1\nunheaded_host_state_docker_ok 0\n", time.Minute)
	h.write("textfile/user_units_1000.prom", fmt.Sprintf("unheaded_user_unit_failed{unit=\"ok.timer\"} 0\nunheaded_user_unit_active{unit=\"ok.timer\",uid=\"1\"} 1\nunheaded_user_unit_active{unit=\"ok.timer\",uid=\"2\"} 0\nunheaded_user_timer_last_trigger_timestamp_seconds{unit=\"ok.timer\"} %d\n", t0-60), time.Minute)
	h.write("textfile/module_zhen.prom", "unheaded_module_enabled{module=\"zhen\"} 0\nunheaded_module_enabled{module=\"zhen\"} 1\n", time.Minute)
	rows := h.cycle()
	h.want(rows, "west/container/up", stateUnknown, "docker did not answer")
	h.want(rows, "west/timer/ok", stateMissing, "not active")
	h.want(rows, "west/unit/chat", stateMissing) // a switch that says on and off is no "off"
	h.write("textfile/module_zhen.prom", "unheaded_module_enabled{module=\"zhen\"} NaN\n", time.Minute)
	h.want(h.cycle(), "west/unit/chat", stateMissing)
	h.write("textfile/module_zhen.prom", "unheaded_module_enabled{module=\"zhen\"} 0\nunheaded_module_enabled{module=\"zhen\"} 0\n", time.Minute)
	h.want(h.cycle(), "west/unit/chat", stateOff)
}
