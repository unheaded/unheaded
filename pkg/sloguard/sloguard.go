// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

// Package sloguard is the Kingdom SLO guard (ADR-100): before and while a
// deploy or a chaos experiment runs, every page: true SLO in
// observability/alerting/policy.yaml must be below the fast burn tier,
// slo:error_ratio:5m < 14.4 x (1 - objective). A missing or unreadable
// series counts as bad (ADR-100: missing is bad), and an unreachable
// Victoria is an error the caller treats as a failed guard, never as a
// pass.
//
// With start_grace in the policy every SLO counts as good while Prometheus
// has only just started to judge. That is no steady state, so the guard
// refuses until the grace is over (Evaluated, StartEvaluations).
//
// Used by Sword's canary analysis (S-REAL-STEEL D-06) and by Yaldabaoth's
// steady-state hypothesis (D-20).
package sloguard

import (
	"context"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"unheaded/pkg/vmquery"
)

// FastBurn is ADR-100's fast tier: 2% of a 30-day budget in an hour.
const FastBurn = 14.4

const (
	maxPolicy    = 1 << 20
	errorRatio5m = "slo:error_ratio:5m"
)

// Evaluated is the series cmd/alert-policy's rules record at each evaluation,
// once a minute: how many there are in the last start_grace says whether the
// SLOs are judged or still given as good.
const Evaluated = "slo:evaluated"

// StartEvaluations is how many of the last grace's evaluations there must be
// before the SLOs are judged: all but two, so that one late evaluation in a
// running Prometheus does not open the grace again.
func StartEvaluations(grace time.Duration) int { return int(grace.Minutes()) - 2 }

var startGraceRe = regexp.MustCompile(`^[0-9]{1,3}m$`)

var sloNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// SLO is one page: true objective.
type SLO struct {
	Name      string  `yaml:"name"`
	Objective float64 `yaml:"objective"` // percent, 0 < objective < 100
	Page      bool    `yaml:"page"`
}

// Threshold is the error ratio at which this SLO burns at the fast tier.
func (s SLO) Threshold() float64 { return FastBurn * (1 - s.Objective/100) }

// LoadPolicy reads the page: true SLOs from the alerting policy. A policy
// with none is an error: a guard that guards nothing would always pass.
// grace is its start_grace, 0 without one.
func LoadPolicy(path string) (slos []SLO, grace time.Duration, err error) {
	f, err := os.Open(path) // #nosec G304 -- the operator-configured policy file
	if err != nil {
		return nil, 0, fmt.Errorf("sloguard: %w", err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxPolicy+1))
	if err != nil {
		return nil, 0, fmt.Errorf("sloguard: %w", err)
	}
	if len(data) > maxPolicy { // cut, it could lose an SLO and still parse
		return nil, 0, fmt.Errorf("sloguard: %s: larger than %d bytes", path, maxPolicy)
	}
	var p struct {
		SLOs       []SLO  `yaml:"slos"`
		StartGrace string `yaml:"start_grace"`
	}
	if err := yaml.Unmarshal(data, &p); err != nil {
		return nil, 0, fmt.Errorf("sloguard: %s: %w", path, err)
	}
	if p.StartGrace != "" {
		if grace, err = time.ParseDuration(p.StartGrace); err != nil || !startGraceRe.MatchString(p.StartGrace) || StartEvaluations(grace) < 1 {
			return nil, 0, fmt.Errorf("sloguard: %s: start_grace %q: want <n>m, over 2m", path, p.StartGrace)
		}
	}
	seen := map[string]bool{}
	var out []SLO
	for _, s := range p.SLOs {
		if !sloNameRe.MatchString(s.Name) {
			return nil, 0, fmt.Errorf("sloguard: SLO name %q is not a plain name", s.Name)
		}
		if seen[s.Name] {
			return nil, 0, fmt.Errorf("sloguard: SLO %q listed twice", s.Name)
		}
		seen[s.Name] = true
		if !s.Page {
			continue
		}
		if s.Objective <= 0 || s.Objective >= 100 || math.IsNaN(s.Objective) {
			return nil, 0, fmt.Errorf("sloguard: SLO %q objective %v: want 0 < objective < 100", s.Name, s.Objective)
		}
		out = append(out, s)
	}
	if len(out) == 0 {
		return nil, 0, fmt.Errorf("sloguard: %s has no page: true SLO to guard", path)
	}
	return out, grace, nil
}

// Guard checks the page SLOs against Victoria.
type Guard struct {
	vm    *vmquery.Client
	slos  []SLO
	grace time.Duration
}

// New makes a Guard over the policy at policyPath, querying vmURL.
func New(vmURL, policyPath string) (*Guard, error) {
	u, err := url.Parse(vmURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return nil, fmt.Errorf("sloguard: bad Victoria URL %q", vmURL)
	}
	slos, grace, err := LoadPolicy(policyPath)
	if err != nil {
		return nil, err
	}
	vm, err := vmquery.New(vmURL, nil)
	if err != nil {
		return nil, fmt.Errorf("sloguard: %w", err)
	}
	return &Guard{vm: vm, slos: slos, grace: grace}, nil
}

// SLOs returns the guarded objectives.
func (g *Guard) SLOs() []SLO { return append([]SLO(nil), g.slos...) }

// Verdict is one check.
type Verdict struct {
	OK      bool               `json:"ok"`
	Burning []string           `json:"burning,omitempty"`
	Missing []string           `json:"missing,omitempty"`
	Values  map[string]float64 `json:"values,omitempty"`
	Reason  string             `json:"reason,omitempty"`
}

// Check reads slo:error_ratio:5m once. err is set when Victoria could not
// answer; the verdict is then not OK either.
func (g *Guard) Check(ctx context.Context) (Verdict, error) {
	values, err := g.query(ctx)
	if err != nil {
		return Verdict{Reason: "SLO guard cannot read Victoria: " + err.Error()}, err
	}
	if g.grace > 0 {
		n, err := g.evaluated(ctx)
		if err != nil {
			return Verdict{Reason: "SLO guard cannot read Victoria: " + err.Error()}, err
		}
		if want := StartEvaluations(g.grace); n < want {
			return Verdict{Reason: fmt.Sprintf("the SLOs have been judged %d of the last %s, want %d: the stack is starting, and they count as good until then", n, g.grace, want)}, nil
		}
	}
	v := Verdict{Values: map[string]float64{}}
	for _, s := range g.slos {
		raw, ok := values[s.Name]
		val, perr := strconv.ParseFloat(raw, 64)
		if !ok || perr != nil || math.IsNaN(val) || math.IsInf(val, 0) || val < 0 {
			v.Missing = append(v.Missing, s.Name)
			continue
		}
		v.Values[s.Name] = val
		if val > s.Threshold() {
			v.Burning = append(v.Burning, s.Name)
		}
	}
	sort.Strings(v.Burning)
	sort.Strings(v.Missing)
	v.OK = len(v.Burning) == 0 && len(v.Missing) == 0
	var parts []string
	for _, n := range v.Burning {
		parts = append(parts, fmt.Sprintf("%s burning (error ratio %.4f over the 14.4x fast tier)", n, v.Values[n]))
	}
	for _, n := range v.Missing {
		parts = append(parts, n+" has no slo:error_ratio:5m series (missing counts as bad)")
	}
	v.Reason = strings.Join(parts, "; ")
	return v, nil
}

// evaluated is how many evaluations the last grace holds; none is 0.
func (g *Guard) evaluated(ctx context.Context) (int, error) {
	samples, err := g.vm.Instant(ctx, fmt.Sprintf("max(count_over_time(%s[%dm]))", Evaluated, int(g.grace.Minutes())))
	if err != nil || len(samples) == 0 {
		return 0, err
	}
	n, err := strconv.ParseFloat(samples[0].Raw, 64)
	if err != nil || math.IsNaN(n) {
		return 0, fmt.Errorf("%s: unreadable count %q", Evaluated, samples[0].Raw)
	}
	return int(n), nil
}

func (g *Guard) query(ctx context.Context) (map[string]string, error) {
	samples, err := g.vm.Instant(ctx, errorRatio5m)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, sm := range samples {
		out[sm.Metric["slo"]] = sm.Raw
	}
	return out, nil
}
