// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package baremetal

import (
	"context"
	"testing"
	"time"

	"unheaded/pkg/baremetal/ipmi"
)

func TestNewProvisioner(t *testing.T) {
	t.Run("default config", func(t *testing.T) {
		// Use TestConfig to avoid creating real directories
		p, err := NewProvisioner(TestConfig())
		if err != nil {
			t.Fatalf("NewProvisioner() error = %v", err)
		}
		if p == nil {
			t.Fatal("NewProvisioner() returned nil")
		}
	})

	t.Run("custom config", func(t *testing.T) {
		config := TestConfig()
		config.ProvisionTimeout = 60 * time.Minute

		p, err := NewProvisioner(config)
		if err != nil {
			t.Fatalf("NewProvisioner() error = %v", err)
		}
		if p == nil {
			t.Fatal("NewProvisioner() returned nil")
		}
	})
}

func TestMachineSpec_Validation(t *testing.T) {
	p, err := NewProvisioner(TestConfig())
	if err != nil {
		t.Fatalf("NewProvisioner() error = %v", err)
	}
	ctx := context.Background()

	tests := []struct {
		name    string
		spec    *MachineSpec
		wantErr bool
	}{
		{
			name:    "nil spec",
			spec:    nil,
			wantErr: true,
		},
		{
			name:    "empty ID",
			spec:    &MachineSpec{MACAddress: "00:11:22:33:44:55"},
			wantErr: true,
		},
		{
			name:    "empty MAC",
			spec:    &MachineSpec{ID: "machine-1"},
			wantErr: true,
		},
		{
			name: "valid spec",
			spec: &MachineSpec{
				ID:          "machine-1",
				MACAddress:  "00:11:22:33:44:55",
				IPMIAddress: "10.0.0.100",
				Hostname:    "worker-1",
			},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := p.Provision(ctx, tt.spec)
			if (err != nil) != tt.wantErr {
				t.Errorf("Provision() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestDefaultConfig(t *testing.T) {
	config := DefaultConfig()

	if config == nil {
		t.Fatal("DefaultConfig() returned nil")
	}

	if config.ProvisionTimeout <= 0 {
		t.Errorf("ProvisionTimeout should be positive, got %v", config.ProvisionTimeout)
	}

	if config.HeartbeatInterval <= 0 {
		t.Errorf("HeartbeatInterval should be positive, got %v", config.HeartbeatInterval)
	}

	if config.PXE == nil {
		t.Error("PXE config should not be nil")
	}

	if config.Image == nil {
		t.Error("Image config should not be nil")
	}

	if config.Discovery == nil {
		t.Error("Discovery config should not be nil")
	}
}

func TestBareMetalProvisioner_ListMachines(t *testing.T) {
	p, err := NewProvisioner(TestConfig())
	if err != nil {
		t.Fatalf("NewProvisioner() error = %v", err)
	}

	ctx := context.Background()

	// Initially empty
	machines, err := p.ListMachines(ctx)
	if err != nil {
		t.Fatalf("ListMachines() error = %v", err)
	}
	if len(machines) != 0 {
		t.Errorf("Expected 0 machines, got %d", len(machines))
	}

	// Add a machine
	spec := &MachineSpec{
		ID:          "machine-1",
		MACAddress:  "00:11:22:33:44:55",
		IPMIAddress: "10.0.0.100",
		IPMICredentials: &ipmi.Credentials{
			Username: "admin",
			Password: "password",
		},
	}

	_, err = p.Provision(ctx, spec)
	if err != nil {
		t.Fatalf("Provision() error = %v", err)
	}

	// Now should have one machine
	machines, err = p.ListMachines(ctx)
	if err != nil {
		t.Fatalf("ListMachines() error = %v", err)
	}
	if len(machines) != 1 {
		t.Errorf("Expected 1 machine, got %d", len(machines))
	}
}

func TestBareMetalProvisioner_GetMachine(t *testing.T) {
	p, err := NewProvisioner(TestConfig())
	if err != nil {
		t.Fatalf("NewProvisioner() error = %v", err)
	}
	ctx := context.Background()

	// Non-existent machine
	_, err = p.GetMachine(ctx, "non-existent")
	if err == nil {
		t.Error("Expected error for non-existent machine")
	}

	// Add a machine
	spec := &MachineSpec{
		ID:          "machine-1",
		MACAddress:  "00:11:22:33:44:55",
		IPMIAddress: "10.0.0.100",
	}

	_, err = p.Provision(ctx, spec)
	if err != nil {
		t.Fatalf("Provision() error = %v", err)
	}

	// Now should find it
	machine, err := p.GetMachine(ctx, "machine-1")
	if err != nil {
		t.Fatalf("GetMachine() error = %v", err)
	}
	if machine.Spec.ID != "machine-1" {
		t.Errorf("Expected machine-1, got %s", machine.Spec.ID)
	}
}

func TestBareMetalProvisioner_Deprovision(t *testing.T) {
	p, err := NewProvisioner(TestConfig())
	if err != nil {
		t.Fatalf("NewProvisioner() error = %v", err)
	}
	ctx := context.Background()

	// Non-existent machine
	err = p.Deprovision(ctx, "non-existent")
	if err == nil {
		t.Error("Expected error for non-existent machine")
	}

	// Add a machine
	spec := &MachineSpec{
		ID:          "machine-1",
		MACAddress:  "00:11:22:33:44:55",
		IPMIAddress: "10.0.0.100",
	}

	_, err = p.Provision(ctx, spec)
	if err != nil {
		t.Fatalf("Provision() error = %v", err)
	}

	// Deprovision
	err = p.Deprovision(ctx, "machine-1")
	if err != nil {
		t.Fatalf("Deprovision() error = %v", err)
	}

	// Should no longer exist
	_, err = p.GetMachine(ctx, "machine-1")
	if err == nil {
		t.Error("Expected error for deprovisioned machine")
	}
}
