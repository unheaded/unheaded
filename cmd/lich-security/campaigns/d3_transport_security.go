// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package campaigns

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"strings"
	"time"
)

// D3TransportSecurity tests transport layer security.
type D3TransportSecurity struct{}

func (d *D3TransportSecurity) Name() string        { return "d3" }
func (d *D3TransportSecurity) Description() string { return "Transport Security" }

func (d *D3TransportSecurity) Run(ctx context.Context, cfg Config) CampaignResult {
	result := CampaignResult{
		Campaign:    "d3",
		Description: "Transport Security",
		StartTime:   time.Now(),
	}

	tests := []check{
		{"plaintext_grpc", d.testPlaintextGRPC},
		{"weak_tls_version", d.testWeakTLSVersion},
		{"hsts_header", d.testHSTSHeader},
	}

	runTests(ctx, cfg, &result, tests)
	return result
}

func (d *D3TransportSecurity) testPlaintextGRPC(ctx context.Context, cfg Config) *Finding {
	// Attempt plaintext TCP connection to Wotan gRPC port.
	conn, err := net.DialTimeout("tcp", cfg.WotanAddr, 5*time.Second)
	if err != nil {
		return notTested
	}
	defer conn.Close()

	// Send HTTP/2 preface (plaintext) to see if server accepts it.
	preface := []byte("PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n")
	_, _ = conn.Write(preface)

	buf := make([]byte, 1024)
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	n, err := conn.Read(buf)
	if err != nil {
		return nil // Connection reset is good — server rejected plaintext.
	}

	// If we got a valid HTTP/2 settings frame, plaintext is accepted.
	if n > 0 && buf[3] == 0x04 { // SETTINGS frame type
		return &Finding{
			Severity:    "critical",
			Title:       "Plaintext gRPC accepted",
			Description: "Wotan gRPC port accepts plaintext HTTP/2 connections",
			Endpoint:    cfg.WotanAddr,
			Remediation: "Require TLS for all gRPC connections",
		}
	}
	return nil
}

func (d *D3TransportSecurity) testWeakTLSVersion(_ context.Context, cfg Config) *Finding {
	probe := &tls.Config{
		InsecureSkipVerify: true, // #nosec G402 -- Lich TLS-audit campaign: probing the target's TLS posture IS the test
	}
	dial := func() error {
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", extractHost(cfg.GatewayAddr), probe.Clone())
		if err == nil {
			_ = conn.Close()
		}
		return err
	}
	// A gateway that speaks no TLS at all refuses the old versions too.
	if dial() != nil {
		return notTested
	}
	for _, ver := range []uint16{tls.VersionTLS10, tls.VersionTLS11} {
		probe.MinVersion, probe.MaxVersion = ver, ver
		if dial() == nil {
			verName := "TLS 1.0"
			if ver == tls.VersionTLS11 {
				verName = "TLS 1.1"
			}
			return &Finding{
				Severity:    "high",
				Title:       fmt.Sprintf("%s connection accepted", verName),
				Description: fmt.Sprintf("Gateway accepts deprecated %s connections", verName),
				Remediation: "Set MinVersion to tls.VersionTLS12",
			}
		}
	}
	return nil
}

func (d *D3TransportSecurity) testHSTSHeader(ctx context.Context, cfg Config) *Finding {
	// Browsers ignore the header on a plaintext answer.
	if !strings.HasPrefix(cfg.GatewayAddr, "https://") {
		return notTested
	}
	resp, err := doHTTPRequest(ctx, cfg.GatewayAddr+"/health", "GET", nil, nil)
	if err != nil {
		return notTested
	}
	if resp.Header.Get("Strict-Transport-Security") == "" {
		return &Finding{
			Severity:    "medium",
			Title:       "No Strict-Transport-Security header",
			Description: "The gateway's HTTPS answer does not tell browsers to stay on HTTPS",
			Endpoint:    "/health",
			Remediation: "Send Strict-Transport-Security on every HTTPS answer",
		}
	}
	return nil
}

func extractHost(addr string) string {
	// Remove scheme.
	addr = removePrefix(addr, "https://")
	addr = removePrefix(addr, "http://")
	// Add default port if missing.
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return addr + ":443"
	}
	return addr
}

func removePrefix(s, prefix string) string {
	if len(s) >= len(prefix) && s[:len(prefix)] == prefix {
		return s[len(prefix):]
	}
	return s
}
