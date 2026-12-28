// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package metrics

import (
	"bufio"
	"bytes"
	"maps"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"testing"
	"time"
)

// family is one metric family parsed out of text exposition.
type family struct {
	help, typ string
	samples   map[string]float64 // series (name + labels) -> value
}

// parseExposition is deliberately strict: a sample with no preceding # TYPE
// for its family is an error, because that is the malformed-exposition class
// pkg/metrics exists to rule out.
func parseExposition(t *testing.T, text string) map[string]*family {
	t.Helper()
	fams := make(map[string]*family)
	get := func(name string) *family {
		if fams[name] == nil {
			fams[name] = &family{samples: make(map[string]float64)}
		}
		return fams[name]
	}
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
		case strings.HasPrefix(line, "# HELP "):
			parts := strings.SplitN(strings.TrimPrefix(line, "# HELP "), " ", 2)
			get(parts[0]).help = parts[1]
		case strings.HasPrefix(line, "# TYPE "):
			parts := strings.SplitN(strings.TrimPrefix(line, "# TYPE "), " ", 2)
			f := get(parts[0])
			if f.typ != "" {
				t.Errorf("duplicate # TYPE for %s", parts[0])
			}
			f.typ = parts[1]
		default:
			sp := strings.LastIndexByte(line, ' ')
			series, val := line[:sp], line[sp+1:]
			name := series
			if i := strings.IndexByte(name, '{'); i >= 0 {
				name = name[:i]
			}
			base := name
			for _, suf := range []string{"_sum", "_count"} {
				if b := strings.TrimSuffix(name, suf); b != name && fams[b] != nil && fams[b].typ == "summary" {
					base = b
				}
			}
			f := fams[base]
			if f == nil || f.typ == "" {
				t.Errorf("sample %q has no # TYPE", series)
				continue
			}
			v, err := strconv.ParseFloat(val, 64)
			if err != nil {
				t.Errorf("sample %q: bad value %q", series, val)
				continue
			}
			f.samples[series] = v
		}
	}
	return fams
}

func gatherOurs(t *testing.T) map[string]*family {
	t.Helper()
	reg := NewRegistry()
	if err := NewGoCollector().Register(reg); err != nil {
		t.Fatalf("register: %v", err)
	}
	var buf bytes.Buffer
	if err := reg.Gather(&buf); err != nil {
		t.Fatalf("gather: %v", err)
	}
	return parseExposition(t, buf.String())
}

// The names are the contract. This list is what client_golang v1.18
// publishes by default; it is pinned here without importing client_golang so
// it survives ADR-094 step 6, when the parity test below goes with the
// dependency.
func TestGoCollector_PublishesTheClientGolangNames(t *testing.T) {
	want := map[string]string{
		"go_gc_duration_seconds":           "summary",
		"go_goroutines":                    "gauge",
		"go_info":                          "gauge",
		"go_memstats_alloc_bytes":          "gauge",
		"go_memstats_alloc_bytes_total":    "counter",
		"go_memstats_buck_hash_sys_bytes":  "gauge",
		"go_memstats_frees_total":          "counter",
		"go_memstats_gc_sys_bytes":         "gauge",
		"go_memstats_heap_alloc_bytes":     "gauge",
		"go_memstats_heap_idle_bytes":      "gauge",
		"go_memstats_heap_inuse_bytes":     "gauge",
		"go_memstats_heap_objects":         "gauge",
		"go_memstats_heap_released_bytes":  "gauge",
		"go_memstats_heap_sys_bytes":       "gauge",
		"go_memstats_last_gc_time_seconds": "gauge",
		"go_memstats_lookups_total":        "counter",
		"go_memstats_mallocs_total":        "counter",
		"go_memstats_mcache_inuse_bytes":   "gauge",
		"go_memstats_mcache_sys_bytes":     "gauge",
		"go_memstats_mspan_inuse_bytes":    "gauge",
		"go_memstats_mspan_sys_bytes":      "gauge",
		"go_memstats_next_gc_bytes":        "gauge",
		"go_memstats_other_sys_bytes":      "gauge",
		"go_memstats_stack_inuse_bytes":    "gauge",
		"go_memstats_stack_sys_bytes":      "gauge",
		"go_memstats_sys_bytes":            "gauge",
		"go_threads":                       "gauge",
		// client_golang v1.20+ default; ADR-147 (Developer D22).
		"go_sched_gomaxprocs_threads": "gauge",
		"go_gc_gomemlimit_bytes":      "gauge",
		"go_gc_gogc_percent":          "gauge",
	}
	got := gatherOurs(t)
	for name, typ := range want {
		f := got[name]
		if f == nil {
			t.Errorf("missing %s", name)
			continue
		}
		if f.typ != typ {
			t.Errorf("%s: type %s, want %s", name, f.typ, typ)
		}
		if len(f.samples) == 0 {
			t.Errorf("%s: declared but no sample", name)
		}
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			t.Errorf("unexpected family %s", name)
		}
	}
}

// The derived fields are sums of runtime classes. If the sums are wrong the
// numbers still look plausible, so check the identities MemStats documents.
func TestGoCollector_MemstatsIdentities(t *testing.T) {
	gc := NewGoCollector()
	s := gc.snapshot()
	if s.heapSys != s.heapInuse+s.heapIdle {
		t.Errorf("heap_sys %g != heap_inuse %g + heap_idle %g", s.heapSys, s.heapInuse, s.heapIdle)
	}
	if s.alloc != s.heapAlloc {
		t.Errorf("alloc %g != heap_alloc %g", s.alloc, s.heapAlloc)
	}
	if s.mallocs < s.frees {
		t.Errorf("mallocs %g < frees %g", s.mallocs, s.frees)
	}
	if s.sys < s.heapSys+s.stackSys {
		t.Errorf("sys %g < heap_sys %g + stack_sys %g", s.sys, s.heapSys, s.stackSys)
	}
	if s.heapAlloc == 0 || s.sys == 0 || s.nextGC == 0 {
		t.Errorf("zero where the runtime cannot be zero: %+v", s)
	}
}

// Every family serves its own field of one reading, shared by the whole
// scrape: with a reading of distinct numbers in place, each must come out
// under its own name and none may be read anew.
func TestGoCollector_EachFamilyServesItsField(t *testing.T) {
	gc := NewGoCollector()
	gc.ttl, gc.taken = time.Hour, time.Now()
	gc.snap = goSnapshot{
		goroutines: 1, threads: 2, gcCount: 3, gcPauseSum: 4, lastGC: 5, mallocs: 6, frees: 7, totalAlloc: 8,
		sys: 9, lookups: 10, alloc: 11, heapAlloc: 12, heapInuse: 13, heapReleased: 14, heapIdle: 15, heapSys: 16,
		heapObjects: 17, stackInuse: 18, stackSys: 19, mspanInuse: 20, mspanSys: 21, mcacheInuse: 22, mcacheSys: 23,
		buckHashSys: 24, gcSys: 25, otherSys: 26, nextGC: 27, gomaxprocs: 28, gomemlimit: 29, gogc: 30,
	}
	for i := range gc.snap.gcQuantiles {
		gc.snap.gcQuantiles[i] = float64(40 + i)
	}
	reg := NewRegistry()
	if err := gc.Register(reg); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := reg.Gather(&buf); err != nil {
		t.Fatal(err)
	}
	want := map[string]float64{
		"go_goroutines": 1, "go_threads": 2, "go_gc_duration_seconds_count": 3, "go_gc_duration_seconds_sum": 4,
		"go_memstats_last_gc_time_seconds": 5, "go_memstats_mallocs_total": 6, "go_memstats_frees_total": 7,
		"go_memstats_alloc_bytes_total": 8, "go_memstats_sys_bytes": 9, "go_memstats_lookups_total": 10,
		"go_memstats_alloc_bytes": 11, "go_memstats_heap_alloc_bytes": 12, "go_memstats_heap_inuse_bytes": 13,
		"go_memstats_heap_released_bytes": 14, "go_memstats_heap_idle_bytes": 15, "go_memstats_heap_sys_bytes": 16,
		"go_memstats_heap_objects": 17, "go_memstats_stack_inuse_bytes": 18, "go_memstats_stack_sys_bytes": 19,
		"go_memstats_mspan_inuse_bytes": 20, "go_memstats_mspan_sys_bytes": 21, "go_memstats_mcache_inuse_bytes": 22,
		"go_memstats_mcache_sys_bytes": 23, "go_memstats_buck_hash_sys_bytes": 24, "go_memstats_gc_sys_bytes": 25,
		"go_memstats_other_sys_bytes": 26, "go_memstats_next_gc_bytes": 27, "go_sched_gomaxprocs_threads": 28,
		"go_gc_gomemlimit_bytes": 29, "go_gc_gogc_percent": 30,
		`go_gc_duration_seconds{quantile="0"}`: 40, `go_gc_duration_seconds{quantile="0.25"}`: 41,
		`go_gc_duration_seconds{quantile="0.5"}`: 42, `go_gc_duration_seconds{quantile="0.75"}`: 43,
		`go_gc_duration_seconds{quantile="1"}`: 44, `go_info{version="` + runtime.Version() + `"}`: 1,
	}
	got := map[string]float64{}
	for _, f := range parseExposition(t, buf.String()) {
		for series, v := range f.samples {
			got[series] = v
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
	// Past its time a reading is taken again.
	gc.taken = time.Now().Add(-2 * time.Hour)
	if s := gc.snapshot(); s.lookups != 0 {
		t.Errorf("an old reading was served again: %+v", s)
	}
}

// The runtime dates a collection in nanoseconds; the series is in seconds.
func TestGoCollector_LastGCIsInSeconds(t *testing.T) {
	before := float64(time.Now().Unix())
	runtime.GC()
	s := NewGoCollector().snapshot()
	if s.lastGC < before || s.lastGC > float64(time.Now().Unix()+1) || s.gcCount == 0 {
		t.Errorf("last collection at %f, %d of them; one ended after %f", s.lastGC, s.gcCount, before)
	}
}

func TestGoCollector_RegisterConflictIsReported(t *testing.T) {
	reg := NewRegistry()
	reg.MustRegister(NewGauge("go_goroutines", "already here", nil))
	if err := NewGoCollector().Register(reg); err == nil {
		t.Fatal("want conflict error, got nil")
	}
}

// Each runtime/metrics class gets its own bit, so every derived field must
// equal exactly the OR of the classes it sums. A dropped class is a missing
// bit and a wrong class is a stray one — including classes that read 0 on
// this host and so cannot be caught by comparing live values.
func TestDeriveMemstats_SumsTheRightClasses(t *testing.T) {
	bit := make(map[string]uint64, len(goRMKeys))
	for i, k := range goRMKeys {
		bit[k] = 1 << i
	}
	var s goSnapshot
	deriveMemstats(&s, func(k string) uint64 { return bit[k] })

	sum := func(keys ...string) float64 {
		var v uint64
		for _, k := range keys {
			v |= bit[k]
		}
		return float64(v)
	}
	cases := []struct {
		field string
		got   float64
		want  float64
	}{
		{"mallocs", s.mallocs, sum(rmAllocsObjects, rmTinyAllocs)},
		{"frees", s.frees, sum(rmFreesObjects, rmTinyAllocs)},
		{"totalAlloc", s.totalAlloc, sum(rmAllocsBytes)},
		{"sys", s.sys, sum(rmTotal)},
		{"lookups", s.lookups, 0},
		{"alloc", s.alloc, sum(rmHeapObjBytes)},
		{"heapAlloc", s.heapAlloc, sum(rmHeapObjBytes)},
		{"heapInuse", s.heapInuse, sum(rmHeapObjBytes, rmHeapUnused)},
		{"heapReleased", s.heapReleased, sum(rmHeapReleased)},
		{"heapIdle", s.heapIdle, sum(rmHeapReleased, rmHeapFree)},
		{"heapSys", s.heapSys, sum(rmHeapObjBytes, rmHeapUnused, rmHeapReleased, rmHeapFree)},
		{"heapObjects", s.heapObjects, sum(rmHeapObjects)},
		{"stackInuse", s.stackInuse, sum(rmHeapStacks)},
		{"stackSys", s.stackSys, sum(rmHeapStacks, rmOSStacks)},
		{"mspanInuse", s.mspanInuse, sum(rmMSpanInuse)},
		{"mspanSys", s.mspanSys, sum(rmMSpanInuse, rmMSpanFree)},
		{"mcacheInuse", s.mcacheInuse, sum(rmMCacheInuse)},
		{"mcacheSys", s.mcacheSys, sum(rmMCacheInuse, rmMCacheFree)},
		{"buckHashSys", s.buckHashSys, sum(rmProfBuckets)},
		{"gcSys", s.gcSys, sum(rmMetadataOther)},
		{"otherSys", s.otherSys, sum(rmOther)},
		{"nextGC", s.nextGC, sum(rmHeapGoal)},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s = %#x, want %#x", c.field, uint64(c.got), uint64(c.want))
		}
	}
}

// A runtime/metrics key the running Go does not know reads as 0 without
// error. If a Go upgrade renames one, a go_memstats_* series flatlines while
// every other test here stays green — so fail the upgrade instead.
func TestGoCollector_EveryRuntimeKeyExists(t *testing.T) {
	gc := NewGoCollector()
	for _, k := range goRMKeys {
		if _, ok := gc.index[k]; !ok {
			t.Errorf("runtime/metrics has no %q on %s", k, runtime.Version())
		}
	}
}

// The runtime's limits are what a container's runtime was told (ADR-147,
// Developer D22, 1.6): GOMAXPROCS from the cgroup, GOMEMLIMIT and GOGC from
// the environment. No service exported them, so none could be read.
func TestGoCollectorRuntimeLimits(t *testing.T) {
	gogc, limit := debug.SetGCPercent(73), debug.SetMemoryLimit(5<<30)
	t.Cleanup(func() { debug.SetGCPercent(gogc); debug.SetMemoryLimit(limit) })
	got := gatherOurs(t)
	for name, want := range map[string]float64{
		"go_sched_gomaxprocs_threads": float64(runtime.GOMAXPROCS(0)),
		"go_gc_gomemlimit_bytes":      5 << 30,
		"go_gc_gogc_percent":          73,
	} {
		f := got[name]
		if f == nil || f.typ != "gauge" {
			t.Errorf("%s: missing or not a gauge", name)
			continue
		}
		for series, v := range f.samples {
			if v != want {
				t.Errorf("%s = %v, want %v", series, v, want)
			}
		}
	}
}
