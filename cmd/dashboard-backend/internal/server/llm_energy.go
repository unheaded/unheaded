// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"net/http"
	"sync"
	"time"

	"unheaded/pkg/compliance/well"
	"unheaded/pkg/logger"
)

// ADR-120's figure: the estimated energy of today's local LLM requests.
//
//	GET /api/v1/llm/energy → today's (UTC) total and its rows by backend,
//	                         model and task family
//
// The numbers come from the reporting view unheaded_ops.llm_energy_daily
// (db/migrations/074), read as ops_reader on the connection the dashboard
// already holds for compliance data. The statement names the view and its
// columns: the route is not a way to read llm_requests. Any logged-in reader
// may ask (the default /api/ policy); the answer holds counts, joules and
// model names, nothing a person typed.
//
// Every figure is an estimate (ADR-120, "Honest limits") and the answer says
// so. No estimate is null, never 0: a day with no request, or with requests
// that carry no estimate (every Claude request), has no joules figure.
const (
	llmEnergyPath = "/api/v1/llm/energy"
	llmEnergyView = "unheaded_ops.llm_energy_daily"
	// llmEnergyMaxRows bounds one answer. A day has one row per backend,
	// model and task family that was used: a handful.
	llmEnergyMaxRows = 200
	// defaultLLMEnergyCache is how long an answer is kept (-llm-energy-cache).
	// The view scans llm_requests, so however many pages are open it is read
	// at most once per interval.
	defaultLLMEnergyCache = time.Minute
	llmEnergyNoData       = "no data: the Well's energy view cannot be read"

	llmEnergySQL = `SELECT backend, model, task_family, requests, requests_with_estimate,
       energy_joules_est, output_tokens_with_estimate,
       joules_per_request, joules_per_1k_output_tokens
  FROM llm_energy_daily
 WHERE day = $1::date
 ORDER BY energy_joules_est DESC NULLS LAST, requests DESC, backend, model, task_family
 LIMIT $2`
)

// llmEnergyRow is one row of the view for one day.
type llmEnergyRow struct {
	Backend    string `json:"backend"`
	Model      string `json:"model"`
	TaskFamily string `json:"task_family"`
	// Requests counts every request sent; WithEstimate those that carry an
	// estimate. Joules and the two ratios cover WithEstimate only.
	Requests         int64    `json:"requests"`
	WithEstimate     int64    `json:"requests_with_estimate"`
	Joules           *float64 `json:"energy_joules_est"`
	OutputTokens     int64    `json:"output_tokens_with_estimate"`
	JoulesPerRequest *float64 `json:"joules_per_request"`
	JoulesPer1kOut   *float64 `json:"joules_per_1k_output_tokens"`
}

// llmEnergyTotal is the day over every row returned.
type llmEnergyTotal struct {
	Requests         int64    `json:"requests"`
	WithEstimate     int64    `json:"requests_with_estimate"`
	Joules           *float64 `json:"energy_joules_est"`
	JoulesPerRequest *float64 `json:"joules_per_request"`
	JoulesPer1kOut   *float64 `json:"joules_per_1k_output_tokens"`
}

type llmEnergyResponse struct {
	Estimated bool   `json:"estimated"` // always true
	Unit      string `json:"unit"`      // "J"
	View      string `json:"view"`
	Day       string `json:"day"` // the UTC day the figures cover
	// Today is null when the day has no request at all.
	Today *llmEnergyTotal `json:"today"`
	Rows  []llmEnergyRow  `json:"rows"`
	// Truncated: more than llmEnergyMaxRows rows exist, and Today covers
	// only those returned.
	Truncated bool `json:"truncated,omitempty"`
}

// llmEnergy serves the figure and keeps the last answer for ttl.
type llmEnergy struct {
	ops *well.Lazy // unheaded_ops as ops_reader; shared with the compliance reads
	ttl time.Duration
	log *logger.Logger

	// read and now are replaced by tests.
	read func(ctx context.Context, day string, limit int) ([]llmEnergyRow, error)
	now  func() time.Time

	mu     sync.Mutex
	cached *llmEnergyResponse
	at     time.Time
}

func newLLMEnergy(ops *well.Lazy, ttl time.Duration, log *logger.Logger) *llmEnergy {
	if ttl <= 0 {
		ttl = defaultLLMEnergyCache
	}
	e := &llmEnergy{ops: ops, ttl: ttl, log: log, now: time.Now}
	e.read = e.readView
	return e
}

// readView reads the view on the dashboard's ops_reader connection.
func (e *llmEnergy) readView(ctx context.Context, day string, limit int) ([]llmEnergyRow, error) {
	db, err := e.ops.DB(ctx)
	if err != nil {
		return nil, err
	}
	return queryLLMEnergy(ctx, db, day, limit)
}

// queryLLMEnergy runs the one statement: a day's rows of the view.
func queryLLMEnergy(ctx context.Context, db *sql.DB, day string, limit int) ([]llmEnergyRow, error) {
	rows, err := db.QueryContext(ctx, llmEnergySQL, day, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []llmEnergyRow
	for rows.Next() {
		var (
			r             llmEnergyRow
			joules, jr, k sql.NullFloat64
			tokens        sql.NullInt64
		)
		if err := rows.Scan(&r.Backend, &r.Model, &r.TaskFamily, &r.Requests, &r.WithEstimate,
			&joules, &tokens, &jr, &k); err != nil {
			return nil, err
		}
		r.OutputTokens = tokens.Int64
		r.Joules, r.JoulesPerRequest, r.JoulesPer1kOut = nullable(joules), nullable(jr), nullable(k)
		out = append(out, r)
	}
	return out, rows.Err()
}

func nullable(v sql.NullFloat64) *float64 {
	if !v.Valid {
		return nil
	}
	return &v.Float64
}

// figure returns v when it is a usable figure: finite and not negative.
func figure(v *float64) *float64 {
	if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) || *v < 0 {
		return nil
	}
	return v
}

// build turns a day's rows into the answer. A row whose joules are not a
// figure (NaN and Infinity pass the table's CHECK) counts as having no
// estimate, so one bad row cannot poison the day's total.
func buildLLMEnergy(day string, rows []llmEnergyRow) *llmEnergyResponse {
	out := &llmEnergyResponse{Estimated: true, Unit: "J", View: llmEnergyView, Day: day, Rows: []llmEnergyRow{}}
	if len(rows) > llmEnergyMaxRows {
		rows, out.Truncated = rows[:llmEnergyMaxRows], true
	}
	if len(rows) == 0 {
		return out
	}
	var (
		total  llmEnergyTotal
		joules float64
		tokens int64
	)
	for _, r := range rows {
		r.Requests, r.WithEstimate, r.OutputTokens = max(r.Requests, 0), max(r.WithEstimate, 0), max(r.OutputTokens, 0)
		if r.Joules = figure(r.Joules); r.Joules == nil || r.WithEstimate == 0 {
			r.Joules, r.WithEstimate, r.OutputTokens, r.JoulesPerRequest, r.JoulesPer1kOut = nil, 0, 0, nil, nil
		}
		r.JoulesPerRequest, r.JoulesPer1kOut = figure(r.JoulesPerRequest), figure(r.JoulesPer1kOut)
		total.Requests += r.Requests
		total.WithEstimate += r.WithEstimate
		if r.Joules != nil {
			joules += *r.Joules
			tokens += r.OutputTokens
		}
		out.Rows = append(out.Rows, r)
	}
	if total.WithEstimate > 0 && !math.IsInf(joules, 0) {
		perRequest := joules / float64(total.WithEstimate)
		total.Joules, total.JoulesPerRequest = &joules, &perRequest
		if tokens > 0 {
			per1k := 1000 * joules / float64(tokens)
			total.JoulesPer1kOut = &per1k
		}
	}
	out.Today = &total
	return out
}

func (e *llmEnergy) handle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	resp, err := e.answer(r.Context())
	if err != nil {
		// The reason stays in the log: it can name a host or a role.
		e.log.Warn().Err(err).Msg("llm energy: the view was not read")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": llmEnergyNoData})
		return
	}
	_ = json.NewEncoder(w).Encode(resp)
}

// answer returns the cached answer while it is fresh and for the same UTC
// day, and reads the view otherwise. A failed read is not kept.
func (e *llmEnergy) answer(ctx context.Context) (*llmEnergyResponse, error) {
	now := e.now().UTC()
	day := now.Format(time.DateOnly)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cached != nil && e.cached.Day == day && now.Sub(e.at) < e.ttl {
		return e.cached, nil
	}
	ctx, cancel := context.WithTimeout(ctx, wellTimeout)
	defer cancel()
	rows, err := e.read(ctx, day, llmEnergyMaxRows+1)
	if err != nil {
		return nil, err
	}
	e.cached, e.at = buildLLMEnergy(day, rows), now
	return e.cached, nil
}
