// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func (h *host) fileRow(name, rest string) string {
	return row("file", name, "match: "+h.path("files/"+name)+"\ncadence: 1d\nproduced_by: backup.service\n"+rest)
}

// Step 91: missing, too old, smaller than min_volume.
func TestFile(t *testing.T) {
	h := newHost(t)
	h.start(h.fileRow("fresh", "min_volume: 10") + h.fileRow("gone", "") + h.fileRow("old", "") + h.fileRow("small", "min_volume: 10") + h.fileRow("dir", "") + h.fileRow("ahead", ""))
	h.write("files/fresh", "0123456789", time.Hour)
	h.write("files/old", "x", 26*time.Hour+time.Minute) // a daily file may be 26h old
	h.write("files/small", "012345678", time.Hour)
	h.write("files/ahead", "x", -time.Hour)
	if err := os.Mkdir(h.path("files/dir"), 0o750); err != nil {
		t.Fatal(err)
	}
	rows := h.cycle()
	h.want(rows, "west/file/fresh", statePresent)
	h.want(rows, "west/file/gone", stateMissing, "not there")
	h.want(rows, "west/file/old", stateMissing, "written 26h ago", "26h old")
	h.want(rows, "west/file/small", stateMissing, "9 bytes", "fewer than 10")
	h.want(rows, "west/file/dir", stateMissing, "not a regular file")
	// A file from time to come would never grow old: its age is not known.
	h.want(rows, "west/file/ahead", stateUnknown, "in time to come")
}

// Step 91: a relative path and a path with ".." never get past the registry;
// a path outside the roots, and a link that leaves them, are refused when the
// warden starts. With no root at all no file row can be judged.
func TestFileOutsideTheRootsIsRefusedAtStart(t *testing.T) {
	h := newHost(t)
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	file := func(name, match string) string {
		return row("file", name, "match: "+match+"\ncadence: 1d\nproduced_by: backup.service")
	}
	err := h.try(file("elsewhere", outside))
	if err == nil || !strings.Contains(err.Error(), "west/file/elsewhere") || !strings.Contains(err.Error(), "under none of the file roots") {
		t.Errorf("a path outside the roots: %v", err)
	}
	if err := os.Symlink(outside, h.path("files/link")); err != nil {
		t.Fatal(err)
	}
	if err := h.try(file("link", h.path("files/link"))); err == nil || !strings.Contains(err.Error(), "a link that leaves its root") {
		t.Errorf("a link that leaves the roots: %v", err)
	}
	if err := os.Symlink(filepath.Dir(outside), h.path("files/dirlink")); err != nil {
		t.Fatal(err)
	}
	if err := h.try(file("dirlink", h.path("files/dirlink/secret"))); err == nil || !strings.Contains(err.Error(), "a link that leaves its root") {
		t.Errorf("a directory link that leaves the roots: %v", err)
	}
	// A relative link that stays inside is a file like any other; an absolute
	// one is not followed, wherever it leads.
	h.write("files/real", "x", time.Hour)
	if err := os.Symlink("real", h.path("files/inside")); err != nil {
		t.Fatal(err)
	}
	h.start(file("inside", h.path("files/inside")))
	h.want(h.cycle(), "west/file/inside", statePresent)
	if err := os.Symlink(h.path("files/real"), h.path("files/absolute")); err != nil {
		t.Fatal(err)
	}
	if err := h.try(file("absolute", h.path("files/absolute"))); err == nil || !strings.Contains(err.Error(), "not relative") {
		t.Errorf("an absolute link: %v", err)
	}
	if err := h.try(file("any", h.path("files/real")), "--file-roots", ""); err == nil || !strings.Contains(err.Error(), "under none of the file roots") {
		t.Errorf("no root at all: %v", err)
	}
	for _, p := range []string{"relative/file", "/a/../etc/shadow", "/a//b", "/"} {
		if _, _, err := inRoots(p, []string{"/a", "/"}); err == nil {
			t.Errorf("inRoots took %q", p)
		}
	}
	for _, r := range []string{"/", "relative", "/a/../b", "/a/"} {
		var errout strings.Builder
		if _, code, exit := parseRun(h.args("--file-roots", r), os.Stdout, &errout); !exit || code != 2 {
			t.Errorf("--file-roots %q was taken", r)
		}
	}
}

// A link put in place after the start, leading out of the root, is not
// followed: the file is opened through its root every cycle.
func TestFileLinkSwappedInLaterIsNotFollowed(t *testing.T) {
	h := newHost(t)
	h.start(h.fileRow("latest", ""))
	h.write("files/latest", "x", time.Hour)
	h.want(h.cycle(), "west/file/latest", statePresent)
	outside := filepath.Join(t.TempDir(), "fresh")
	if err := os.WriteFile(outside, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(h.path("files/latest")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, h.path("files/latest")); err != nil {
		t.Fatal(err)
	}
	h.want(h.cycle(), "west/file/latest", stateUnknown, "cannot be read")
}

const hostStateHead = "# HELP unheaded_container_running 1 if the compose container is running\n# TYPE unheaded_container_running gauge\n"

func containerRow(name string) string {
	return row("container", name, "match: "+name+"\nboot: enabled")
}

// Step 91: a container not running is missing; the file older than five
// minutes makes every container row unknown. The Docker socket is never
// opened: the file is all there is.
func TestContainer(t *testing.T) {
	h := newHost(t)
	h.start(containerRow("up") + containerRow("exited") + containerRow("removed") + containerRow("twice"))
	state := hostStateHead + `unheaded_container_running{name="up",project="p",service="s"} 1
unheaded_container_exit_code{name="up"} 0
unheaded_container_running{name="exited",project="p",service="s"} 0
unheaded_container_exit_code{name="exited"} 137
unheaded_container_running{name="twice",project="p",service="s"} 1
unheaded_container_running{name="twice",project="q",service="s"} 0
unheaded_host_state_docker_ok 1
`
	h.write("textfile/host_state.prom", state, time.Minute)
	rows := h.cycle()
	h.want(rows, "west/container/up", statePresent)
	h.want(rows, "west/container/exited", stateMissing, "not running")
	h.want(rows, "west/container/removed", stateMissing, "no such container")
	h.want(rows, "west/container/twice", stateMissing) // said twice and differently: the worse one holds

	h.write("textfile/host_state.prom", state, 5*time.Minute+time.Second)
	rows = h.cycle()
	h.want(rows, "west/container/up", stateUnknown, "host_state.prom was written 5m ago")
	// What was missing stays an open finding while the file is old.
	h.want(rows, "west/container/exited", stateMissing, "now cannot be read")
}

// What the warden reads of another writer's file is capped and strict.
func TestContainerFileIsCappedAndStrict(t *testing.T) {
	good := hostStateHead + "unheaded_container_running{name=\"up\"} 1\nunheaded_host_state_docker_ok 1\n"
	for name, c := range map[string]struct {
		text  string
		words string
	}{
		"not there":        {"", "is not there"},
		"docker is down":   {hostStateHead + "unheaded_host_state_docker_ok 0\n", "docker did not answer"},
		"a line that lies": {good + "unheaded_container_running{name=\"up\"} 1 trailing words\n", "lines that are no samples"},
		"a torn line":      {good + "unheaded_container_running{name=\"up", "lines that are no samples"},
		"over the cap":     {good + strings.Repeat("# padding padding padding padding\n", 40000), "larger than 1048576 bytes"},
	} {
		h := newHost(t)
		h.start(containerRow("up"))
		if c.text != "" {
			h.write("textfile/host_state.prom", c.text, time.Minute)
		}
		if o := h.cycle()["west/container/up"]; o.State != stateUnknown || !strings.Contains(o.Reason, c.words) {
			t.Errorf("%s: %s (%s), want unknown, %q", name, o.State, o.Reason, c.words)
		}
	}
	// A link in the textfile directory is not followed out of it.
	h := newHost(t)
	h.start(containerRow("up"))
	outside := filepath.Join(t.TempDir(), "host_state.prom")
	if err := os.WriteFile(outside, []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, h.path("textfile/host_state.prom")); err != nil {
		t.Fatal(err)
	}
	h.want(h.cycle(), "west/container/up", stateUnknown, "cannot be read")
}

// An LXD container runs while its cgroup is there.
func TestLXDContainer(t *testing.T) {
	h := newHost(t)
	h.start(row("container", "pihole", "match: pihole\nruntime: lxd\nboot: enabled\noutside: made by hand in LXD") +
		row("container", "other", "match: other\nruntime: lxd\nboot: enabled\noutside: made by hand in LXD"))
	if err := os.Mkdir(h.path("cgroup/lxc.payload.pihole"), 0o750); err != nil {
		t.Fatal(err)
	}
	rows := h.cycle()
	h.want(rows, "west/container/pihole", statePresent)
	h.want(rows, "west/container/other", stateMissing, "no cgroup")
}

func userTimerRow(name, rest string) string {
	return row("timer", name, "match: "+name+".timer\nscope: user\n"+rest)
}

// Step 91: the operator's user-units textfile is read the same way, for
// user timers.
func TestUserTimer(t *testing.T) {
	h := newHost(t)
	h.start(userTimerRow("ok", "cadence: 30m") + userTimerRow("failed", "cadence: 30m") + userTimerRow("stopped", "cadence: 30m") +
		userTimerRow("old", "cadence: 30m") + userTimerRow("jobfailed", "cadence: 30m") + userTimerRow("unloaded", "cadence: 30m") + userTimerRow("half", "cadence: 30m"))
	var b strings.Builder
	line := func(format string, a ...any) { b.WriteString(fmt.Sprintf(format, a...) + "\n") }
	for _, n := range []string{"ok", "failed", "stopped", "old", "jobfailed"} {
		failed, active, trigger := 0, 1, t0-60
		switch n {
		case "failed":
			failed, active = 1, 0
		case "stopped":
			active = 0
		case "old":
			trigger = t0 - 61*60
		}
		line(`unheaded_user_unit_failed{uid="1000",unit="%s.timer"} %d`, n, failed)
		line(`unheaded_user_unit_active{uid="1000",unit="%s.timer"} %d`, n, active)
		line(`unheaded_user_timer_last_trigger_timestamp_seconds{uid="1000",unit="%s.timer"} %d`, n, trigger)
	}
	line(`unheaded_user_unit_failed{uid="1000",unit="jobfailed.service"} 1`)
	line(`unheaded_user_unit_failed{uid="1000",unit="half.timer"} 0`) // the script before it knew the two new series
	line(`unheaded_user_units_last_run_timestamp_seconds{uid="1000"} %d`, t0)
	h.write("textfile/user_units_1000.prom", b.String(), time.Minute)
	rows := h.cycle()
	h.want(rows, "west/timer/ok", statePresent)
	h.want(rows, "west/timer/failed", stateMissing, "the timer failed")
	h.want(rows, "west/timer/stopped", stateMissing, "not active")
	h.want(rows, "west/timer/old", stateMissing, "no run for 61m")
	h.want(rows, "west/timer/jobfailed", stateMissing, "its last run failed")
	h.want(rows, "west/timer/unloaded", stateMissing, "no such timer loaded")
	h.want(rows, "west/timer/half", stateUnknown, "does not say")
	if len(h.calls) != 0 {
		t.Errorf("systemctl was asked about a user's units: %q", h.calls)
	}

	h.write("textfile/user_units_1000.prom", b.String(), 31*time.Minute)
	h.want(h.cycle(), "west/timer/ok", stateUnknown, "user_units_1000.prom was written 31m ago")

	// With no user-units file set, a user unit's row cannot be judged: refused.
	if err := h.try(userTimerRow("ok", "cadence: 30m"), "--user-units", ""); err == nil || !strings.Contains(err.Error(), "west/timer/ok") {
		t.Errorf("a user timer with no user-units file: %v", err)
	}
}

// A module's rows are owed only while its switch is on. Only a switch that
// says off takes them away: no file, or one that says nothing, leaves them
// owed.
func TestModuleSwitch(t *testing.T) {
	h := newHost(t)
	h.start(row("unit", "chat", "match: chat.service\nboot: enabled\nmodule: zhen") + unitRow("app", "enabled"))
	h.units["app.service"] = running
	h.want(h.cycle(), "west/unit/chat", stateMissing) // no file: owed
	h.write("textfile/module_zhen.prom", "garbage\n", 0)
	h.want(h.cycle(), "west/unit/chat", stateMissing)
	h.write("textfile/module_zhen.prom", "unheaded_module_enabled{module=\"zhen\"} 1\n", 0)
	h.want(h.cycle(), "west/unit/chat", stateMissing)
	h.logs.Reset()
	h.write("textfile/module_zhen.prom", "unheaded_module_enabled{module=\"zhen\"} 0\n", 0)
	rows := h.cycle()
	h.want(rows, "west/unit/chat", stateOff, "switch of module zhen is off")
	h.want(rows, "west/unit/app", statePresent)
	if n := strings.Count(h.logs.String(), "finding cleared"); n != 1 {
		t.Errorf("%d lines for the finding that the switch closed, want 1:\n%s", n, h.logs.String())
	}
	// Another module's switch says nothing about this one.
	h.write("textfile/module_zhen.prom", "unheaded_module_enabled{module=\"other\"} 0\n", 0)
	h.want(h.cycle(), "west/unit/chat", stateMissing)
}

func TestProcBoot(t *testing.T) {
	id, booted, err := procBoot("/proc")
	if err != nil || !bootIDRe.MatchString(id) || booted < 1_000_000_000 || booted > time.Now().Unix() {
		t.Errorf("this host's boot: %q %d %v", id, booted, err)
	}
	dir := t.TempDir()
	if _, _, err := procBoot(dir); err == nil {
		t.Error("an empty proc gave a boot")
	}
	h := newHost(t)
	h.write("proc/sys/kernel/random/boot_id", "not-a-boot-id\n", 0)
	h.write("proc/stat", "cpu 1 2 3\nbtime 1798034305\n", 0)
	if _, _, err := procBoot(h.path("proc")); err == nil {
		t.Error("a boot id that is none was taken")
	}
	h.write("proc/sys/kernel/random/boot_id", "c5d05db2-19ec-437f-a21c-f5c4e12915f9\n", 0)
	if id, booted, err := procBoot(h.path("proc")); err != nil || id != "c5d05db2-19ec-437f-a21c-f5c4e12915f9" || booted != 1798034305 {
		t.Errorf("%q %d %v", id, booted, err)
	}
	h.write("proc/stat", "cpu 1 2 3\n", 0)
	if _, _, err := procBoot(h.path("proc")); err == nil {
		t.Error("a stat with no btime gave a boot")
	}
}

// Without this boot's id and time the hours up cannot be counted: a row
// that needs them is unknown, never present.
func TestNoBootInfoIsUnknown(t *testing.T) {
	h := newHost(t)
	h.start(timerRow("often", "cadence: 15m") + unitRow("app", "enabled"))
	h.timer("often", t0-60)
	h.units["app.service"] = running
	h.w.bootInfo = func() (string, int64, error) { return "", 0, os.ErrNotExist }
	rows := h.cycle()
	h.want(rows, "west/timer/often", stateUnknown, "boot")
	h.want(rows, "west/unit/app", statePresent)
}

// Every writer of the textfile directory may replace any file in it, and
// none can give a file to another account. A file that is not its own
// writer's is not believed: a forged host_state.prom does not make containers
// run, and a forged switch does not take a module's rows away.
func TestTextfileOfAnotherAccountIsNotBelieved(t *testing.T) {
	notMe := strconv.Itoa(os.Getuid() + 1)
	h := newHost(t)
	rows := containerRow("up") + userTimerRow("ok", "cadence: 30m") + row("unit", "chat", "match: chat.service\nboot: enabled\nmodule: zhen")
	plant := func() {
		h.write("textfile/host_state.prom", "unheaded_container_running{name=\"up\"} 1\nunheaded_host_state_docker_ok 1\n", time.Minute)
		h.write("textfile/user_units_1000.prom", fmt.Sprintf("unheaded_user_unit_failed{unit=\"ok.timer\"} 0\nunheaded_user_unit_active{unit=\"ok.timer\"} 1\nunheaded_user_timer_last_trigger_timestamp_seconds{unit=\"ok.timer\"} %d\n", t0-60), time.Minute)
		h.write("textfile/module_zhen.prom", "unheaded_module_enabled{module=\"zhen\"} 0\n", time.Minute)
	}
	h.start(rows)
	plant()
	got := h.cycle()
	h.want(got, "west/container/up", statePresent)
	h.want(got, "west/timer/ok", statePresent)
	h.want(got, "west/unit/chat", stateOff)

	h = newHost(t)
	h.start(rows, "--host-state-uid", notMe, "--user-units-uid", notMe, "--modules-uid", notMe)
	plant()
	got = h.cycle()
	h.want(got, "west/container/up", stateUnknown, "host_state.prom is not owned by uid "+notMe)
	h.want(got, "west/timer/ok", stateUnknown, "user_units_1000.prom is not owned by uid "+notMe)
	h.want(got, "west/unit/chat", stateMissing) // the switch is not believed: the row is owed

	// The defaults are the accounts that write these files on a host.
	cfg := h.config("--host-state-uid", "0")
	var errout strings.Builder
	def, _, _ := parseRun([]string{"--state-dir", h.path("state")}, nil, &errout)
	if cfg.hostStateUID != 0 || def.hostStateUID != 0 || def.userUnitsUID != 1000 || def.modulesUID != 16716 {
		t.Errorf("owners: %d %d %d", def.hostStateUID, def.userUnitsUID, def.modulesUID)
	}
	for _, bad := range []string{"root", "-1", "4294967295", ""} {
		if _, code, exit := parseRun(h.args("--host-state-uid", bad), nil, &errout); !exit || code != 2 {
			t.Errorf("--host-state-uid %q was taken", bad)
		}
	}
}
