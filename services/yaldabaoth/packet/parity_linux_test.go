// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

//go:build linux

package packet

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
)

// The STATS keys, the hop-id key and the mark are the kernel program's own.
// A mark that differed would send no packet to the netem band.
func TestConstants_MatchTheKernelProgram(t *testing.T) {
	src, err := os.ReadFile("../../../ebpf/yaldabaoth-ebpf/src/main.rs")
	if err != nil {
		t.Fatal(err)
	}
	rust := map[string]uint32{}
	for _, m := range regexp.MustCompile(`(?m)^(?:pub )?const (STAT_\w+|CFG_HOP_ID|CHAOS_SKB_MARK): u32 = (\w+);`).FindAllStringSubmatch(string(src), -1) {
		v, err := strconv.ParseUint(m[2], 0, 32)
		if err != nil {
			t.Fatalf("%s: %v", m[1], err)
		}
		rust[m[1]] = uint32(v)
	}
	want := map[string]uint32{
		"CHAOS_SKB_MARK": Mark, "CFG_HOP_ID": CfgHopID,
		"STAT_PACKETS_TOTAL": StatPacketsTotal, "STAT_PACKETS_IPV6": StatPacketsIPv6, "STAT_PACKETS_HBH": StatPacketsHbH,
		"STAT_TARGETS_HIT": StatTargetsHit, "STAT_MODE_BIT_FLIP": StatModeBitFlip, "STAT_MODE_DELAY": StatModeDelay,
		"STAT_MODE_DUPLICATE": StatModeDuplicate, "STAT_MODE_TRUNCATE": StatModeTruncate, "STAT_MODE_MARKER": StatModeMarker,
		"STAT_EVENTS_SENT": StatEventsSent, "STAT_EVENTS_DROPPED": StatEventsDropped, "STAT_CLONE_FAILED": StatCloneFailed,
	}
	for name, v := range want {
		if got, ok := rust[name]; !ok || got != v {
			t.Errorf("%s: Rust %#x (found %v), Go %#x", name, got, ok, v)
		}
	}
	for name := range rust {
		if _, ok := want[name]; !ok {
			t.Errorf("Rust has %s, Go does not", name)
		}
	}
}

// fakeTC is a tc that prints out and exits with code.
func fakeTC(t *testing.T, out string, code int) *LinuxBackend {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "out"), []byte(out), 0o600); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "tc")
	script := "#!/bin/sh\ncat '" + filepath.Join(dir, "out") + "'\nexit " + strconv.Itoa(code) + "\n"
	if err := os.WriteFile(p, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return &LinuxBackend{TCPath: p}
}

// A qdisc that is already gone is ErrNotFound, which a revert takes as done;
// any other failure of tc is a failed revert.
func TestTC_TellsGoneFromFailed(t *testing.T) {
	del := TCRevertArgv("steel1-h")
	if err := fakeTC(t, "", 0).TC(context.Background(), del); err != nil {
		t.Errorf("success: %v", err)
	}
	for _, text := range []string{"Error: Cannot delete qdisc with handle of zero.", "RTNETLINK answers: No such file or directory",
		`Cannot find device "steel1-h"`, "Error: Invalid handle."} {
		if err := fakeTC(t, text, 2).TC(context.Background(), del); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v, want ErrNotFound", text, err)
		}
	}
	if err := fakeTC(t, "RTNETLINK answers: Operation not permitted", 2).TC(context.Background(), del); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("not permitted: %v, want a failure that is not ErrNotFound", err)
	}
	if err := fakeTC(t, "", 0).TC(context.Background(), []string{"rm", "x"}); err == nil {
		t.Error("ran an argv that is not tc's")
	}
}

func TestRootQdisc(t *testing.T) {
	for name, c := range map[string]struct {
		out     string
		code    int
		has, ok bool
	}{
		"ours":              {"qdisc prio c4a0: root refcnt 2 bands 3 priomap 1 2 2\nqdisc netem c4a3: parent c4a0:3 limit 1000\n", 0, true, true},
		"the kernel's own":  {"qdisc noqueue 0: root refcnt 2\n", 0, false, true},
		"somebody's prio":   {"qdisc prio 1: root refcnt 2 bands 3\n", 0, false, true},
		"no such interface": {"Cannot find device \"steel1-h\"\n", 1, false, true},
		"tc cannot say":     {"Operation not permitted\n", 1, false, false},
	} {
		has, err := fakeTC(t, c.out, c.code).RootQdisc(context.Background(), "steel1-h")
		if has != c.has || (err == nil) != c.ok {
			t.Errorf("%s: %v, %v", name, has, err)
		}
	}
}
