// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package main

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A lost desired.json (or a wrong state dir) reads as a new host. With enforce
// and prune on, the first reconcile then deleted every managed instance.
func TestPrune_SparesWhatRanBeforeALostStateFile(t *testing.T) {
	for name, dir := range map[string]string{"empty dir": t.TempDir(), "no dir": ""} {
		d, m := safeDaemon(t, true, true)
		d.authEnabled = true
		d.store = nil
		m.containers["web"] = &ContainerState{ID: "web", Status: "running", Health: "healthy", Managed: true}
		if err := d.loadDesired(dir); err != nil {
			t.Fatal(err)
		}
		d.reconcile()
		if _, ok := m.containers["web"]; !ok {
			t.Fatalf("%s: pruned web, which this Cuirass knows nothing about", name)
		}
		if dir == "" {
			continue
		}
		// The first write makes a file; it does not make web an orphan.
		if code := putContainer(t, d, "new", `{"image":"nixos"}`); code != http.StatusOK {
			t.Fatalf("PUT = %d", code)
		}
		d.reconcile()
		if _, ok := m.containers["web"]; !ok {
			t.Fatal("pruned web after the first write")
		}
		// What this Cuirass made itself is pruned as before.
		next := cloneDesired(d.stateManager.desired)
		delete(next, "new")
		if err := d.commitDesired(next); err != nil {
			t.Fatal(err)
		}
		d.reconcile()
		if _, ok := m.containers["new"]; ok {
			t.Error("prune no longer deletes what is not desired any more")
		}
	}
}

// Only the reconciler starts a killed instance again, and it starts only what
// is desired.
func TestChaos_RefusesAnInstanceNobodyDesires(t *testing.T) {
	f := newChaosFixture(t)
	delete(f.d.stateManager.desired, "steel-echo-v1-0")
	if w := f.post("steel-echo-v1-0", killBody); w.Code != http.StatusConflict {
		t.Errorf("chaos on an instance that is not desired: %d, want 409", w.Code)
	}
	if calls := f.stopCalls(); len(calls) != 0 {
		t.Errorf("stopped %v, which nothing would start again", calls)
	}
}

// poll_interval feeds time.NewTicker, which panics on zero and below.
func TestLoadConfig_PollIntervalMustBePositive(t *testing.T) {
	for _, v := range []string{"0s", "-5s", "soon"} {
		p := filepath.Join(t.TempDir(), "daemon.yaml")
		if err := os.WriteFile(p, []byte("poll_interval: "+v+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := loadConfig(p).PollInterval; got != 30*time.Second {
			t.Errorf("poll_interval %s = %v, want the default", v, got)
		}
	}
}
