// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package campaigns

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// D6DenialOfService tests DoS resilience.
type D6DenialOfService struct{}

func (d *D6DenialOfService) Name() string        { return "d6" }
func (d *D6DenialOfService) Description() string { return "Denial of Service" }

func (d *D6DenialOfService) Run(ctx context.Context, cfg Config) CampaignResult {
	result := CampaignResult{
		Campaign:    "d6",
		Description: "Denial of Service",
		StartTime:   time.Now(),
	}

	tests := []check{
		{"large_payload", d.testLargePayload},
		{"connection_exhaustion", d.testConnectionExhaustion},
		{"request_timeout", d.testRequestTimeout},
	}

	runTests(ctx, cfg, &result, tests)
	return result
}

func (d *D6DenialOfService) testLargePayload(ctx context.Context, cfg Config) *Finding {
	// Send a very large request body.
	largeBody := strings.Repeat("A", 100*1024*1024) // 100MB
	resp, err := doHTTPRequestWithBody(ctx,
		cfg.GatewayAddr+"/api/v1/threats",
		"POST", "application/json",
		`{"name":"`+largeBody+`"}`, nil)
	if err != nil {
		return nil // Connection reset/timeout is acceptable.
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusCreated {
		return &Finding{
			Severity:    "high",
			Title:       "No request size limit enforced",
			Description: "100MB payload accepted without rejection",
			Remediation: "Enforce http.MaxBytesReader or request body size limit",
		}
	}
	return nil
}

func (d *D6DenialOfService) testConnectionExhaustion(_ context.Context, cfg Config) *Finding {
	// Open many connections simultaneously.
	const maxConns = 500
	var conns []net.Conn
	var mu sync.Mutex

	for i := 0; i < maxConns; i++ {
		conn, err := net.DialTimeout("tcp", extractHost(cfg.GatewayAddr), 2*time.Second)
		if err != nil {
			break // Connection limit reached (good).
		}
		mu.Lock()
		conns = append(conns, conn)
		mu.Unlock()
	}

	// Clean up.
	for _, c := range conns {
		c.Close() // #nosec G104 -- failure here cannot change the outcome; the significant error is already being returned
	}

	if len(conns) >= maxConns {
		return &Finding{
			Severity:    "medium",
			Title:       "No connection limit enforced",
			Description: fmt.Sprintf("Successfully opened %d simultaneous connections", len(conns)),
			Remediation: "Configure MaxConnsPerHost and connection limits",
		}
	}
	return nil
}

func (d *D6DenialOfService) testRequestTimeout(ctx context.Context, cfg Config) *Finding {
	// Check that requests have a reasonable timeout.
	// Send a request and check the server responds within 30s.
	start := time.Now()
	resp, err := doHTTPRequest(ctx, cfg.GatewayAddr+"/health", "GET", nil, nil)
	elapsed := time.Since(start)
	if err != nil {
		return nil
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close() // #nosec G104 -- draining and closing a response body; a close error cannot change the outcome

	if elapsed > 30*time.Second {
		return &Finding{
			Severity:    "medium",
			Title:       "Health endpoint slow response",
			Description: fmt.Sprintf("Health check took %s (should be <1s)", elapsed),
			Remediation: "Add timeouts to all HTTP handlers",
		}
	}
	return nil
}
