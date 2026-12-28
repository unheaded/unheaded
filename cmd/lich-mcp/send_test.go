// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"unheaded/pkg/claudebridge"
	"unheaded/pkg/claudebridge/privacy"
	"unheaded/pkg/lichtools"
	"unheaded/pkg/zhentools"
)

// quietScanner is a secret scanner that finds nothing.
func quietScanner(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "scanner")
	if err := os.WriteFile(p, []byte("#!/bin/sh\ncat >/dev/null\necho '[]'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

// What goes to Claude goes through the filter; without one nothing goes.
func TestDrive_SendsOnlyWhatTheFilterLetThrough(t *testing.T) {
	var sent []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		sent = append(sent, string(b))
		http.Error(w, `{"type":"error","error":{"type":"invalid_request_error","message":"enough"}}`, http.StatusBadRequest)
	}))
	defer api.Close()
	live := func(scanner string) error {
		_, err := drive(context.Background(), driveOpts{
			cfgPath: "../../configs/lich-mcp.yaml", root: projectRootForDriveTest(t), route: "minor",
			prompt: "look at 192.0.2.77 please", haiku: "claude-haiku-5-5", opus: "claude-opus-5-5", maxTokens: 1000,
			capUSD: 1, baseURL: api.URL, ledgerPath: filepath.Join(t.TempDir(), "ledger.json"), scanner: scanner,
		}, io.Discard, slog.New(slog.DiscardHandler))
		return err
	}
	if err := live("/nonexistent-scanner"); err == nil || !strings.Contains(err.Error(), "external-data filter") || len(sent) != 0 {
		t.Fatalf("without a scanner: %v, %d requests sent", err, len(sent))
	}
	_ = live(quietScanner(t))
	if len(sent) == 0 {
		t.Fatal("nothing was sent with a working scanner")
	}
	for _, body := range sent {
		if strings.Contains(body, "192.0.2.77") || !strings.Contains(body, "look at") {
			t.Errorf("the prompt went out unfiltered: %s", body)
		}
	}
}

func TestDrive_StrictStaysStrict(t *testing.T) {
	f, err := buildDrivePrivacy(driveOpts{scanner: quietScanner(t), privacyMode: "strict"}, t.TempDir(), &lichtools.Config{})
	if err != nil || f.Mode != privacy.ModeStrict {
		t.Fatalf("filter %+v, %v: -privacy strict is lost", f, err)
	}
}

type refusingGate struct{ pending bool }

func (g refusingGate) Execute(context.Context, claudebridge.ToolCall, zhentools.Provider) (zhentools.Result, error) {
	return zhentools.Result{}, &claudebridge.RefusedError{Reason: "no", PendingConfirmation: g.pending}
}

// An operator can approve a finding that waits for them, and nothing else: a
// flat refusal and another tool leave no ticket.
func TestConfirmGate_ParksNothingElse(t *testing.T) {
	for name, c := range map[string]struct {
		tool    string
		pending bool
	}{
		"a flat refusal": {lichtools.ToolFileFinding, false},
		"another tool":   {lichtools.ToolRunHarness, true},
	} {
		store, err := lichtools.NewPendingStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		g := newConfirmGate(refusingGate{c.pending}, store, confirmRootForTest, nil)
		_, err = g.Execute(context.Background(), claudebridge.ToolCall{Name: c.tool, Input: []byte(`{"summary":"x"}`)}, &fakeProvider{})
		var ref *claudebridge.RefusedError
		if !errors.As(err, &ref) {
			t.Errorf("%s: %v, want the gate's refusal", name, err)
		}
		if tickets, err := store.List(); err != nil || len(tickets) != 0 {
			t.Errorf("%s left a ticket to approve: %+v, %v", name, tickets, err)
		}
	}
}

func TestServer_SpendCapIsThePolicys(t *testing.T) {
	root := t.TempDir()
	cfg := filepath.Join(root, "lich.yaml")
	body := "scope:\n  sandbox_prefix: \"lich-sbx-\"\n  harness_dir: \"harnesses\"\n  results_dir: \"results\"\ndaily_cap_usd: 2\n"
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	srv, err := newServer(cfg, root, "test/driver", slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if got := srv.SpendLedger().Cap().USD(); !strings.Contains(got, "2.0") {
		t.Errorf("cap %s, the policy says 2", got)
	}
}
