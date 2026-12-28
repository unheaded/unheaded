// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package metrics

import (
	"bytes"
	"math"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCounter(t *testing.T) {
	c := NewCounter("test_counter", "A test counter", nil)

	if c.Value() != 0 {
		t.Errorf("expected initial value 0, got %f", c.Value())
	}

	c.Inc()
	if c.Value() != 1 {
		t.Errorf("expected value 1 after Inc, got %f", c.Value())
	}

	c.Add(5)
	if c.Value() != 6 {
		t.Errorf("expected value 6 after Add(5), got %f", c.Value())
	}
	mustPanic(t, "counter cannot decrease", func() { c.Add(-1) })
	if c.Value() != 6 {
		t.Errorf("a counter went back to %f", c.Value())
	}
}

func TestCounterConcurrency(t *testing.T) {
	c := NewCounter("concurrent_counter", "A concurrent counter", nil)

	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				c.Inc()
			}
		}()
	}
	wg.Wait()

	if c.Value() != 10000 {
		t.Errorf("expected value 10000, got %f", c.Value())
	}
}

func TestCounterVec(t *testing.T) {
	cv := NewCounterVec("http_requests", "HTTP request count", nil, []string{"method", "path"})

	cv.WithLabels(Labels{"method": "GET", "path": "/"}).Inc()
	cv.WithLabels(Labels{"method": "POST", "path": "/api"}).Add(5)
	cv.WithLabels(Labels{"method": "GET", "path": "/"}).Inc()

	if cv.WithLabels(Labels{"method": "GET", "path": "/"}).Value() != 2 {
		t.Errorf("expected GET / counter to be 2")
	}

	if cv.WithLabels(Labels{"method": "POST", "path": "/api"}).Value() != 5 {
		t.Errorf("expected POST /api counter to be 5")
	}

	// Constant labels are on every series, of each kind.
	for want, m := range map[string]Metric{
		`c_total{a="1",site="x"} 0`: func() Metric {
			v := NewCounterVec("c_total", "", Labels{"site": "x"}, []string{"a"})
			v.WithLabelValues("1")
			return v
		}(),
		`h_count{a="1",site="x"} 0`: func() Metric {
			v := NewHistogramVec(HistogramOpts{Name: "h", ConstLabels: Labels{"site": "x"}}, []string{"a"})
			v.WithLabelValues("1")
			return v
		}(),
	} {
		var buf bytes.Buffer
		if err := m.Write(&buf); err != nil || !strings.Contains(buf.String(), want) {
			t.Errorf("want %s in %q (%v)", want, buf.String(), err)
		}
	}
}

func TestGauge(t *testing.T) {
	g := NewGauge("test_gauge", "A test gauge", nil)

	if g.Value() != 0 {
		t.Errorf("expected initial value 0, got %f", g.Value())
	}

	if g.SetToCurrentTime(); time.Since(time.Unix(int64(g.Value()), 0)).Abs() > time.Minute {
		t.Errorf("the current time is %f", g.Value())
	}

	g.Set(42)
	if g.Value() != 42 {
		t.Errorf("expected value 42 after Set, got %f", g.Value())
	}

	g.Inc()
	if g.Value() != 43 {
		t.Errorf("expected value 43 after Inc, got %f", g.Value())
	}

	g.Dec()
	if g.Value() != 42 {
		t.Errorf("expected value 42 after Dec, got %f", g.Value())
	}

	g.Add(8)
	if g.Value() != 50 {
		t.Errorf("expected value 50 after Add(8), got %f", g.Value())
	}

	g.Sub(10)
	if g.Value() != 40 {
		t.Errorf("expected value 40 after Sub(10), got %f", g.Value())
	}
}

func TestGaugeConcurrency(t *testing.T) {
	g := NewGauge("concurrent_gauge", "A concurrent gauge", nil)

	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				g.Inc()
			}
		}()
	}
	wg.Wait()

	if g.Value() != 10000 {
		t.Errorf("expected value 10000, got %f", g.Value())
	}
}

func TestGaugeVec(t *testing.T) {
	gv := NewGaugeVec("active_connections", "Active connections", nil, []string{"pool"})

	gv.WithLabels(Labels{"pool": "main"}).Set(10)
	gv.WithLabels(Labels{"pool": "backup"}).Set(5)

	if gv.WithLabels(Labels{"pool": "main"}).Value() != 10 {
		t.Errorf("expected main pool gauge to be 10")
	}

	if gv.WithLabels(Labels{"pool": "backup"}).Value() != 5 {
		t.Errorf("expected backup pool gauge to be 5")
	}
}

func TestGaugeVecDeletePartialMatch(t *testing.T) {
	gv := NewGaugeVec("disk_used", "Disk used", Labels{"service": "x"}, []string{"host", "mount"})
	gv.WithLabels(Labels{"host": "west", "mount": "/"}).Set(1)
	gv.WithLabels(Labels{"host": "west", "mount": "/var"}).Set(2)
	gv.WithLabels(Labels{"host": "east", "mount": "/"}).Set(3)

	if n := gv.DeletePartialMatch(Labels{"host": "west"}); n != 2 {
		t.Fatalf("deleted %d series, want 2", n)
	}
	var buf bytes.Buffer
	if err := gv.Write(&buf); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if strings.Contains(out, `host="west"`) {
		t.Errorf("west series survived:\n%s", out)
	}
	if !strings.Contains(out, `disk_used{host="east",mount="/",service="x"} 3`) {
		t.Errorf("east series lost:\n%s", out)
	}

	// Const labels take part in the match; an unknown value matches nothing.
	if n := gv.DeletePartialMatch(Labels{"service": "y"}); n != 0 {
		t.Errorf("service=y deleted %d, want 0", n)
	}
	if n := gv.DeletePartialMatch(Labels{"host": "nowhere"}); n != 0 {
		t.Errorf("host=nowhere deleted %d, want 0", n)
	}
	// An empty filter would match everything; refuse it, as client_golang does.
	if n := gv.DeletePartialMatch(Labels{}); n != 0 {
		t.Errorf("empty filter deleted %d, want 0", n)
	}

	// A deleted series comes back from zero, not its old value.
	if v := gv.WithLabels(Labels{"host": "west", "mount": "/"}).Value(); v != 0 {
		t.Errorf("recreated series = %v, want 0", v)
	}
}

func TestHistogram(t *testing.T) {
	h := NewHistogram(HistogramOpts{
		Name:    "request_duration",
		Help:    "Request duration in seconds",
		Buckets: []float64{0.1, 0.5, 1.0, 2.5, 5.0},
	})

	// Observe some values
	h.Observe(0.05) // bucket: 0.1
	h.Observe(0.3)  // bucket: 0.5
	h.Observe(0.8)  // bucket: 1.0
	h.Observe(2.0)  // bucket: 2.5
	h.Observe(10.0) // bucket: +Inf only

	var buf bytes.Buffer
	if err := h.Write(&buf); err != nil {
		t.Fatalf("failed to write histogram: %v", err)
	}

	output := buf.String()

	// Check that buckets are present
	if !strings.Contains(output, "request_duration_bucket{le=\"0.1\"} 1") {
		t.Errorf("expected bucket 0.1 to have count 1")
	}
	if !strings.Contains(output, "request_duration_bucket{le=\"0.5\"} 2") {
		t.Errorf("expected bucket 0.5 to have count 2")
	}
	if !strings.Contains(output, "request_duration_bucket{le=\"1\"} 3") {
		t.Errorf("expected bucket 1 to have count 3")
	}
	if !strings.Contains(output, "request_duration_bucket{le=\"2.5\"} 4") {
		t.Errorf("expected bucket 2.5 to have count 4")
	}
	if !strings.Contains(output, "request_duration_bucket{le=\"5\"} 4") {
		t.Errorf("expected bucket 5 to have count 4")
	}
	if !strings.Contains(output, "request_duration_bucket{le=\"+Inf\"} 5") {
		t.Errorf("expected bucket +Inf to have count 5")
	}
	if !strings.Contains(output, "request_duration_count 5") {
		t.Errorf("expected count to be 5")
	}
}

func TestHistogramConcurrency(t *testing.T) {
	h := NewHistogram(HistogramOpts{
		Name:    "concurrent_histogram",
		Help:    "A concurrent histogram",
		Buckets: DefaultBuckets,
	})

	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				h.Observe(float64(n) * 0.001)
			}
		}(i)
	}
	wg.Wait()

	var buf bytes.Buffer
	if err := h.Write(&buf); err != nil {
		t.Fatalf("failed to write histogram: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "concurrent_histogram_count 10000") {
		t.Errorf("expected count to be 10000, output: %s", output)
	}
}

func TestLinearBuckets(t *testing.T) {
	buckets := LinearBuckets(0.1, 0.1, 5)
	expected := []float64{0.1, 0.2, 0.3, 0.4, 0.5}

	for i, v := range expected {
		if math.Abs(buckets[i]-v) > 0.0001 {
			t.Errorf("bucket %d: expected %f, got %f", i, v, buckets[i])
		}
	}
}

func TestExponentialBuckets(t *testing.T) {
	buckets := ExponentialBuckets(1, 2, 5)
	expected := []float64{1, 2, 4, 8, 16}

	for i, v := range expected {
		if math.Abs(buckets[i]-v) > 0.0001 {
			t.Errorf("bucket %d: expected %f, got %f", i, v, buckets[i])
		}
	}
}

func TestRegistry(t *testing.T) {
	r := NewRegistry()

	counter := NewCounter("test_counter", "A test counter", nil)
	gauge := NewGauge("test_gauge", "A test gauge", nil)

	if err := r.Register(counter); err != nil {
		t.Fatalf("failed to register counter: %v", err)
	}

	if err := r.Register(gauge); err != nil {
		t.Fatalf("failed to register gauge: %v", err)
	}

	// Try to register duplicate
	if err := r.Register(counter); err == nil {
		t.Error("expected error when registering duplicate metric")
	}

	counter.Add(42)
	gauge.Set(100)

	var buf bytes.Buffer
	if err := r.Gather(&buf); err != nil {
		t.Fatalf("failed to gather metrics: %v", err)
	}

	output := buf.String()

	if !strings.Contains(output, "# HELP test_counter A test counter") {
		t.Errorf("expected counter help")
	}
	if !strings.Contains(output, "# TYPE test_counter counter") {
		t.Errorf("expected counter type")
	}
	if !strings.Contains(output, "test_counter 42") {
		t.Errorf("expected counter value")
	}

	if !strings.Contains(output, "# HELP test_gauge A test gauge") {
		t.Errorf("expected gauge help")
	}
	if !strings.Contains(output, "# TYPE test_gauge gauge") {
		t.Errorf("expected gauge type")
	}
	if !strings.Contains(output, "test_gauge 100") {
		t.Errorf("expected gauge value")
	}
}

func TestLabels(t *testing.T) {
	l1 := Labels{"method": "GET", "path": "/"}
	l2 := Labels{"status": "200"}

	merged := l1.Merge(l2)

	if len(merged) != 3 {
		t.Errorf("expected 3 labels, got %d", len(merged))
	}

	if merged["method"] != "GET" {
		t.Errorf("expected method=GET")
	}
	if merged["status"] != "200" {
		t.Errorf("expected status=200")
	}
}

func TestLabelsString(t *testing.T) {
	l := Labels{"b": "2", "a": "1", "c": "3"}
	s := l.String()

	// Should be sorted alphabetically
	if want := `a="1",b="2",c="3"`; s != want {
		t.Errorf("expected %s, got %s", want, s)
	}
}

func TestLabelEscaping(t *testing.T) {
	l := Labels{"msg": "hello\nworld", "quote": "say \"hi\""}

	l["path"] = `C:\new`
	if got, want := formatLabels(l), `{msg="hello\nworld",path="C:\\new",quote="say \"hi\""}`; got != want {
		t.Errorf("formatLabels = %s, want %s", got, want)
	}
}

func TestFormatFloat(t *testing.T) {
	cases := []struct {
		input    float64
		expected string
	}{
		{0, "0"},
		{42, "42"},
		{3.14159, "3.14159"},
		{math.NaN(), "NaN"},
		{math.Inf(1), "+Inf"},
		{math.Inf(-1), "-Inf"},
	}

	for _, tc := range cases {
		result := formatFloat(tc.input)
		if result != tc.expected {
			t.Errorf("formatFloat(%v): expected %s, got %s", tc.input, tc.expected, result)
		}
	}
}

func TestUnregister(t *testing.T) {
	r := NewRegistry()

	counter := NewCounter("test_counter", "A test counter", nil)
	r.MustRegister(counter)

	if !r.Unregister(counter) {
		t.Error("expected unregister to return true")
	}

	if r.Unregister(counter) {
		t.Error("expected second unregister to return false")
	}

	// Another type, help or set of labels under one name is refused.
	r.MustRegister(NewCounterVec("vec_total", "help", nil, []string{"a"}))
	for name, c := range map[string]Collector{
		"type":   NewGaugeVec("vec_total", "help", Labels{"x": "1"}, []string{"a"}),
		"help":   NewCounterVec("vec_total", "other help", nil, []string{"a"}),
		"labels": NewCounterVec("vec_total", "help", nil, []string{"b"}),
	} {
		if err := r.Register(c); err == nil {
			t.Errorf("two families named vec_total that differ in %s", name)
		}
	}

	// Should be able to register again
	if err := r.Register(counter); err != nil {
		t.Errorf("expected to be able to register after unregister: %v", err)
	}
}

func BenchmarkCounterInc(b *testing.B) {
	c := NewCounter("bench_counter", "Benchmark counter", nil)
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			c.Inc()
		}
	})
}

func BenchmarkGaugeSet(b *testing.B) {
	g := NewGauge("bench_gauge", "Benchmark gauge", nil)
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			g.Set(42.0)
		}
	})
}

func BenchmarkHistogramObserve(b *testing.B) {
	h := NewHistogram(HistogramOpts{
		Name:    "bench_histogram",
		Help:    "Benchmark histogram",
		Buckets: DefaultBuckets,
	})
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		i := 0.0
		for pb.Next() {
			h.Observe(i)
			i += 0.001
		}
	})
}

func BenchmarkCounterVecWithLabels(b *testing.B) {
	cv := NewCounterVec("bench_counter_vec", "Benchmark counter vec", nil, []string{"method", "path"})
	labels := Labels{"method": "GET", "path": "/"}
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			cv.WithLabels(labels).Inc()
		}
	})
}

func BenchmarkRegistryGather(b *testing.B) {
	r := NewRegistry()
	for i := 0; i < 100; i++ {
		c := NewCounter(
			"counter_"+string(rune('a'+i%26))+string(rune('0'+i/26)),
			"A counter",
			nil,
		)
		c.Add(float64(i))
		r.MustRegister(c)
	}

	var buf bytes.Buffer
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		buf.Reset()
		r.Gather(&buf)
	}
}
