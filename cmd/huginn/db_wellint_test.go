// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build wellint

package main

import (
	"os"
	"testing"
)

// The TLS queries against a real server, logged in as huginn_reader
// (pg_monitor): scripts/well/test-config.sh sets HUGINN_TEST_DSN to its
// throwaway Well. Never the live one.
func TestCollectTLS(t *testing.T) {
	dsn := os.Getenv("HUGINN_TEST_DSN")
	if dsn == "" {
		t.Skip("HUGINN_TEST_DSN not set")
	}
	s := newDBCollector([]DBConfig{{Name: "well", DSN: dsn}}).collect()
	if len(s) != 1 || s[0].Up != 1 {
		t.Fatalf("not up: %+v", s)
	}
	own := false
	for _, c := range s[0].SSL {
		own = own || (c.Version == "TLSv1.3" && c.N >= 1)
	}
	if !own {
		t.Errorf("huginn's own TLS 1.3 connection is not counted: %+v", s[0].SSL)
	}
	got := map[string]string{}
	for _, p := range s[0].Settings {
		got[p.Name] = p.Value
	}
	if got["ssl_min_protocol_version"] == "" || got["ssl"] != "on" || (got["ssl_ecdh_curve"] == "" && got["ssl_groups"] == "") {
		t.Errorf("settings: %v", got)
	}
}
