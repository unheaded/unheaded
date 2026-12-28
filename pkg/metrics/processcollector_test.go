// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

//go:build linux

package metrics

import (
	"bytes"
	"maps"
	"math"
	"os"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"
)

func gatherOurProcess(t *testing.T, namespace string) map[string]*family {
	t.Helper()
	reg := NewRegistry()
	if err := NewProcessCollector(namespace).Register(reg); err != nil {
		t.Fatalf("register: %v", err)
	}
	var buf bytes.Buffer
	if err := reg.Gather(&buf); err != nil {
		t.Fatalf("gather: %v", err)
	}
	return parseExposition(t, buf.String())
}

// Pinned without client_golang so it outlives the parity test (ADR-094 step 6).
func TestProcessCollector_PublishesTheClientGolangNames(t *testing.T) {
	want := map[string]string{
		"process_cpu_seconds_total":        "counter",
		"process_max_fds":                  "gauge",
		"process_open_fds":                 "gauge",
		"process_resident_memory_bytes":    "gauge",
		"process_start_time_seconds":       "gauge",
		"process_virtual_memory_bytes":     "gauge",
		"process_virtual_memory_max_bytes": "gauge",
	}
	got := gatherOurProcess(t, "")
	for name, typ := range want {
		f := got[name]
		if f == nil {
			t.Errorf("missing %s", name)
			continue
		}
		if f.typ != typ {
			t.Errorf("%s: type %s, want %s", name, f.typ, typ)
		}
		if len(f.samples) != 1 {
			t.Errorf("%s: %d samples, want 1", name, len(f.samples))
		}
	}
	if len(got) != len(want) {
		t.Errorf("%d families, want %d", len(got), len(want))
	}
}

// comm is attacker-influenced (prctl PR_SET_NAME, or just the binary name)
// and may contain spaces and ')'. Counting from the first ')' or splitting
// the line on spaces reads every later field from the wrong column.
func TestParseProcStat_CommWithParensAndSpaces(t *testing.T) {
	line := "4242 (evil) (x y) S 1 4242 4242 0 -1 4194560 100 0 0 0 " +
		"250 50 0 0 20 0 9 0 777 123456789 2048 18446744073709551615 1 1 0 0 0 0 0 0 0 0 0 0 17 3 0 0 0 0 0\n"
	st, err := parseProcStatBytes([]byte(line))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if st.utime != 250 || st.stime != 50 || st.starttime != 777 || st.vsize != 123456789 || st.rss != 2048 {
		t.Errorf("got %+v, want utime=250 stime=50 starttime=777 vsize=123456789 rss=2048", st)
	}
}

func TestParseProcStat_RejectsTruncated(t *testing.T) {
	for _, in := range []string{"", "1 (x", "1 (x) S 1 2 3", "1 (x) S 1 1 1 0 -1 0 0 0 0 0 NaN 0 0 0 20 0 1 0 5 6 7"} {
		if _, err := parseProcStatBytes([]byte(in)); err == nil {
			t.Errorf("%q: want error", in)
		}
	}
}

// A failed read omits the sample; it must not publish 0, which on a counter
// reads as a reset.
func TestOptionalMetric_OmitsSampleOnFailure(t *testing.T) {
	reg := NewRegistry()
	reg.MustRegister(&optionalMetric{
		desc: NewDesc("x_total", "x", TypeCounter, nil, nil),
		read: func() (float64, bool) { return 0, false },
	})
	var buf bytes.Buffer
	if err := reg.Gather(&buf); err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(buf.String(), "\n") {
		if strings.HasPrefix(line, "x_total") {
			t.Errorf("sample published on failed read: %q", line)
		}
	}
}

func TestProcessCollector_Namespace(t *testing.T) {
	got := gatherOurProcess(t, "svc")
	if got["svc_process_open_fds"] == nil {
		t.Errorf("want svc_process_open_fds, got families %v", keys(got))
	}
}

// Opening a descriptor must move process_open_fds by exactly one — the fast
// path's st_size and the fallback's count both have to mean "descriptors".
func TestProcessCollector_OpenFDsTracksDescriptors(t *testing.T) {
	n0, err := countOpenFDs()
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open("/proc/self/stat")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	n1, err := countOpenFDs()
	if err != nil {
		t.Fatal(err)
	}
	if n1 != n0+1 {
		t.Errorf("open_fds %g -> %g after one open, want +1", n0, n1)
	}
}

// The fallback runs only on kernels older than 6.2, so it is never reached
// here by accident. It must agree with the fast path.
func TestCountOpenFDs_FallbackAgreesWithFastPath(t *testing.T) {
	fi, err := os.Stat("/proc/self/fd")
	if err != nil || fi.Size() == 0 {
		t.Skip("kernel has no st_size fast path to compare against")
	}
	fast := float64(fi.Size())
	slow, err := countOpenFDsByReadDir()
	if err != nil {
		t.Fatal(err)
	}
	if slow != fast {
		t.Errorf("readdir path %g, st_size path %g", slow, fast)
	}
}

// Distinct values per input, so each unit conversion and field choice is
// visible. Live readings cannot do this; see deriveProcess.
func TestDeriveProcess_Units(t *testing.T) {
	st := procStat{utime: 250, stime: 50, vsize: 123456789, rss: 3}
	s := deriveProcess(st, 4096,
		syscall.Rlimit{Cur: 1024, Max: 524288},
		syscall.Rlimit{Cur: 1 << 33, Max: math.MaxUint64})
	cases := []struct {
		name      string
		got, want float64
	}{
		{"cpu_seconds (utime+stime)/100", s.cpuSeconds, 3},
		{"virtual_memory_bytes", s.virtualMem, 123456789},
		{"resident_memory_bytes rss*pagesize", s.residentMem, 3 * 4096},
		{"max_fds soft limit", s.maxFDs, 1024},
		{"virtual_memory_max_bytes soft limit", s.virtualMax, 1 << 33},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s = %g, want %g", c.name, c.got, c.want)
		}
	}
	if got := deriveProcess(st, 4096, syscall.Rlimit{}, syscall.Rlimit{Cur: math.MaxUint64}).virtualMax; got != 1.8446744073709552e+19 {
		t.Errorf("unlimited address space = %g, want 1.8446744073709552e+19 as client_golang publishes", got)
	}
}

func TestStartTime_BootTimePlusTicks(t *testing.T) {
	btime, err := parseBtime([]byte("cpu  1 2 3\nintr 5\nbtime 1790000000\nprocesses 9\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := startTime(btime, 12345); got != 1790000123.45 {
		t.Errorf("start time %f, want 1790000123.45", got)
	}
	if _, err := parseBtime([]byte("cpu 1\n")); err == nil {
		t.Error("missing btime: want error")
	}
}

// A unit with ProcSubset=pid (tyrin, wiki-server) hides /proc/stat, and with
// it btime. /proc/self/stat stays readable, so the start time must still be
// published: from the clocks.
func TestProcessStartTime_WithoutProcStat(t *testing.T) {
	want, err := processStartTime(os.ReadFile)
	if err != nil {
		t.Fatal(err)
	}
	hidden := func(path string) ([]byte, error) {
		if path == "/proc/stat" {
			return nil, os.ErrNotExist
		}
		return os.ReadFile(path)
	}
	got, err := processStartTime(hidden)
	if err != nil {
		t.Fatalf("/proc/stat hidden: %v; want the start time from the clocks", err)
	}
	// btime is whole seconds on both paths; they may differ by one when the
	// boot instant sits on a second's edge.
	if math.Abs(got-want) > 1 {
		t.Errorf("start time without /proc/stat %f, with it %f: want within 1 s", got, want)
	}
	// The alert rules compare it across scrapes. NewProcessCollector reads
	// it once; a second read here agrees all the same.
	again, err := processStartTime(hidden)
	if err != nil || math.Abs(again-got) > 1 {
		t.Errorf("second read %f (%v), first %f", again, err, got)
	}
}

// The rules compare the start time across scrapes with ==, so a process must
// publish one value for its whole life: the collector serves what it read at
// construction and never reads again. A recomputed value could move with the
// clock (an NTP step, the two clock reads of the fallback).
func TestProcessCollector_StartTimeIsReadOnce(t *testing.T) {
	pc := NewProcessCollector("")
	if pc.startTimeErr != nil {
		t.Skipf("no start time here: %v", pc.startTimeErr)
	}
	const pinned = 1234567890 // not this process's start: only a field read can publish it
	pc.startTime = pinned
	reg := NewRegistry()
	if err := pc.Register(reg); err != nil {
		t.Fatal(err)
	}
	for scrape := 1; scrape <= 2; scrape++ {
		var buf bytes.Buffer
		if err := reg.Gather(&buf); err != nil {
			t.Fatal(err)
		}
		f := parseExposition(t, buf.String())["process_start_time_seconds"]
		if f == nil || len(f.samples) != 1 {
			t.Fatalf("scrape %d: no single process_start_time_seconds sample", scrape)
		}
		for _, v := range f.samples {
			if v != pinned {
				t.Errorf("scrape %d: start time %f, want the value read at construction (%d)", scrape, v, pinned)
			}
		}
	}
}

// A /proc/stat that can be read but holds no usable btime line (a filtered
// or mocked proc) is the same case as a hidden one: the clocks answer.
func TestProcessStartTime_ProcStatWithoutBtime(t *testing.T) {
	want, err := processStartTime(os.ReadFile)
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"no btime line":      "cpu  1 2 3 4\nctxt 5\nprocesses 6\n",
		"empty":              "",
		"btime not a number": "cpu  1 2 3 4\nbtime soon\n",
	} {
		odd := func(path string) ([]byte, error) {
			if path == "/proc/stat" {
				return []byte(content), nil
			}
			return os.ReadFile(path)
		}
		got, err := processStartTime(odd)
		if err != nil {
			t.Errorf("%s: %v; want the start time from the clocks", name, err)
			continue
		}
		if math.Abs(got-want) > 1 {
			t.Errorf("%s: start time %f, with a whole /proc/stat %f: want within 1 s", name, got, want)
		}
	}
}

func TestClockBootTime_MatchesProcStat(t *testing.T) {
	data, err := os.ReadFile("/proc/stat")
	if err != nil {
		t.Skipf("no /proc/stat here: %v", err)
	}
	want, err := parseBtime(data)
	if err != nil {
		t.Fatal(err)
	}
	got, err := clockBootTime()
	if err != nil {
		t.Fatal(err)
	}
	if d := int64(got) - int64(want); d < -1 || d > 1 {
		t.Errorf("boot time from the clocks %d, /proc/stat btime %d", got, want)
	}
}

func TestProcessStartTime_SelfStatUnreadable(t *testing.T) {
	none := func(string) ([]byte, error) { return nil, os.ErrPermission }
	if _, err := processStartTime(none); err == nil {
		t.Error("/proc/self/stat unreadable: want error, no invented start time")
	}
}

func keys(m map[string]*family) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Each family serves its own field, and a reading that failed serves none:
// no 0 in place of a number nobody has.
func TestProcessCollector_EachFamilyServesItsField(t *testing.T) {
	pc := NewProcessCollector("")
	pc.ttl, pc.taken, pc.err = time.Hour, time.Now(), nil
	pc.snap = procSnapshot{cpuSeconds: 1, openFDs: 2, maxFDs: 3, virtualMem: 4, virtualMax: 5, residentMem: 6}
	pc.startTime, pc.startTimeErr = 7, nil
	reg := NewRegistry()
	if err := pc.Register(reg); err != nil {
		t.Fatal(err)
	}
	page := func() map[string]float64 {
		var buf bytes.Buffer
		if err := reg.Gather(&buf); err != nil {
			t.Fatal(err)
		}
		got := map[string]float64{}
		for _, f := range parseExposition(t, buf.String()) {
			for series, v := range f.samples {
				got[series] = v
			}
		}
		return got
	}
	want := map[string]float64{
		"process_cpu_seconds_total": 1, "process_open_fds": 2, "process_max_fds": 3, "process_virtual_memory_bytes": 4,
		"process_virtual_memory_max_bytes": 5, "process_resident_memory_bytes": 6, "process_start_time_seconds": 7,
	}
	if got := page(); !maps.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	pc.err, pc.startTimeErr = os.ErrPermission, os.ErrPermission
	if got := page(); len(got) != 0 {
		t.Errorf("failed readings served %v", got)
	}
}
