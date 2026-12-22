// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package server

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeEnergy stands in for the view: it records the days asked for.
type fakeEnergy struct {
	rows []llmEnergyRow
	err  error
	days []string
}

func (f *fakeEnergy) read(_ context.Context, day string, limit int) ([]llmEnergyRow, error) {
	f.days = append(f.days, day)
	if f.err != nil {
		return nil, f.err
	}
	if len(f.rows) > limit {
		return f.rows[:limit], nil
	}
	return f.rows, nil
}

func fp(v float64) *float64 { return &v }

// fv prints a figure that may be absent.
func fv(v *float64) string {
	if v == nil {
		return "null"
	}
	return strconv.FormatFloat(*v, 'g', -1, 64)
}

// energyEnv is a dashboard with auth on, the view replaced and the clock held.
func energyEnv(t *testing.T, f *fakeEnergy) (*bffEnv, *time.Time) {
	t.Helper()
	e := newBFFEnv(t, nil)
	now := time.Date(2026, 12, 22, 23, 59, 30, 0, time.FixedZone("west", -6*3600)) // 2026-12-23 05:59:30 UTC
	e.srv.energy.read = f.read
	e.srv.energy.now = func() time.Time { return now }
	return e, &now
}

func decodeEnergy(t *testing.T, body string) llmEnergyResponse {
	t.Helper()
	var out llmEnergyResponse
	dec := json.NewDecoder(strings.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
	return out
}

// The figure is behind the login like every /api/ read; any reader may see it.
func TestLLMEnergyNeedsALogin(t *testing.T) {
	f := &fakeEnergy{}
	e, _ := energyEnv(t, f)
	if rec := e.do(http.MethodGet, llmEnergyPath, "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("nobody: %d %s, want 401", rec.Code, rec.Body)
	}
	if len(f.days) != 0 {
		t.Fatalf("the view was read for nobody: %v", f.days)
	}
	for _, role := range []string{"viewer", "observer", "operator", "admin"} {
		if rec := e.do(http.MethodGet, llmEnergyPath, "", nil, e.login(t, "p-"+role, role)); rec.Code != http.StatusOK {
			t.Errorf("a %s: %d %s, want 200", role, rec.Code, rec.Body)
		}
	}
	// A read only: a viewer cannot write here, and nobody's POST reaches the view.
	viewer := e.login(t, "v2", "viewer")
	if rec := e.do(http.MethodPost, llmEnergyPath, "{}", xrw, viewer); rec.Code != http.StatusForbidden {
		t.Errorf("a viewer's POST: %d, want 403", rec.Code)
	}
	if rec := e.do(http.MethodPost, llmEnergyPath, "{}", xrw, e.login(t, "op2", "operator")); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("an operator's POST: %d, want 405", rec.Code)
	}
}

// No row today: said as null, never as zero joules.
func TestLLMEnergyNoData(t *testing.T) {
	f := &fakeEnergy{}
	e, _ := energyEnv(t, f)
	rec := e.do(http.MethodGet, llmEnergyPath, "", nil, e.login(t, "v", "viewer"))
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), `"today":null`) || !strings.Contains(rec.Body.String(), `"rows":[]`) {
		t.Errorf("body %s: want today null and rows []", rec.Body)
	}
	out := decodeEnergy(t, rec.Body.String())
	if out.Today != nil || len(out.Rows) != 0 {
		t.Errorf("today %+v rows %v, want none", out.Today, out.Rows)
	}
	if !out.Estimated || out.Unit != "J" || out.View != "unheaded_ops.llm_energy_daily" {
		t.Errorf("labels: %+v", out)
	}
	// The day is the UTC day, not the server's local one.
	if out.Day != "2026-12-23" || len(f.days) != 1 || f.days[0] != "2026-12-23" {
		t.Errorf("day %q, asked %v, want 2026-12-23 (UTC)", out.Day, f.days)
	}
}

// Requests today but none with an estimate (Claude rows): a count, no joules.
func TestLLMEnergyRequestsWithoutAnEstimate(t *testing.T) {
	f := &fakeEnergy{rows: []llmEnergyRow{{Backend: "claude", Model: "claude-opus-5-5", Requests: 4}}}
	e, _ := energyEnv(t, f)
	out := decodeEnergy(t, e.do(http.MethodGet, llmEnergyPath, "", nil, e.login(t, "v", "viewer")).Body.String())
	if out.Today == nil || out.Today.Requests != 4 || out.Today.WithEstimate != 0 {
		t.Fatalf("today %+v, want 4 requests, 0 with an estimate", out.Today)
	}
	if out.Today.Joules != nil || out.Today.JoulesPerRequest != nil || out.Today.JoulesPer1kOut != nil {
		t.Errorf("joules for requests that have no estimate: %+v", out.Today)
	}
}

// Sane rows: the total is the sum, and each ratio is a ratio of sums over the
// requests that have an estimate, never over all requests.
func TestLLMEnergySaneRows(t *testing.T) {
	f := &fakeEnergy{rows: []llmEnergyRow{
		{Backend: "local", Model: "qwen-7b", TaskFamily: "runbook-draft", Requests: 10, WithEstimate: 8,
			Joules: fp(400), OutputTokens: 2000, JoulesPerRequest: fp(50), JoulesPer1kOut: fp(200)},
		{Backend: "local", Model: "qwen-coder-14b", Requests: 2, WithEstimate: 2,
			Joules: fp(600), OutputTokens: 500, JoulesPerRequest: fp(300), JoulesPer1kOut: fp(1200)},
		{Backend: "claude", Model: "claude-opus-5-5", Requests: 5},
	}}
	e, _ := energyEnv(t, f)
	out := decodeEnergy(t, e.do(http.MethodGet, llmEnergyPath, "", nil, e.login(t, "v", "viewer")).Body.String())
	td := out.Today
	if td == nil || td.Requests != 17 || td.WithEstimate != 10 {
		t.Fatalf("today %+v, want 17 requests, 10 with an estimate", td)
	}
	if td.Joules == nil || *td.Joules != 1000 {
		t.Errorf("joules %s, want 1000", fv(td.Joules))
	}
	if td.JoulesPerRequest == nil || *td.JoulesPerRequest != 100 {
		t.Errorf("joules per request %s, want 100 (1000 J over the 10 estimated, not the 17 sent)", fv(td.JoulesPerRequest))
	}
	if td.JoulesPer1kOut == nil || *td.JoulesPer1kOut != 400 {
		t.Errorf("joules per 1,000 output tokens %s, want 400 (1000 J over 2500 tokens)", fv(td.JoulesPer1kOut))
	}
	if len(out.Rows) != 3 || out.Rows[0].Model != "qwen-7b" || out.Rows[2].Joules != nil {
		t.Errorf("rows %+v", out.Rows)
	}
}

// An estimate with no output tokens has no per-token figure, not a division by zero.
func TestLLMEnergyNoTokens(t *testing.T) {
	f := &fakeEnergy{rows: []llmEnergyRow{{Backend: "local", Model: "m", Requests: 1, WithEstimate: 1, Joules: fp(12)}}}
	e, _ := energyEnv(t, f)
	out := decodeEnergy(t, e.do(http.MethodGet, llmEnergyPath, "", nil, e.login(t, "v", "viewer")).Body.String())
	if out.Today == nil || out.Today.JoulesPer1kOut != nil || out.Today.JoulesPerRequest == nil || *out.Today.JoulesPerRequest != 12 {
		t.Errorf("today %+v", out.Today)
	}
}

// The CHECK admits NaN and Infinity (both pass ">= 0" in Postgres). Neither
// is a figure: such a row counts as having no estimate and the answer still
// encodes.
func TestLLMEnergyRefusesNonFiniteFigures(t *testing.T) {
	for name, bad := range map[string]float64{"NaN": math.NaN(), "+Inf": math.Inf(1), "negative": -5} {
		f := &fakeEnergy{rows: []llmEnergyRow{
			{Backend: "local", Model: "bad", Requests: 3, WithEstimate: 3, Joules: fp(bad), OutputTokens: 10,
				JoulesPerRequest: fp(bad), JoulesPer1kOut: fp(bad)},
			{Backend: "local", Model: "good", Requests: 1, WithEstimate: 1, Joules: fp(7), OutputTokens: 100,
				JoulesPerRequest: fp(7), JoulesPer1kOut: fp(70)},
		}}
		e, _ := energyEnv(t, f)
		rec := e.do(http.MethodGet, llmEnergyPath, "", nil, e.login(t, "v", "viewer"))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body)
		}
		out := decodeEnergy(t, rec.Body.String())
		if out.Today == nil || out.Today.Joules == nil || *out.Today.Joules != 7 || out.Today.WithEstimate != 1 || out.Today.Requests != 4 {
			t.Errorf("%s: today %+v, want 7 J from 1 of 4 requests", name, out.Today)
		}
		if out.Rows[0].Joules != nil || out.Rows[0].JoulesPerRequest != nil || out.Rows[0].JoulesPer1kOut != nil || out.Rows[0].WithEstimate != 0 {
			t.Errorf("%s: the bad row kept a figure: %+v", name, out.Rows[0])
		}
	}
}

// The Well away or not configured: 503 with a fixed sentence, no detail of
// the connection, and nothing kept.
func TestLLMEnergyWithoutTheWell(t *testing.T) {
	f := &fakeEnergy{err: errors.New(`pq: password authentication failed for user "ops_reader" at 10.9.8.7:5432`)}
	e, _ := energyEnv(t, f)
	v := e.login(t, "v", "viewer")
	rec := e.do(http.MethodGet, llmEnergyPath, "", nil, v)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("%d %s, want 503", rec.Code, rec.Body)
	}
	if b := rec.Body.String(); strings.Contains(b, "10.9.8.7") || strings.Contains(b, "ops_reader") || !strings.Contains(b, "no data") {
		t.Errorf("body %s", b)
	}
	f.err = nil
	f.rows = []llmEnergyRow{{Backend: "local", Model: "m", Requests: 1, WithEstimate: 1, Joules: fp(3)}}
	if rec := e.do(http.MethodGet, llmEnergyPath, "", nil, v); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"energy_joules_est":3`) {
		t.Errorf("after the Well came back: %d %s", rec.Code, rec.Body)
	}
}

// With no ops password the real reader says "not configured" without dialling.
func TestLLMEnergyNotConfigured(t *testing.T) {
	t.Setenv("WELL_OPS_PASSWORD", "")
	t.Setenv("WELL_PASSWORD", "")
	e := newBFFEnv(t, nil)
	rec := e.do(http.MethodGet, llmEnergyPath, "", nil, e.login(t, "v", "viewer"))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "no data") {
		t.Fatalf("%d %s, want 503 no data", rec.Code, rec.Body)
	}
}

// One read of the view per cache interval, however many people look; a new
// UTC day is not served from yesterday's answer.
func TestLLMEnergyIsCached(t *testing.T) {
	f := &fakeEnergy{rows: []llmEnergyRow{{Backend: "local", Model: "m", Requests: 1, WithEstimate: 1, Joules: fp(3)}}}
	e, now := energyEnv(t, f)
	e.srv.energy.ttl = time.Minute
	v := e.login(t, "v", "viewer")
	for range 5 {
		if rec := e.do(http.MethodGet, llmEnergyPath, "", nil, v); rec.Code != http.StatusOK {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	}
	if len(f.days) != 1 {
		t.Fatalf("5 requests read the view %d times, want 1", len(f.days))
	}
	*now = now.Add(20 * time.Second) // still 05:59 UTC
	e.do(http.MethodGet, llmEnergyPath, "", nil, v)
	if len(f.days) != 1 {
		t.Errorf("read again inside the interval: %d", len(f.days))
	}
	*now = now.Add(15 * time.Second) // 06:00:05 UTC: the same day, 35 s on
	e.do(http.MethodGet, llmEnergyPath, "", nil, v)
	*now = now.Add(30 * time.Second) // 65 s on: past the interval
	e.do(http.MethodGet, llmEnergyPath, "", nil, v)
	if len(f.days) != 2 {
		t.Errorf("after the interval: %d reads, want 2", len(f.days))
	}
	*now = time.Date(2026, 12, 24, 0, 0, 1, 0, time.UTC) // a new UTC day
	e.srv.energy.ttl = 48 * time.Hour
	e.do(http.MethodGet, llmEnergyPath, "", nil, v)
	if got := f.days[len(f.days)-1]; got != "2026-12-24" {
		t.Errorf("a new day was served from the cache: last day asked %s", got)
	}
}

// The answer is bounded: at most llmEnergyMaxRows rows, and it says so.
func TestLLMEnergyIsBounded(t *testing.T) {
	f := &fakeEnergy{}
	for range llmEnergyMaxRows + 50 {
		f.rows = append(f.rows, llmEnergyRow{Backend: "local", Model: "m", Requests: 1, WithEstimate: 1, Joules: fp(1)})
	}
	e, _ := energyEnv(t, f)
	out := decodeEnergy(t, e.do(http.MethodGet, llmEnergyPath, "", nil, e.login(t, "v", "viewer")).Body.String())
	if len(out.Rows) != llmEnergyMaxRows || !out.Truncated {
		t.Errorf("%d rows, truncated %v; want %d and true", len(out.Rows), out.Truncated, llmEnergyMaxRows)
	}
}

// The statement reads the reporting view and nothing else: never the table.
func TestLLMEnergyStatementReadsTheViewOnly(t *testing.T) {
	sql := strings.ToLower(llmEnergySQL)
	if !strings.Contains(sql, "from llm_energy_daily") || strings.Contains(sql, "llm_requests") {
		t.Errorf("statement: %s", llmEnergySQL)
	}
	if strings.Contains(sql, "*") || strings.Count(sql, "$") != 2 {
		t.Errorf("the statement names its columns and binds day and limit: %s", llmEnergySQL)
	}
}
