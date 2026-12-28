// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package baremetal

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"unheaded/pkg/baremetal/ipmi"
)

func TestTestConfig(t *testing.T) {
	config := TestConfig()

	if config == nil {
		t.Fatal("TestConfig() returned nil")
	}

	if !config.SkipDirectoryInit {
		t.Error("TestConfig should have SkipDirectoryInit=true")
	}

	if config.PXE == nil {
		t.Fatal("PXE config should not be nil")
	}
	if !config.PXE.SkipDirectoryInit {
		t.Error("PXE config should have SkipDirectoryInit=true")
	}

	if config.Image == nil {
		t.Fatal("Image config should not be nil")
	}
	if !config.Image.SkipDirectoryInit {
		t.Error("Image config should have SkipDirectoryInit=true")
	}

	if config.Discovery == nil {
		t.Error("Discovery config should not be nil")
	}

	if config.ProvisionTimeout != 30*time.Minute {
		t.Errorf("Expected ProvisionTimeout 30m, got %v", config.ProvisionTimeout)
	}

	if config.HeartbeatInterval != 30*time.Second {
		t.Errorf("Expected HeartbeatInterval 30s, got %v", config.HeartbeatInterval)
	}
}

func newTestProvisioner(t *testing.T) *bareMetalProvisioner {
	t.Helper()
	p, err := NewProvisioner(TestConfig())
	if err != nil {
		t.Fatalf("NewProvisioner() error = %v", err)
	}
	return p.(*bareMetalProvisioner)
}

// waitFailed waits until the workflow of id, which runs in the background, has
// failed: no image is there to install.
func waitFailed(t *testing.T, p *bareMetalProvisioner, id string) {
	t.Helper()
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(time.Millisecond) {
		p.mu.RLock()
		state := p.machines[id].State
		p.mu.RUnlock()
		if state == MachineStateFailed {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the workflow of %s is still %s", id, state)
		}
	}
}

// The workflow stops at the first step that fails, records it, and leaves the
// machine failed: with the image missing it never gets to PXE.
func TestRunProvisioningWorkflow_StopsAtTheFirstFailure(t *testing.T) {
	creds := &ipmi.Credentials{Username: "admin", Password: "password"}
	for name, tc := range map[string]struct {
		spec    MachineSpec
		phases  []ProvisionPhase
		message string
	}{
		"no BMC":   {MachineSpec{IPMICredentials: creds}, []ProvisionPhase{PhaseInit, PhasePowerOff, PhaseFailed}, "power off: IPMI address not configured"},
		"no image": {MachineSpec{IPMIAddress: "10.0.0.100", IPMICredentials: creds, ImageRef: "x"}, []ProvisionPhase{PhaseInit, PhasePowerOff, PhaseImagePrepare, PhaseFailed}, "image prepare: image not found: x"},
	} {
		p := newTestProvisioner(t)
		tc.spec.ID = "m"
		machine := &Machine{Spec: &tc.spec, State: MachineStateProvisioning}
		p.initProvisioningStatus("m")
		p.runProvisioningWorkflow(context.Background(), machine)
		status, err := p.GetProvisioningStatus(context.Background(), "m")
		if err != nil {
			t.Fatal(err)
		}
		var phases []ProvisionPhase
		for _, h := range status.PhaseHistory {
			phases = append(phases, h.Phase)
		}
		if !slices.Equal(phases, tc.phases) || machine.State != MachineStateFailed || machine.Error != tc.message || machine.ProvisioningStarted == nil {
			t.Errorf("%s: phases %v, machine %+v", name, phases, machine)
		}
	}
}

// The power calls reach a machine by its id, with its own credentials or the
// default ones. The IPMI client itself sends nothing yet.
func TestPowerCalls(t *testing.T) {
	ctx := context.Background()
	for _, own := range []bool{true, false} {
		p := newTestProvisioner(t)
		creds := &ipmi.Credentials{Username: "admin", Password: "password"}
		spec := &MachineSpec{ID: "m", IPMIAddress: "10.0.0.100"}
		if own {
			spec.IPMICredentials = creds
		} else {
			p.config.DefaultIPMICredentials = creds
		}
		p.machines["m"] = &Machine{Spec: spec, State: MachineStateReady}
		if err := p.Reboot(ctx, "m"); err != nil {
			t.Errorf("Reboot: %v", err)
		}
		if err := p.PowerOn(ctx, "m"); err != nil {
			t.Errorf("PowerOn: %v", err)
		}
		if err := p.PowerOff(ctx, "m"); err != nil || p.machines["m"].State != MachineStatePoweredOff {
			t.Errorf("PowerOff: %v, state %s", err, p.machines["m"].State)
		}
	}
}

// A discovery whose context is over probes nothing.
func TestDiscoverMachines_Cancelled(t *testing.T) {
	p := newTestProvisioner(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if machines, err := p.DiscoverMachines(ctx); err != nil || len(machines) != 0 {
		t.Errorf("DiscoverMachines = %v, %v", machines, err)
	}
}

func TestInitProvisioningStatus(t *testing.T) {
	p := newTestProvisioner(t)

	p.initProvisioningStatus("test-machine-1")

	p.statusMu.RLock()
	status, exists := p.provisioningStatus["test-machine-1"]
	p.statusMu.RUnlock()

	if !exists {
		t.Fatal("Expected provisioning status to exist")
	}

	if status.MachineID != "test-machine-1" {
		t.Errorf("Expected MachineID test-machine-1, got %s", status.MachineID)
	}

	if status.State != MachineStateProvisioning {
		t.Errorf("Expected state provisioning, got %s", status.State)
	}

	if status.Phase != PhaseInit {
		t.Errorf("Expected phase init, got %s", status.Phase)
	}

	if status.Progress != 0 {
		t.Errorf("Expected progress 0, got %d", status.Progress)
	}

	if status.Message != "Initializing provisioning" {
		t.Errorf("Expected message 'Initializing provisioning', got %s", status.Message)
	}

	if len(status.PhaseHistory) != 1 {
		t.Fatalf("Expected 1 phase history entry, got %d", len(status.PhaseHistory))
	}

	if status.PhaseHistory[0].Phase != PhaseInit {
		t.Errorf("Expected first history entry phase init, got %s", status.PhaseHistory[0].Phase)
	}
}

func TestUpdateProvisioningPhase(t *testing.T) {
	p := newTestProvisioner(t)

	// Update a non-existent status (should be a no-op)
	p.updateProvisioningPhase("nonexistent", PhasePowerOff, 10, "test", nil)

	// Initialize then update
	p.initProvisioningStatus("machine-1")

	t.Run("normal update without error", func(t *testing.T) {
		p.updateProvisioningPhase("machine-1", PhasePowerOff, 10, "Powering off", nil)

		p.statusMu.RLock()
		status := p.provisioningStatus["machine-1"]
		p.statusMu.RUnlock()

		if status.Phase != PhasePowerOff {
			t.Errorf("Expected phase power_off, got %s", status.Phase)
		}
		if status.Progress != 10 {
			t.Errorf("Expected progress 10, got %d", status.Progress)
		}
		if status.Message != "Powering off" {
			t.Errorf("Expected message 'Powering off', got %s", status.Message)
		}
		if len(status.PhaseHistory) != 2 {
			t.Errorf("Expected 2 phase history entries, got %d", len(status.PhaseHistory))
		}
	})

	t.Run("update with error", func(t *testing.T) {
		testErr := &testError{msg: "disk failure"}
		p.updateProvisioningPhase("machine-1", PhaseInstalling, 60, "Installing", testErr)

		p.statusMu.RLock()
		status := p.provisioningStatus["machine-1"]
		p.statusMu.RUnlock()

		lastEntry := status.PhaseHistory[len(status.PhaseHistory)-1]
		if lastEntry.Error != "disk failure" {
			t.Errorf("Expected error 'disk failure', got %s", lastEntry.Error)
		}
	})

	t.Run("update to failed phase", func(t *testing.T) {
		testErr := &testError{msg: "fatal error"}
		p.updateProvisioningPhase("machine-1", PhaseFailed, 0, "Failed", testErr)

		p.statusMu.RLock()
		status := p.provisioningStatus["machine-1"]
		p.statusMu.RUnlock()

		if status.State != MachineStateFailed {
			t.Errorf("Expected state failed, got %s", status.State)
		}
	})

	t.Run("update to complete phase", func(t *testing.T) {
		// Re-init so state is not failed
		p.initProvisioningStatus("machine-2")
		p.updateProvisioningPhase("machine-2", PhaseComplete, 100, "Done", nil)

		p.statusMu.RLock()
		status := p.provisioningStatus["machine-2"]
		p.statusMu.RUnlock()

		if status.State != MachineStateReady {
			t.Errorf("Expected state ready, got %s", status.State)
		}
		if status.Progress != 100 {
			t.Errorf("Expected progress 100, got %d", status.Progress)
		}
	})
}

type testError struct {
	msg string
}

func (e *testError) Error() string {
	return e.msg
}

func TestFailProvisioning(t *testing.T) {
	p := newTestProvisioner(t)

	spec := &MachineSpec{
		ID:         "fail-test",
		MACAddress: "00:11:22:33:44:55",
	}

	now := time.Now()
	machine := &Machine{
		Spec:      spec,
		State:     MachineStateProvisioning,
		CreatedAt: now,
		UpdatedAt: now,
	}
	p.machines[spec.ID] = machine
	p.initProvisioningStatus(spec.ID)

	testErr := &testError{msg: "provisioning failed: disk not found"}
	p.failProvisioning(machine, testErr)

	if machine.State != MachineStateFailed {
		t.Errorf("Expected state failed, got %s", machine.State)
	}

	if machine.Error != "provisioning failed: disk not found" {
		t.Errorf("Expected error message, got %s", machine.Error)
	}

	p.statusMu.RLock()
	status := p.provisioningStatus[spec.ID]
	p.statusMu.RUnlock()

	if status.State != MachineStateFailed {
		t.Errorf("Expected status state failed, got %s", status.State)
	}
}

func TestCompleteProvisioning(t *testing.T) {
	p := newTestProvisioner(t)

	spec := &MachineSpec{
		ID:         "complete-test",
		MACAddress: "00:11:22:33:44:55",
	}

	now := time.Now()
	machine := &Machine{
		Spec:      spec,
		State:     MachineStateProvisioning,
		CreatedAt: now,
		UpdatedAt: now,
		Error:     "previous error",
	}
	p.machines[spec.ID] = machine

	p.completeProvisioning(machine)

	if machine.State != MachineStateReady {
		t.Errorf("Expected state ready, got %s", machine.State)
	}

	if machine.ProvisioningCompleted == nil {
		t.Error("Expected ProvisioningCompleted to be set")
	}

	if machine.Error != "" {
		t.Errorf("Expected error to be cleared, got %s", machine.Error)
	}

	if machine.UpdatedAt.Before(now) {
		t.Error("UpdatedAt should be updated")
	}
}

func TestProvision_ReProvision(t *testing.T) {
	p := newTestProvisioner(t)
	ctx := context.Background()

	spec := &MachineSpec{
		ID:          "reprov-test",
		MACAddress:  "00:11:22:33:44:55",
		IPMIAddress: "10.0.0.100",
		Hostname:    "worker-1",
	}

	// First provision
	_, err := p.Provision(ctx, spec)
	if err != nil {
		t.Fatalf("First Provision() error = %v", err)
	}

	waitFailed(t, p, spec.ID) // no credentials, so the workflow ends at once

	// Re-provision the same machine with updated spec
	spec2 := &MachineSpec{
		ID:          "reprov-test",
		MACAddress:  "00:11:22:33:44:55",
		IPMIAddress: "10.0.0.101",
		Hostname:    "worker-1-updated",
	}

	machine2, err := p.Provision(ctx, spec2)
	if err != nil {
		t.Fatalf("Re-Provision() error = %v", err)
	}

	// Read under lock to avoid race
	p.mu.RLock()
	ipmiAddr := machine2.Spec.IPMIAddress
	hostname := machine2.Spec.Hostname
	p.mu.RUnlock()

	if ipmiAddr != "10.0.0.101" {
		t.Errorf("Expected updated IPMI address, got %s", ipmiAddr)
	}

	if hostname != "worker-1-updated" {
		t.Errorf("Expected updated hostname, got %s", hostname)
	}
	waitFailed(t, p, spec.ID)
}

func TestGetProvisioningStatus(t *testing.T) {
	p := newTestProvisioner(t)
	ctx := context.Background()

	t.Run("non-existent machine", func(t *testing.T) {
		_, err := p.GetProvisioningStatus(ctx, "nonexistent")
		if err == nil {
			t.Error("Expected error for non-existent machine")
		}
	})

	t.Run("existing status", func(t *testing.T) {
		// Directly init status without Provision to avoid background goroutine races
		p.initProvisioningStatus("status-test")

		status, err := p.GetProvisioningStatus(ctx, "status-test")
		if err != nil {
			t.Fatalf("GetProvisioningStatus() error = %v", err)
		}

		if status.MachineID != "status-test" {
			t.Errorf("Expected machine ID status-test, got %s", status.MachineID)
		}

		if status.State != MachineStateProvisioning {
			t.Errorf("Expected state provisioning, got %s", status.State)
		}
	})
}

func TestReboot_NotFound(t *testing.T) {
	p := newTestProvisioner(t)
	ctx := context.Background()

	err := p.Reboot(ctx, "nonexistent")
	if err == nil {
		t.Error("Expected error for non-existent machine")
	}
}

func TestPowerOn_NotFound(t *testing.T) {
	p := newTestProvisioner(t)
	ctx := context.Background()

	err := p.PowerOn(ctx, "nonexistent")
	if err == nil {
		t.Error("Expected error for non-existent machine")
	}
}

func TestPowerOff_NotFound(t *testing.T) {
	p := newTestProvisioner(t)
	ctx := context.Background()

	err := p.PowerOff(ctx, "nonexistent")
	if err == nil {
		t.Error("Expected error for non-existent machine")
	}
}

func TestPowerOffMachine_NoIPMIAddress(t *testing.T) {
	p := newTestProvisioner(t)
	ctx := context.Background()

	machine := &Machine{
		Spec: &MachineSpec{
			ID:         "no-ipmi",
			MACAddress: "00:11:22:33:44:55",
		},
	}

	err := p.powerOffMachine(ctx, machine)
	if err == nil {
		t.Error("Expected error for missing IPMI address")
	}
}

func TestPowerOffMachine_WithCredentials(t *testing.T) {
	p := newTestProvisioner(t)
	ctx := context.Background()

	machine := &Machine{
		Spec: &MachineSpec{
			ID:          "with-creds",
			MACAddress:  "00:11:22:33:44:55",
			IPMIAddress: "10.0.0.100",
			IPMICredentials: &ipmi.Credentials{
				Username: "admin",
				Password: "password",
			},
		},
	}

	err := p.powerOffMachine(ctx, machine)
	if err != nil {
		t.Fatalf("powerOffMachine() error = %v", err)
	}
}

func TestPowerOffMachine_WithDefaultCredentials(t *testing.T) {
	p := newTestProvisioner(t)
	ctx := context.Background()

	p.config.DefaultIPMICredentials = &ipmi.Credentials{
		Username: "default-admin",
		Password: "default-pass",
	}

	machine := &Machine{
		Spec: &MachineSpec{
			ID:          "default-creds",
			MACAddress:  "00:11:22:33:44:55",
			IPMIAddress: "10.0.0.100",
		},
	}

	err := p.powerOffMachine(ctx, machine)
	if err != nil {
		t.Fatalf("powerOffMachine() with default creds error = %v", err)
	}
}

func TestPowerOffMachine_NilCredentials(t *testing.T) {
	p := newTestProvisioner(t)
	ctx := context.Background()

	// No default credentials, no spec credentials
	machine := &Machine{
		Spec: &MachineSpec{
			ID:          "nil-creds",
			MACAddress:  "00:11:22:33:44:55",
			IPMIAddress: "10.0.0.100",
		},
	}

	err := p.powerOffMachine(ctx, machine)
	if err == nil {
		t.Error("Expected error for nil credentials")
	}
}

func TestPowerOnMachine_WithCredentials(t *testing.T) {
	p := newTestProvisioner(t)
	ctx := context.Background()

	machine := &Machine{
		Spec: &MachineSpec{
			ID:          "poweron-creds",
			MACAddress:  "00:11:22:33:44:55",
			IPMIAddress: "10.0.0.100",
			IPMICredentials: &ipmi.Credentials{
				Username: "admin",
				Password: "password",
			},
		},
	}

	err := p.powerOnMachine(ctx, machine)
	if err != nil {
		t.Fatalf("powerOnMachine() error = %v", err)
	}
}

func TestPowerOnMachine_DefaultCredentials(t *testing.T) {
	p := newTestProvisioner(t)
	ctx := context.Background()

	p.config.DefaultIPMICredentials = &ipmi.Credentials{
		Username: "default-admin",
		Password: "default-pass",
	}

	machine := &Machine{
		Spec: &MachineSpec{
			ID:          "poweron-default",
			MACAddress:  "00:11:22:33:44:55",
			IPMIAddress: "10.0.0.100",
		},
	}

	err := p.powerOnMachine(ctx, machine)
	if err != nil {
		t.Fatalf("powerOnMachine() with default creds error = %v", err)
	}
}

func TestPowerOnMachine_NilCredentials(t *testing.T) {
	p := newTestProvisioner(t)
	ctx := context.Background()

	machine := &Machine{
		Spec: &MachineSpec{
			ID:          "poweron-nil",
			MACAddress:  "00:11:22:33:44:55",
			IPMIAddress: "10.0.0.100",
		},
	}

	err := p.powerOnMachine(ctx, machine)
	if err == nil {
		t.Error("Expected error for nil credentials")
	}
}

func TestDeprovision_WithCredentials(t *testing.T) {
	p := newTestProvisioner(t)
	ctx := context.Background()

	spec := &MachineSpec{
		ID:          "deprov-test",
		MACAddress:  "00:11:22:33:44:55",
		IPMIAddress: "10.0.0.100",
		IPMICredentials: &ipmi.Credentials{
			Username: "admin",
			Password: "password",
		},
	}

	_, err := p.Provision(ctx, spec)
	if err != nil {
		t.Fatalf("Provision() error = %v", err)
	}
	waitFailed(t, p, spec.ID)

	err = p.Deprovision(ctx, "deprov-test")
	if err != nil {
		t.Fatalf("Deprovision() error = %v", err)
	}

	// Verify machine is removed
	_, err = p.GetMachine(ctx, "deprov-test")
	if err == nil {
		t.Error("Expected error for deprovisioned machine")
	}

	// Verify provisioning status is removed
	_, err = p.GetProvisioningStatus(ctx, "deprov-test")
	if err == nil {
		t.Error("Expected error for deprovisioned machine status")
	}
}

func TestListMachines_Multiple(t *testing.T) {
	p := newTestProvisioner(t)
	ctx := context.Background()

	// Add several machines
	for i := 0; i < 5; i++ {
		spec := &MachineSpec{
			ID:          fmt.Sprintf("machine-%d", i),
			MACAddress:  fmt.Sprintf("00:11:22:33:44:%02x", i),
			IPMIAddress: fmt.Sprintf("10.0.0.%d", 100+i),
		}
		_, err := p.Provision(ctx, spec)
		if err != nil {
			t.Fatalf("Provision() error = %v", err)
		}
	}

	machines, err := p.ListMachines(ctx)
	if err != nil {
		t.Fatalf("ListMachines() error = %v", err)
	}

	if len(machines) != 5 {
		t.Errorf("Expected 5 machines, got %d", len(machines))
	}
}

func TestMachineStateValues(t *testing.T) {
	expected := map[MachineState]string{
		MachineStateUnknown:      "unknown",
		MachineStateDiscovered:   "discovered",
		MachineStateProvisioning: "provisioning",
		MachineStateReady:        "ready",
		MachineStateFailed:       "failed",
		MachineStateDraining:     "draining",
		MachineStatePoweredOff:   "powered_off",
	}

	for state, val := range expected {
		if string(state) != val {
			t.Errorf("MachineState %s expected %s, got %s", val, val, string(state))
		}
	}
}

func TestProvisionPhaseValues(t *testing.T) {
	expected := map[ProvisionPhase]string{
		PhaseInit:         "init",
		PhasePowerOff:     "power_off",
		PhaseImagePrepare: "image_prepare",
		PhasePXESetup:     "pxe_setup",
		PhasePowerOn:      "power_on",
		PhaseBooting:      "booting",
		PhaseInstalling:   "installing",
		PhaseConfiguring:  "configuring",
		PhaseVerifying:    "verifying",
		PhaseComplete:     "complete",
		PhaseFailed:       "failed",
	}

	for phase, val := range expected {
		if string(phase) != val {
			t.Errorf("ProvisionPhase %s expected %s, got %s", val, val, string(phase))
		}
	}
}
