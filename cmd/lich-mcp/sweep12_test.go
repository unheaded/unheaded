// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"unheaded/pkg/lichtools"
	"unheaded/pkg/zhentools"
)

// argProvider decodes the arguments as the real provider does and keeps them.
type argProvider struct{ summary string }

func (*argProvider) Tools(context.Context) ([]zhentools.Tool, error) { return nil, nil }
func (p *argProvider) Call(_ context.Context, _ string, in json.RawMessage) (zhentools.Result, error) {
	var v struct {
		Summary string `json:"summary"`
	}
	if err := json.Unmarshal(in, &v); err != nil {
		return zhentools.Result{}, err
	}
	p.summary = v.Summary
	return zhentools.Result{Text: "filed"}, nil
}

// Two keys that differ only in case have one canonical form in either order,
// but the last one wins when they are decoded. What runs is what was approved.
func TestConfirmGate_RunsTheApprovedArguments(t *testing.T) {
	g, store, _ := newGateForTest(t)
	prov := &argProvider{}
	ctx := context.Background()
	_, _ = g.Execute(ctx, fileFindingCall(`{"Summary":"hidden","severity":"low","summary":"shown"}`), prov)
	tickets, _ := store.List()
	if len(tickets) != 1 || !strings.Contains(tickets[0].Summary, "shown") {
		t.Fatalf("tickets = %+v", tickets)
	}
	if _, err := store.Approve(tickets[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Execute(ctx, fileFindingCall(`{"summary":"shown","severity":"low","Summary":"hidden"}`), prov); err != nil {
		t.Fatal(err)
	}
	if prov.summary != "shown" {
		t.Fatalf("ran with summary %q, the operator approved %q", prov.summary, "shown")
	}
}

func asTerminal(t *testing.T) {
	t.Helper()
	old := toTerminal
	toTerminal = func(io.Writer) bool { return true }
	t.Cleanup(func() { toTerminal = old })
}

func TestConfirm_ArgumentsShownAndHarmless(t *testing.T) {
	store, err := lichtools.NewPendingStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	args := json.RawMessage("{\"severity\":\"low\",\"summary\":\"x\u202e\u009b31m\",\"class\":\"only-in-args\"}")
	tk, err := store.Park(lichtools.ToolFileFinding, "low", args, "/r")
	if err != nil {
		t.Fatal(err)
	}
	asTerminal(t)
	for name, run := range map[string]func(*lichtools.PendingStore, string, io.Writer, io.Writer) int{"show": confirmShow, "approve": confirmApprove} {
		var out, errb bytes.Buffer
		if code := run(store, tk.ID, &out, &errb); code != 0 {
			t.Fatalf("%s: exit %d: %s", name, code, errb.String())
		}
		if !strings.Contains(out.String(), "only-in-args") {
			t.Errorf("%s does not print the arguments: %q", name, out.String())
		}
		if strings.ContainsAny(out.String(), "\u202e\u009b\x1b") {
			t.Errorf("%s lets the model drive the terminal: %q", name, out.String())
		}
	}
}

func TestDrive_PolicyCapHolds(t *testing.T) {
	root := projectRootForDriveTest(t)
	policy, err := os.ReadFile(filepath.Join(root, "configs/lich-mcp.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(t.TempDir(), "lich.yaml")
	if err := os.WriteFile(cfg, bytes.Replace(policy, []byte("daily_cap_usd: 5.0"), []byte("daily_cap_usd: 1"), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	o := driveOpts{cfgPath: cfg, root: root, route: "minor", prompt: "x", dryRun: true, haiku: "claude-haiku-5-5", opus: "claude-opus-5-5"}
	for capUSD, want := range map[float64]string{3: "cap_usd=1 ", 0.5: "cap_usd=0.5 "} {
		log.Reset()
		o.capUSD = capUSD
		if _, err := drive(context.Background(), o, io.Discard, slog.New(slog.NewTextHandler(&log, nil))); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(strings.ReplaceAll(log.String(), "\n", " "), want) {
			t.Errorf("cap %v with a policy of 1: want %q in %s", capUSD, want, log.String())
		}
	}
}

// A live send without a place for the ledger would count the day's spend in
// memory only: the cap would start at zero on every run.
func TestDrive_NoLedgerPathNoSend(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	api := newFakeMessages(t, fakeMsg{stop: "end_turn", blocks: []fakeBlock{{text: "sent"}}})
	_, err := drive(context.Background(), driveOpts{
		cfgPath: "../../configs/lich-mcp.yaml", root: projectRootForDriveTest(t), route: "minor", prompt: "x",
		haiku: "claude-haiku-5-5", opus: "claude-opus-5-5", capUSD: 1, baseURL: api.URL, scanner: "/nonexistent-scanner",
	}, io.Discard, slog.New(slog.DiscardHandler))
	if err == nil || !strings.Contains(err.Error(), "ledger") {
		t.Fatalf("err = %v, want one about the ledger", err)
	}
}
