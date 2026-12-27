// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package sloguard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const policyYAML = `window: 28d
slos:
  - name: wotan
    objective: 99.5
    page: true
    good: avg(up{job="wotan"})
  - name: dashboard
    objective: 99.5
    page: true
    good: x
  - name: kev-feed
    objective: 99.0
    page: false
    good: y
`

func writePolicy(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "policy.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// fakeVM answers /api/v1/query with the given slo -> value strings.
func fakeVM(t *testing.T, values map[string]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/query" || r.URL.Query().Get("query") != "slo:error_ratio:5m" {
			http.Error(w, "unexpected query", http.StatusBadRequest)
			return
		}
		var result []map[string]any
		for slo, v := range values {
			result = append(result, map[string]any{"metric": map[string]string{"slo": slo}, "value": []any{1.0, v}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": "vector", "result": result}})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func guard(t *testing.T, vm string) *Guard {
	t.Helper()
	g, err := New(vm, writePolicy(t, policyYAML))
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestLoadPolicy_PageSLOsOnly(t *testing.T) {
	slos, _, err := LoadPolicy(writePolicy(t, policyYAML))
	if err != nil {
		t.Fatal(err)
	}
	if len(slos) != 2 || slos[0].Name != "wotan" || slos[1].Name != "dashboard" || slos[0].Objective != 99.5 {
		t.Fatalf("page SLOs = %+v", slos)
	}
}

func TestLoadPolicy_Refuses(t *testing.T) {
	for name, body := range map[string]string{
		"no page SLO":      "slos:\n  - name: a\n    objective: 99\n    page: false\n",
		"bad objective":    "slos:\n  - name: a\n    objective: 100\n    page: true\n",
		"zero objective":   "slos:\n  - name: a\n    objective: 0\n    page: true\n",
		"bad name":         "slos:\n  - name: 'a\"}'\n    objective: 99\n    page: true\n",
		"not yaml":         "{{{",
		"larger than read": strings.Replace(policyYAML, "  - name: dashboard", strings.Repeat("# x\n", maxPolicy/4)+"  - name: dashboard", 1),
		"duplicate names":  "slos:\n  - name: a\n    objective: 99\n    page: true\n  - name: a\n    objective: 99\n    page: true\n",
	} {
		if _, _, err := LoadPolicy(writePolicy(t, body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, _, err := LoadPolicy(filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Error("missing policy accepted")
	}
}

func TestGuard_HealthyPasses(t *testing.T) {
	vm := fakeVM(t, map[string]string{"wotan": "0", "dashboard": "0.01", "kev-feed": "1"})
	v, err := guard(t, vm.URL).Check(context.Background())
	if err != nil || !v.OK {
		t.Fatalf("verdict %+v err %v", v, err)
	}
}

// Fast tier: 14.4 x (1 - 0.995) = 0.072. A non-page SLO never trips it.
func TestGuard_FastBurnFails(t *testing.T) {
	vm := fakeVM(t, map[string]string{"wotan": "0.08", "dashboard": "0", "kev-feed": "1"})
	v, err := guard(t, vm.URL).Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if v.OK || len(v.Burning) != 1 || v.Burning[0] != "wotan" || !strings.Contains(v.Reason, "wotan") {
		t.Fatalf("verdict %+v, want wotan burning", v)
	}
	vm = fakeVM(t, map[string]string{"wotan": "0.07", "dashboard": "0"})
	if v, _ := guard(t, vm.URL).Check(context.Background()); !v.OK {
		t.Fatalf("just under the fast tier tripped: %+v", v)
	}
}

// ADR-100: a missing series counts as bad.
func TestGuard_MissingSeriesFails(t *testing.T) {
	for name, vals := range map[string]map[string]string{
		"absent":       {"wotan": "0"},
		"NaN":          {"wotan": "0", "dashboard": "NaN"},
		"junk":         {"wotan": "0", "dashboard": "lots"},
		"Inf":          {"wotan": "0", "dashboard": "+Inf"},
		"below nought": {"wotan": "0", "dashboard": "-1"},
	} {
		vm := fakeVM(t, vals)
		v, err := guard(t, vm.URL).Check(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if v.OK || len(v.Missing) != 1 || v.Missing[0] != "dashboard" {
			t.Fatalf("%s: verdict %+v, want dashboard missing", name, v)
		}
	}
}

func TestGuard_VictoriaDownIsAnError(t *testing.T) {
	vm := fakeVM(t, nil)
	g := guard(t, vm.URL)
	vm.Close()
	if v, err := g.Check(context.Background()); err == nil || v.OK {
		t.Fatalf("Victoria down: verdict %+v err %v, want an error and not OK", v, err)
	}
	refuses := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "too many queries", http.StatusServiceUnavailable)
	}))
	defer refuses.Close()
	if v, err := guard(t, refuses.URL).Check(context.Background()); err == nil || v.OK || v.Reason == "" {
		t.Fatalf("Victoria refuses: verdict %+v err %v, want an error, a reason and not OK", v, err)
	}
}

func TestNew_Refuses(t *testing.T) {
	p := writePolicy(t, policyYAML)
	for _, u := range []string{"", "ftp://x", "http://u:p@x", "::"} {
		if _, err := New(u, p); err == nil {
			t.Errorf("VM URL %q accepted", u)
		}
	}
}

// A start of the stack is no steady state: the rules count every SLO as good
// then (start_grace), and a deploy or an experiment must not take that for
// one. No count at all is a start too, or rules from before the grace.
func TestGuard_RefusesWhileTheStackStarts(t *testing.T) {
	count := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		result := []map[string]any{}
		switch q := r.URL.Query().Get("query"); q {
		case "max(count_over_time(slo:evaluated[15m]))":
			if count != "" {
				result = append(result, map[string]any{"metric": map[string]string{}, "value": []any{1.0, count}})
			}
		case "slo:error_ratio:5m":
			for _, slo := range []string{"wotan", "dashboard"} {
				result = append(result, map[string]any{"metric": map[string]string{"slo": slo}, "value": []any{1.0, "0"}})
			}
		default:
			http.Error(w, "unexpected query "+q, http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": "vector", "result": result}})
	}))
	defer srv.Close()
	g, err := New(srv.URL, writePolicy(t, "start_grace: 15m\n"+policyYAML))
	if err != nil {
		t.Fatal(err)
	}
	for c, ok := range map[string]bool{"": false, "1": false, "12": false, "13": true, "15": true} {
		count = c
		v, err := g.Check(context.Background())
		if err != nil || v.OK != ok || !ok && !strings.Contains(v.Reason, "starting") {
			t.Errorf("%q evaluations in 15m: %+v %v, want OK=%v", c, v, err, ok)
		}
	}
	count = "many"
	if v, err := g.Check(context.Background()); err == nil || v.OK {
		t.Errorf("an unreadable count: %+v, want an error", v)
	}
	for _, bad := range []string{"soon", "2m", "1h", "900s"} {
		if _, _, err := LoadPolicy(writePolicy(t, "start_grace: "+bad+"\n"+policyYAML)); err == nil {
			t.Errorf("start_grace %s accepted", bad)
		}
	}
}
