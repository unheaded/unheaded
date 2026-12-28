// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package ebpf

import "testing"

func TestDefaultLoaderConfig(t *testing.T) {
	cfg := DefaultLoaderConfig()

	if cfg.PinPath != "/sys/fs/bpf" {
		t.Errorf("expected pin path '/sys/fs/bpf', got '%s'", cfg.PinPath)
	}
	if cfg.VerifierLogSize != 64*1024 {
		t.Errorf("expected verifier log size %d, got %d", 64*1024, cfg.VerifierLogSize)
	}
	if !cfg.AllowRlimit {
		t.Error("expected AllowRlimit to be true")
	}
	if !cfg.MetricsEnabled {
		t.Error("expected MetricsEnabled to be true")
	}
}

func TestDefaultPrograms(t *testing.T) {
	programs := DefaultPrograms()

	if len(programs) == 0 {
		t.Error("expected at least one default program")
	}

	for _, p := range programs {
		if p.Name == "" {
			t.Error("program name should not be empty")
		}
		if p.Path == "" {
			t.Error("program path should not be empty")
		}
	}
}
