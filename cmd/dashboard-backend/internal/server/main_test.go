// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package server

import (
	"os"
	"testing"

	"unheaded/cmd/dashboard-backend/internal/health"
)

// A started server asks its default health targets, which are the live Wotan
// and timeguru of a host that runs them: here nothing answers at them.
func TestMain(m *testing.M) {
	for name := range health.DefaultServiceEndpoints {
		health.DefaultServiceEndpoints[name] = "127.0.0.1:1"
	}
	os.Exit(m.Run())
}

// testConfig is the default configuration on a free loopback port: the
// default port is the live dashboard's on a host that runs one.
func testConfig() *Config {
	cfg := DefaultConfig()
	cfg.ListenAddr = "127.0.0.1:0"
	return cfg
}
