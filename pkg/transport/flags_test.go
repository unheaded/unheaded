// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package transport

import (
	"flag"
	"testing"
	"time"
)

func TestRegisterFlags(t *testing.T) {
	cfg := DefaultConfig()
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	RegisterFlags(fs, &cfg)

	// Verify all flags exist
	expectedFlags := []string{"transport", "wotan-grpc-addr", "wotan-http-addr", "connect-timeout", "fallback"}
	for _, name := range expectedFlags {
		if fs.Lookup(name) == nil {
			t.Errorf("flag %q not registered", name)
		}
	}
}

func TestRegisterFlags_Parsing(t *testing.T) {
	cfg := DefaultConfig()
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	RegisterFlags(fs, &cfg)

	err := fs.Parse([]string{
		"-transport", "grpc",
		"-wotan-grpc-addr", "wotan.local:18001",
		"-wotan-http-addr", "http://wotan.local:18000",
		"-connect-timeout", "10s",
		"-fallback=false",
	})
	if err != nil {
		t.Fatalf("Parse error: %v", err)
	}

	if cfg.Type != GRPC {
		t.Errorf("Type = %q, want %q", cfg.Type, GRPC)
	}
	if cfg.WotanGRPCAddr != "wotan.local:18001" {
		t.Errorf("WotanGRPCAddr = %q, want %q", cfg.WotanGRPCAddr, "wotan.local:18001")
	}
	if cfg.WotanHTTPAddr != "http://wotan.local:18000" {
		t.Errorf("WotanHTTPAddr = %q, want %q", cfg.WotanHTTPAddr, "http://wotan.local:18000")
	}
	if cfg.ConnectTimeout != 10*time.Second {
		t.Errorf("ConnectTimeout = %v, want %v", cfg.ConnectTimeout, 10*time.Second)
	}
	if cfg.FallbackEnabled {
		t.Error("FallbackEnabled = true, want false")
	}
}

// clearEnv empties what ConfigFromEnv reads, whatever the shell has set.
func clearEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"TRANSPORT_TYPE", "WOTAN_GRPC_ADDR", "WOTAN_ADDR", "WOTAN_HTTP_ADDR", "CONNECT_TIMEOUT"} {
		t.Setenv(k, "")
	}
}

func TestConfigFromEnv(t *testing.T) {
	cfg := DefaultConfig()

	clearEnv(t)
	t.Setenv("TRANSPORT_TYPE", "http")
	t.Setenv("WOTAN_GRPC_ADDR", "grpc.test:9999")
	t.Setenv("WOTAN_HTTP_ADDR", "http://http.test:8888")
	t.Setenv("CONNECT_TIMEOUT", "15s")

	ConfigFromEnv(&cfg)

	if cfg.Type != HTTP {
		t.Errorf("Type = %q, want %q", cfg.Type, HTTP)
	}
	if cfg.WotanGRPCAddr != "grpc.test:9999" {
		t.Errorf("WotanGRPCAddr = %q, want %q", cfg.WotanGRPCAddr, "grpc.test:9999")
	}
	if cfg.WotanHTTPAddr != "http://http.test:8888" {
		t.Errorf("WotanHTTPAddr = %q, want %q", cfg.WotanHTTPAddr, "http://http.test:8888")
	}
	if cfg.ConnectTimeout != 15*time.Second {
		t.Errorf("ConnectTimeout = %v, want %v", cfg.ConnectTimeout, 15*time.Second)
	}
}

func TestConfigFromEnv_EmptyDoesNotOverride(t *testing.T) {
	cfg := DefaultConfig()

	clearEnv(t)
	ConfigFromEnv(&cfg)
	if cfg != DefaultConfig() {
		t.Errorf("empty variables changed the defaults: %+v", cfg)
	}
}

func TestConfigFromEnv_InvalidDuration(t *testing.T) {
	cfg := DefaultConfig()
	clearEnv(t)
	t.Setenv("CONNECT_TIMEOUT", "not-a-duration")
	ConfigFromEnv(&cfg)
	if cfg.ConnectTimeout != 5*time.Second {
		t.Errorf("ConnectTimeout = %v, want the default 5s: an invalid duration is ignored", cfg.ConnectTimeout)
	}
}

// WOTAN_ADDR is what docker-compose sets. ConfigFromEnv only read
// WOTAN_HTTP_ADDR, which nothing sets, so the HTTP address silently stayed
// at the localhost default inside every container.
func TestConfigFromEnv_WotanAddr(t *testing.T) {
	tests := []struct {
		name     string
		addr     string
		httpAddr string
		want     string
	}{
		{"bare host:port gets a scheme", "wotan:18000", "", "http://wotan:18000"},
		{"url passes through", "http://wotan:18000", "", "http://wotan:18000"},
		{"https preserved", "https://wotan:18000", "", "https://wotan:18000"},
		{"explicit WOTAN_HTTP_ADDR wins", "wotan:18000", "http://other:9999", "http://other:9999"},
		{"unset leaves the default", "", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("WOTAN_ADDR", tt.addr)
			t.Setenv("WOTAN_HTTP_ADDR", tt.httpAddr)

			cfg := DefaultConfig()
			def := cfg.WotanHTTPAddr
			ConfigFromEnv(&cfg)

			want := tt.want
			if want == "" {
				want = def
			}
			if cfg.WotanHTTPAddr != want {
				t.Errorf("WotanHTTPAddr = %q, want %q", cfg.WotanHTTPAddr, want)
			}
		})
	}
}

// A flag given at its default value still counts as given: that is what lets
// it outrank the environment.
func TestFlagWasSet(t *testing.T) {
	old := flag.CommandLine
	t.Cleanup(func() { flag.CommandLine = old })
	flag.CommandLine = flag.NewFlagSet("x", flag.ContinueOnError)
	flag.String("wotan-addr", "localhost:18000", "")
	flag.String("wotan-http-addr", "", "")
	if err := flag.CommandLine.Parse([]string{"-wotan-addr", "localhost:18000"}); err != nil {
		t.Fatal(err)
	}
	if !FlagWasSet("wotan-addr") || FlagWasSet("wotan-http-addr") || FlagWasSet("nope") {
		t.Errorf("wotan-addr %v, wotan-http-addr %v, nope %v; want only the first", FlagWasSet("wotan-addr"), FlagWasSet("wotan-http-addr"), FlagWasSet("nope"))
	}
}
