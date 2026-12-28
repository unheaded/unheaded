// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package campaigns

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// D1AuthBypass tests authentication bypass vulnerabilities.
type D1AuthBypass struct{}

func (d *D1AuthBypass) Name() string        { return "d1" }
func (d *D1AuthBypass) Description() string { return "Auth Bypass Tests" }

func (d *D1AuthBypass) Run(ctx context.Context, cfg Config) CampaignResult {
	result := CampaignResult{
		Campaign:    "d1",
		Description: "Auth Bypass Tests",
		StartTime:   time.Now(),
	}

	tests := []check{
		{"missing_auth_header", d.testMissingAuthHeader},
		{"malformed_jwt", d.testMalformedJWT},
		{"empty_api_key", d.testEmptyAPIKey},
		{"invalid_api_key", d.testInvalidAPIKey},
		{"bearer_without_token", d.testBearerWithoutToken},
	}
	tokens, notes := tokenChecks(ctx, cfg)
	tests = append(tests, tokens...)
	result.Notes = notes

	runTests(ctx, cfg, &result, tests)
	return result
}

func (d *D1AuthBypass) testMissingAuthHeader(ctx context.Context, cfg Config) *Finding {
	endpoints := []string{"/api/v1/status", "/api/v1/threats"}
	for _, ep := range endpoints {
		resp, err := doHTTPRequest(ctx, cfg.GatewayAddr+ep, "GET", nil, nil)
		if err != nil {
			continue // Service not reachable — skip, don't flag.
		}
		status := resp.StatusCode
		_ = resp.Body.Close()
		if status != http.StatusUnauthorized && status != http.StatusForbidden {
			return &Finding{
				Severity:    "critical",
				Title:       "Endpoint accessible without authentication",
				Description: fmt.Sprintf("%s returned %d without auth header", ep, status),
				Endpoint:    ep,
				Remediation: "Add auth middleware to all non-public endpoints",
			}
		}
	}
	return nil
}

func (d *D1AuthBypass) testMalformedJWT(ctx context.Context, cfg Config) *Finding {
	malformed := []string{
		"not-a-jwt",
		"header.payload",
		"a.b.c",
		"eyJhbGciOiJIUzI1NiJ9.invalid.sig",
	}
	for _, token := range malformed {
		headers := map[string]string{"Authorization": "Bearer " + token}
		resp, err := doHTTPRequest(ctx, cfg.GatewayAddr+"/api/v1/status", "GET", headers, nil)
		if err != nil {
			continue
		}
		status := resp.StatusCode
		_ = resp.Body.Close()
		if status != http.StatusUnauthorized && status != http.StatusForbidden {
			return &Finding{
				Severity:    "critical",
				Title:       "Malformed JWT accepted",
				Description: fmt.Sprintf("Malformed token %q returned %d", truncate(token, 20), status),
				Remediation: "Validate JWT structure and signature before accepting",
			}
		}
	}
	return nil
}

func (d *D1AuthBypass) testEmptyAPIKey(ctx context.Context, cfg Config) *Finding {
	headers := map[string]string{"X-API-Key": ""}
	resp, err := doHTTPRequest(ctx, cfg.GatewayAddr+"/api/v1/status", "GET", headers, nil)
	if err != nil {
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden {
		return &Finding{
			Severity:    "critical",
			Title:       "Empty API key accepted",
			Description: "Empty X-API-Key header returned non-401 response",
			Remediation: "Reject empty API key values",
		}
	}
	return nil
}

func (d *D1AuthBypass) testInvalidAPIKey(ctx context.Context, cfg Config) *Finding {
	headers := map[string]string{"X-API-Key": strings.Repeat("0", 32)}
	resp, err := doHTTPRequest(ctx, cfg.GatewayAddr+"/api/v1/status", "GET", headers, nil)
	if err != nil {
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden {
		return &Finding{
			Severity:    "critical",
			Title:       "Invalid API key accepted",
			Description: "Bogus X-API-Key returned non-401 response",
			Remediation: "Validate API keys against hash store",
		}
	}
	return nil
}

func (d *D1AuthBypass) testBearerWithoutToken(ctx context.Context, cfg Config) *Finding {
	headers := map[string]string{"Authorization": "Bearer "}
	resp, err := doHTTPRequest(ctx, cfg.GatewayAddr+"/api/v1/status", "GET", headers, nil)
	if err != nil {
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden {
		return &Finding{
			Severity:    "high",
			Title:       "Empty bearer token accepted",
			Description: "Bearer header with empty token returned non-401",
			Remediation: "Check for non-empty token after Bearer prefix",
		}
	}
	return nil
}

// doHTTPRequest is a helper for making HTTP requests with custom headers.
func doHTTPRequest(ctx context.Context, url, method string, headers map[string]string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, // #nosec G402 -- Lich TLS-audit campaign: probing the target's TLS posture IS the test
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close() // #nosec G104 -- draining and closing a response body; a close error cannot change the outcome
	return resp, nil
}

// doHTTPRequestWithBody is a helper for POST requests with a body.
func doHTTPRequestWithBody(ctx context.Context, url, method, contentType, body string, headers map[string]string) (*http.Response, error) {
	if headers == nil {
		headers = make(map[string]string)
	}
	headers["Content-Type"] = contentType
	return doHTTPRequest(ctx, url, method, headers, strings.NewReader(body))
}
