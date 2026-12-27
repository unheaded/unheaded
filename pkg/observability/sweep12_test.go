// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package observability

import (
	"context"
	"strings"
	"testing"
)

// One series has one key, whatever order its labels come in, and a label
// value cannot end the line it is in.
func TestPrometheusOneSeriesOneCounter(t *testing.T) {
	a := NewPrometheusAdapter()
	for range 50 {
		m := Metric{Name: "n", Type: MetricCounter, Value: 1, Labels: map[string]string{"a": "1", "b": "2", "c": "3", "d": "x\"\\\ny"}}
		if err := a.EmitMetric(context.Background(), m); err != nil {
			t.Fatal(err)
		}
	}
	if n := a.MetricCount(); n != 1 {
		t.Fatalf("one series is kept as %d", n)
	}
	if got, want := a.Exposition(), "n{a=\"1\",b=\"2\",c=\"3\",d=\"x\\\"\\\\\\ny\"} 50\n"; !strings.HasSuffix(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
