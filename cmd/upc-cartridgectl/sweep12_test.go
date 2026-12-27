// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"unheaded/pkg/cartridge"
)

func TestServeMetricsUnreadableSlots(t *testing.T) {
	dir := t.TempDir()
	stats := func() ([cartridge.StatCount]uint64, error) { return [cartridge.StatCount]uint64{}, nil }
	if err := writeSlots(dir, map[int]SlotState{1: {Name: "x", Lab: true}}); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	serveMetrics(w, dir, stats)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `unheaded_cart_runs_total{slot="1",lab="1"}`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if err := os.WriteFile(slotsPath(dir), []byte(`{"1":`), 0o600); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	serveMetrics(w, dir, stats)
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), `lab="0"`) {
		t.Fatalf("unreadable slots.json: %d %s", w.Code, w.Body)
	}
}

// A new file takes the place of the old one: the one a reader has open, or a
// crash half-way leaves, stays whole. A link is replaced, not followed.
func TestRegistryFilesAreReplaced(t *testing.T) {
	dir := t.TempDir()
	r := &FileRegistry{Dir: dir}
	raw := testImage(t, 0xFF000000)
	rec := testRecord("pass", raw)
	put := func() error {
		if err := r.Put(rec, raw, []byte("seal")); err != nil {
			return err
		}
		return writeSlots(dir, map[int]SlotState{0: {Name: "pass"}})
	}
	if err := put(); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside")
	files := []string{
		slotsPath(dir),
		filepath.Join(dir, "records", "pass.json"),
		filepath.Join(dir, "blobs", rec.SHA256+".cart"),
		filepath.Join(dir, "blobs", rec.SHA256+".cart.seal"),
	}
	for _, f := range files {
		if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(f); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, f); err != nil {
			t.Fatal(err)
		}
		if err := put(); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(outside); string(b) != "keep" {
			t.Errorf("%s: written in place, through a link", filepath.Base(f))
		}
	}
}

func TestCartValidatorSaysWhy(t *testing.T) {
	err := cartValidator(filepath.Join(t.TempDir(), "no-cart"))([]byte("x"))
	if err == nil || !strings.Contains(err.Error(), "no-cart") {
		t.Fatalf("err = %v, want the program that is missing", err)
	}
}
