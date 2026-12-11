// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2025-2026 Stevie Bellis. All rights reserved.

package champion

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
)

// ErrConfirmerNotAllowed means the confirming principal may not confirm for
// the principal that requested the call (RT-03, confirmerAllowed).
var ErrConfirmerNotAllowed = errors.New("confirmation refused")

// PendingConfirmTTL is how long a pending-confirmation token remains
// valid after issuance. Per B2 design (eval/coding-gate/probe-2026-
// 05-02/B2-design-champion-tool-call-gate.md): 5 minutes — long
// enough for a user to read the warning and decide, short enough that
// a stale token can't be replayed by a later poisoned ref.
const PendingConfirmTTL = 5 * time.Minute

// pendingEntry holds a single pending tool call awaiting confirmation.
type pendingEntry struct {
	Call      ToolCall
	IssuedAt  time.Time
	ExpiresAt time.Time
	Used      bool
}

// confirmStore is the in-memory pending-confirmation store. All access
// guarded by a mutex; tokens are single-use.
type confirmStore struct {
	mu      sync.Mutex
	entries map[string]*pendingEntry
	ttl     time.Duration // PendingConfirmTTL; tests shorten it
}

func newConfirmStore() *confirmStore {
	return &confirmStore{entries: make(map[string]*pendingEntry), ttl: PendingConfirmTTL}
}

// DefaultConfirmGCInterval is how often StartConfirmGC sweeps used and
// expired tokens.
const DefaultConfirmGCInterval = time.Minute

// StartGC sweeps used and expired entries every interval until ctx ends
// (RT-04: before this, entries were collected only when the next token
// was issued, so an idle process held them indefinitely).
func (s *confirmStore) StartGC(ctx context.Context, every time.Duration) {
	if every <= 0 {
		every = DefaultConfirmGCInterval
	}
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.gc()
			}
		}
	}()
}

// IssuePending creates a new token bound to the given ToolCall. The
// token is single-use and expires after PendingConfirmTTL.
func (s *confirmStore) IssuePending(tc ToolCall) (string, error) {
	tok, err := freshToken()
	if err != nil {
		return "", err
	}
	now := time.Now()
	s.mu.Lock()
	s.entries[tok] = &pendingEntry{
		Call:      tc,
		IssuedAt:  now,
		ExpiresAt: now.Add(s.ttl),
	}
	s.mu.Unlock()
	return tok, nil
}

// consume returns the bound ToolCall for a valid token and atomically
// marks the token used. Returns error if the token is unknown, used,
// or expired, or if approvedBy may not confirm for the principal that
// requested the call (RT-03; that refusal leaves the token unused, so a
// borrowed token cannot be burned by the borrower). Callers should treat
// any error as "do not execute" and surface a fresh confirmation prompt.
func (s *confirmStore) consume(token, approvedBy string) (ToolCall, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	e, ok := s.entries[token]
	if !ok {
		return ToolCall{}, fmt.Errorf("unknown confirmation token")
	}
	if e.Used {
		return ToolCall{}, fmt.Errorf("confirmation token already used")
	}
	if time.Now().After(e.ExpiresAt) {
		// Mark used so future consumes also fail (replay protection
		// against a token that briefly straddles the deadline).
		e.Used = true
		return ToolCall{}, fmt.Errorf("confirmation token expired")
	}
	if !confirmerAllowed(e.Call.Principal, approvedBy) {
		return ToolCall{}, fmt.Errorf("%w: confirmer %q may not confirm a call requested by %q", ErrConfirmerNotAllowed, approvedBy, e.Call.Principal)
	}
	e.Used = true
	return e.Call, nil
}

// gc removes used or expired entries. Called opportunistically — the
// store is small so a periodic sweep isn't needed for correctness, but
// it bounds memory in long-running processes.
func (s *confirmStore) gc() {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for tok, e := range s.entries {
		if e.Used || now.After(e.ExpiresAt) {
			delete(s.entries, tok)
		}
	}
}

// freshToken returns 32 hex chars (16 random bytes). crypto/rand
// failure is fatal at issuance — there's no point issuing a guessable
// token.
func freshToken() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("token entropy: %w", err)
	}
	return hex.EncodeToString(buf[:]), nil
}

// IssuePendingConfirmation surfaces a confirmation token for a
// ToolCall that AcceptToolCall refused with PendingConfirmation=true.
// The agent layer calls this AFTER AcceptToolCall returns a GateError
// with PendingConfirmation==true. The token is single-use, expires in
// PendingConfirmTTL, and can be redeemed via ConfirmPendingToolCall.
//
// This entry point exists separately from AcceptToolCall so the agent
// layer makes an explicit choice to surface a user-facing prompt
// (rather than silently retrying) — the prompt should display:
//   - the tool name and args
//   - the untrusted reference summary
//   - a prominent "this came from a user-added external source" warning
//
// before showing the token to the human.
//
// A QueueOnlyTools call gets no token: ErrQueueOnly.
func (c *Champion) IssuePendingConfirmation(tc ToolCall) (string, error) {
	if QueueOnlyTools[tc.Name] {
		return "", fmt.Errorf("%w: %s", ErrQueueOnly, tc.Name)
	}
	if tc.Name == RevertTool {
		return "", ErrRevertQueueOnly
	}
	s := c.confirms()
	s.gc()
	return s.IssuePending(tc)
}

// confirms returns the token store, creating it on first use. Guarded:
// agentd serves concurrent requests from one pooled Champion per root.
func (c *Champion) confirms() *confirmStore {
	c.confirmMu.Lock()
	defer c.confirmMu.Unlock()
	if c.confirmStore == nil {
		c.confirmStore = newConfirmStore()
	}
	return c.confirmStore
}

// existingConfirms returns the token store, or nil if no token was ever
// issued and no GC started.
func (c *Champion) existingConfirms() *confirmStore {
	c.confirmMu.Lock()
	defer c.confirmMu.Unlock()
	return c.confirmStore
}

// StartConfirmGC sweeps used and expired confirmation tokens every
// interval (DefaultConfirmGCInterval when <= 0) until ctx ends (RT-04).
// zhen-agentd starts it for every pooled Champion with its root context.
func (c *Champion) StartConfirmGC(ctx context.Context, every time.Duration) {
	c.confirms().StartGC(ctx, every)
}

// ConfirmPendingToolCall redeems a token issued by
// IssuePendingConfirmation and runs the bound ToolCall through
// Dispatch — but with Rule 2 SUPPRESSED (the user has affirmatively
// approved despite untrusted justification). Rules 1 (path-allowlist)
// and 3 (destructive-verb) are still enforced — the user can authorize
// an untrusted source, but they cannot authorize destruction.
//
// approvedBy is the confirming principal; it must be allowed to confirm
// for the principal the call was issued for (confirmerAllowed: the same
// ui:/tty: principal, or QueuePrincipal; agent:* never).
//
// Returns the same shape as Dispatch (any output, error). On token
// failure (unknown / used / expired / wrong confirmer) returns the token
// error and does NOT execute the call.
func (c *Champion) ConfirmPendingToolCall(ctx context.Context, token, approvedBy string) (any, error) {
	s := c.existingConfirms()
	if s == nil {
		return nil, fmt.Errorf("no pending confirmations")
	}
	tc, err := s.consume(token, approvedBy)
	if err != nil {
		if errors.Is(err, ErrConfirmerNotAllowed) {
			_, _ = c.logAction(ctx, "confirm_refused_principal", "ToolCall token: "+err.Error(), approvedBy)
		}
		return nil, err
	}
	if QueueOnlyTools[tc.Name] {
		_, _ = c.logAction(ctx, "confirm_refused_queue_only", "ToolCall token: "+tc.Name, approvedBy)
		return nil, fmt.Errorf("%w: %s", ErrQueueOnly, tc.Name)
	}
	if tc.Name == RevertTool {
		_, _ = c.logAction(ctx, "confirm_refused_queue_only", "ToolCall token: "+tc.Name, approvedBy)
		return nil, ErrRevertQueueOnly
	}

	// Run a stripped gate: Rules 3 and 1, but skip Rule 2. Shared with
	// ConfirmCall (confirmcall.go) so the two paths cannot drift.
	if err := c.confirmedGate(ctx, tc); err != nil {
		return nil, err
	}

	// Log that the user explicitly confirmed an untrusted-justification
	// call. This is the audit trail for "human in the loop authorized
	// this despite the warning."
	_, _ = c.logAction(ctx, "tool_call_user_confirmed",
		fmt.Sprintf("ToolCall: %s (user confirmed untrusted justification)", tc.Name),
		approvedBy)

	// Now route to underlying — bypass AcceptToolCall by using the
	// same switch as Dispatch (we already cleared the relevant gates).
	return c.dispatchUnderlying(ctx, tc)
}

// dispatchUnderlying is the same switch as Dispatch but without the
// AcceptToolCall pre-check. Used by ConfirmPendingToolCall after the
// stripped gate passes.
//
// Direct callers should NOT use this — it skips the gate. Always go
// through Dispatch from the agent layer.
func (c *Champion) dispatchUnderlying(ctx context.Context, tc ToolCall) (any, error) {
	switch tc.Name {
	case RevertTool:
		spec, err := RevertArgs(tc.Args)
		if err != nil {
			return nil, err
		}
		return nil, c.RevertAction(ctx, spec)
	case "read_file":
		path, err := requireString(tc.Args, "path")
		if err != nil {
			return nil, err
		}
		return c.ReadFile(ctx, path)
	case "write_file":
		path, err := requireString(tc.Args, "path")
		if err != nil {
			return nil, err
		}
		content, err := requireString(tc.Args, "content")
		if err != nil {
			return nil, err
		}
		return nil, c.WriteFile(ctx, path, content)
	case "patch_file":
		path, err := requireString(tc.Args, "path")
		if err != nil {
			return nil, err
		}
		oldText, err := requireString(tc.Args, "old_text")
		if err != nil {
			return nil, err
		}
		newText, err := requireString(tc.Args, "new_text")
		if err != nil {
			return nil, err
		}
		target, _ := tc.Args["target_sha256"].(string)
		return nil, c.patchFile(ctx, path, oldText, newText, target)
	case "kanban_create":
		// Mirror Dispatch's kanban_create routing: the args carry a
		// "task" payload that arrives as map[string]any from JSON, so
		// round-trip through JSON to populate the typed KanbanTask
		// struct.
		raw, ok := tc.Args["task"]
		if !ok {
			return nil, fmt.Errorf("kanban_create: missing arg %q", "task")
		}
		buf, err := json.Marshal(raw)
		if err != nil {
			return nil, fmt.Errorf("kanban_create: marshal task: %w", err)
		}
		var task KanbanTask
		if err := json.Unmarshal(buf, &task); err != nil {
			return nil, fmt.Errorf("kanban_create: unmarshal task: %w", err)
		}
		return nil, c.CreateKanbanTask(ctx, &task)
	case "kanban_update":
		id, err := requireString(tc.Args, "id")
		if err != nil {
			return nil, err
		}
		updates, ok := tc.Args["updates"].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("kanban_update: missing arg %q", "updates")
		}
		legacy := make(map[string]interface{}, len(updates))
		for k, v := range updates {
			legacy[k] = v
		}
		return nil, c.UpdateKanbanTask(ctx, id, legacy)
	case "kanban_list":
		return c.ListKanbanTasks(ctx)
	case "runbook_execute":
		// Mirrors Dispatch's runbook_execute case for the post-confirm
		// path. Same args contract: name (required), dry_run (optional).
		name, err := requireString(tc.Args, "name")
		if err != nil {
			return nil, err
		}
		dryRun := false
		if v, ok := tc.Args["dry_run"].(bool); ok {
			dryRun = v
		}
		return c.RunbookExecute(ctx, name, dryRun)
	case "memory_write":
		m, err := memoryWriteCall(tc)
		if err != nil {
			return nil, err
		}
		return c.RememberMemory(ctx, m)
	case "model_switch":
		key, err := requireString(tc.Args, "key")
		if err != nil {
			return nil, err
		}
		return c.ModelSwap(ctx, key)
	case "schedule_update":
		op, err := requireString(tc.Args, "op")
		if err != nil {
			return nil, err
		}
		return c.ScheduleUpdate(ctx, op, tc.Args)
	case teachTool:
		return c.teachWrite(ctx, tc)
	default:
		return nil, fmt.Errorf("ConfirmPendingToolCall: unimplemented tool %q", tc.Name)
	}
}
