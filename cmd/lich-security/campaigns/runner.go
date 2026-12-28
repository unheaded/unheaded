// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// Package campaigns implements the 6 Lich offensive security campaigns.
package campaigns

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Config holds connection details for the Unheaded stack.
type Config struct {
	GatewayAddr   string
	WotanAddr     string
	DashboardAddr string

	// What the token checks of D1 sign with: the private key of a service that
	// the tested service trusts and lets call it. Without it they do not run.
	TokenKeyFile  string
	TokenCaller   string // that service's name
	TokenAudience string // the tested service's name
	TokenURL      string // a guarded URL of it; empty: the gateway's /api/v1/status
}

// Finding represents a security issue discovered during a campaign.
type Finding struct {
	ID          string `json:"id"`
	Severity    string `json:"severity"` // critical, high, medium, low
	Title       string `json:"title"`
	Description string `json:"description"`
	Remediation string `json:"remediation"`
	Endpoint    string `json:"endpoint,omitempty"`
}

// CampaignResult holds the outcome of a single campaign run.
type CampaignResult struct {
	Campaign    string        `json:"campaign"`
	Description string        `json:"description"`
	StartTime   time.Time     `json:"start_time"`
	Duration    time.Duration `json:"duration"`
	TestsRun    int           `json:"tests_run"`
	TestsPassed int           `json:"tests_passed"`
	NotTested   []string      `json:"not_tested,omitempty"` // tests that had nothing to look at
	Notes       []string      `json:"notes,omitempty"`      // what is not tested by design, and why
	Findings    []Finding     `json:"findings"`
	Error       string        `json:"error,omitempty"`
}

// Campaign is the interface all Lich campaigns implement.
type Campaign interface {
	Name() string
	Description() string
	Run(ctx context.Context, cfg Config) CampaignResult
}

// check is one test of a campaign: a finding, nil for a pass, or notTested.
type check struct {
	name string
	fn   func(ctx context.Context, cfg Config) *Finding
}

// notTested is the answer of a check that had nothing to look at (the target
// does not answer, there is no source tree): neither a finding nor a pass.
var notTested = &Finding{}

// runTests runs checks and counts them into result.
func runTests(ctx context.Context, cfg Config, result *CampaignResult, checks []check) {
	for i, c := range checks {
		switch f := c.fn(ctx, cfg); f {
		case notTested:
			result.NotTested = append(result.NotTested, c.name)
		case nil:
			result.TestsRun++
			result.TestsPassed++
		default:
			result.TestsRun++
			f.ID = fmt.Sprintf("%s-%03d", strings.ToUpper(result.Campaign), i+1)
			result.Findings = append(result.Findings, *f)
		}
	}
	result.Duration = time.Since(result.StartTime)
}

// Runner manages campaign execution.
type Runner struct {
	cfg       Config
	campaigns map[string]Campaign
}

// gatewayOnly are the campaigns that test nothing without the gateway.
var gatewayOnly = map[string]bool{"d1": true, "d2": true, "d5": true, "d6": true}

// NewRunner creates a runner with all 6 campaigns registered.
func NewRunner(cfg Config) *Runner {
	r := &Runner{
		cfg:       cfg,
		campaigns: make(map[string]Campaign),
	}
	r.campaigns["d1"] = &D1AuthBypass{}
	r.campaigns["d2"] = &D2Injection{}
	r.campaigns["d3"] = &D3TransportSecurity{}
	r.campaigns["d4"] = &D4Secrets{}
	r.campaigns["d5"] = &D5PrivilegeEscalation{}
	r.campaigns["d6"] = &D6DenialOfService{}
	return r
}

// Run executes the selected campaigns and returns results.
func (r *Runner) Run(ctx context.Context, selected []string) []CampaignResult {
	var results []CampaignResult
	for _, name := range selected {
		c, ok := r.campaigns[name]
		if !ok {
			results = append(results, CampaignResult{
				Campaign: name,
				Error:    fmt.Sprintf("unknown campaign: %s", name),
			})
			continue
		}
		if gatewayOnly[name] {
			// A request that fails is skipped by its test and counts as passed.
			if _, err := doHTTPRequest(ctx, r.cfg.GatewayAddr+"/health", "GET", nil, nil); err != nil {
				results = append(results, CampaignResult{
					Campaign:    name,
					Description: c.Description(),
					Error:       fmt.Sprintf("nothing tested, the gateway does not answer: %v", err),
				})
				continue
			}
		}
		result := c.Run(ctx, r.cfg)
		results = append(results, result)
	}
	return results
}

// GenerateReport produces a Markdown security audit report from campaign results.
func GenerateReport(results []CampaignResult) string {
	var b strings.Builder

	b.WriteString("# Lich Security Audit Report\n\n")
	fmt.Fprintf(&b, "**Generated:** %s\n\n", time.Now().UTC().Format(time.RFC3339))

	// Executive summary.
	totalTests := 0
	totalPassed := 0
	totalFindings := 0
	incomplete := false
	for _, r := range results {
		if r.Error != "" || len(r.NotTested) > 0 {
			incomplete = true
		}
		totalTests += r.TestsRun
		totalPassed += r.TestsPassed
		totalFindings += len(r.Findings)
	}

	b.WriteString("## Executive Summary\n\n")
	fmt.Fprintf(&b, "- **Campaigns run:** %d\n", len(results))
	fmt.Fprintf(&b, "- **Total tests:** %d\n", totalTests)
	fmt.Fprintf(&b, "- **Tests passed:** %d\n", totalPassed)
	fmt.Fprintf(&b, "- **Total findings:** %d\n", totalFindings)
	for _, r := range results {
		if r.Error != "" {
			fmt.Fprintf(&b, "- **%s did not run:** %s\n", r.Campaign, r.Error)
		}
		if len(r.NotTested) > 0 {
			fmt.Fprintf(&b, "- **%s did not test:** %s\n", r.Campaign, strings.Join(r.NotTested, ", "))
		}
		for _, n := range r.Notes {
			fmt.Fprintf(&b, "- **%s:** %s\n", r.Campaign, n)
		}
	}
	b.WriteString("\n")

	// Campaign results.
	b.WriteString("## Campaign Results\n\n")
	b.WriteString("| Campaign | Status | Tests | Passed | Findings | Duration |\n")
	b.WriteString("|----------|--------|-------|--------|----------|----------|\n")
	for _, r := range results {
		status := "PASS"
		if len(r.NotTested) > 0 {
			status = "INCOMPLETE"
		}
		if len(r.Findings) > 0 {
			status = "FAIL"
		}
		if r.Error != "" {
			status = "ERROR"
		}
		fmt.Fprintf(&b, "| %s | %s | %d | %d | %d | %s |\n",
			r.Campaign, status, r.TestsRun, r.TestsPassed, len(r.Findings),
			r.Duration.Round(time.Millisecond))
	}
	b.WriteString("\n")

	// Detailed findings.
	if totalFindings > 0 {
		b.WriteString("## Detailed Findings\n\n")
		for _, r := range results {
			for _, f := range r.Findings {
				fmt.Fprintf(&b, "### %s — %s\n\n", f.ID, f.Title)
				fmt.Fprintf(&b, "- **Severity:** %s\n", f.Severity)
				fmt.Fprintf(&b, "- **Campaign:** %s\n", r.Campaign)
				if f.Endpoint != "" {
					fmt.Fprintf(&b, "- **Endpoint:** %s\n", f.Endpoint)
				}
				fmt.Fprintf(&b, "- **Description:** %s\n", f.Description)
				fmt.Fprintf(&b, "- **Remediation:** %s\n\n", f.Remediation)
			}
		}
	} else if incomplete {
		b.WriteString("## Findings\n\nNo verdict: not every test ran.\n\n")
	} else {
		b.WriteString("## Findings\n\nNo security findings. All campaigns passed.\n\n")
	}

	b.WriteString("---\n\n")
	b.WriteString("*Report generated by Lich Security Test Suite*\n")

	return b.String()
}
