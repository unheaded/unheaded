// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build wellint

package main

// Runs only under scripts/well/test-zhen-app.sh, against its throwaway server.
// Never point it at the real Well.

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestWell_TheProgramConnects: the settings an environment file holds reach
// the Well, and /health and the start line say so.
func TestWell_TheProgramConnects(t *testing.T) {
	port := os.Getenv("WELL_TEST_ZHEN_APP_PORT")
	if port == "" {
		t.Skip("WELL_TEST_ZHEN_APP_PORT not set (run scripts/well/test-zhen-app.sh)")
	}
	if port == "5432" {
		t.Fatal("5432 is the live Well's port")
	}
	cmd, stderr, resp := start(t, filepath.Join(rundir(t), "app.sock"), "ZHEN_DB_HOST=127.0.0.1", "ZHEN_DB_PORT="+port,
		"ZHEN_DB_PASSWORD="+os.Getenv("WELL_TEST_ZHEN_APP_PASSWORD"), "ZHEN_DB_SSLMODE=verify-full",
		"ZHEN_DB_SSLROOTCERT="+os.Getenv("WELL_TEST_ZHEN_APP_CA"))
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || !strings.Contains(string(body), `"well_connected":true`) {
		t.Errorf("/health: %s %v", body, err)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait() // before its log is read
	if s := stderr.String(); !strings.Contains(s, `"well_connected":true`) || strings.Contains(s, os.Getenv("WELL_TEST_ZHEN_APP_PASSWORD")) {
		t.Errorf("log %s", s)
	}
}
