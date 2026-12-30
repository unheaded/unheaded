// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	zlog "github.com/rs/zerolog/log"

	"unheaded/pkg/audit"
	"unheaded/pkg/audit/storage"
	"unheaded/pkg/champion"
	"unheaded/pkg/claudebridge"
	"unheaded/pkg/database"
	klog "unheaded/pkg/logger"
	"unheaded/pkg/transport"
	wotanClient "unheaded/pkg/wotan-client"
)

// The local brain is audited like Claude (S-TWO-BRAINS Step 56): one
// unheaded_ops.llm_requests row per llama-server call (backend local, cost
// 0, tokens from the OpenAI-compatible usage block) and one audit_events
// row per Champion gate decision. zhen_actions rows stay as they are.

type runIDKey struct{}

// withRunID gives one agent run an id that its llama-server calls share
// as their conversation_id.
func withRunID(ctx context.Context) context.Context {
	return context.WithValue(ctx, runIDKey{}, claudebridge.NewRecordID())
}

func runIDFrom(ctx context.Context) string {
	if v, ok := ctx.Value(runIDKey{}).(string); ok && v != "" {
		return v
	}
	return claudebridge.NewRecordID()
}

// agentdAudit is the auditor chain and what must be closed with it.
type agentdAudit struct {
	auditor claudebridge.Auditor // nil: audit off
	well    *claudebridge.WellAuditor
	// wantWell is -audit-well: a trail that was asked for.
	wantWell bool
	wotan    *claudebridge.WotanAuditor
	// client is the one Wotan client (-audit-wotan), also used for the
	// critical-alert hold (pkg/critalert); nil without -audit-wotan.
	client  *wotanClient.Client
	closers []func()
}

// wellMissing reports a trail that was asked for and is not there.
func (a *agentdAudit) wellMissing() bool { return a.wantWell && a.well == nil }

func (a *agentdAudit) close() {
	if a == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if a.well != nil {
		_ = a.well.Close(ctx)
	}
	if a.wotan != nil {
		_ = a.wotan.Close(ctx)
	}
	for i := len(a.closers) - 1; i >= 0; i-- {
		a.closers[i]()
	}
}

// Environment of -audit-well. The DSNs hold a password, so they are never
// flags.
const (
	envWellAuditDSN = "WELL_AUDIT_DSN" // unheaded_ops as audit_writer: audit_events, and nothing else
	envWellOpsDSN   = "WELL_OPS_DSN"   // unheaded_ops as ops_writer: llm_requests, and not audit_events (078)
)

// auditDSNs are the logins for the audit trail and for the request rows. The
// request rows need ops_writer; without its DSN there are none. Neither stands
// in for the other.
func auditDSNs() (events, requests string) {
	return strings.TrimSpace(os.Getenv(envWellAuditDSN)), strings.TrimSpace(os.Getenv(envWellOpsDSN))
}

// buildAgentdAudit wires the sinks the flags ask for. The DSNs and Wotan
// address come from the environment only; a flag without its variable is
// a startup error. A Well that cannot be reached is a loud warning: the
// zhen_actions trail (action-store) still records every gate decision.
func buildAgentdAudit(ctx context.Context, wantWell, wantWotan bool) (*agentdAudit, error) {
	a := &agentdAudit{wantWell: wantWell}
	var chain claudebridge.MultiAuditor
	if wantWell {
		events, requests := auditDSNs()
		if events == "" {
			return nil, fmt.Errorf("-audit-well needs %s (unheaded_ops as audit_writer); %s is for the llm_requests rows alone since migration 078", envWellAuditDSN, envWellOpsDSN)
		}
		w, err := agentdWellAuditor(ctx, events, requests, a)
		claudebridge.AuditTrailUp(err == nil)
		if err != nil {
			zlog.Warn().Msgf("-audit-well: no audit trail (%v); llm_requests and audit_events are not recorded", err)
		} else {
			a.well = w
			chain = append(chain, w)
		}
	}
	if wantWotan {
		addr := strings.TrimSpace(os.Getenv("WOTAN_ADDR"))
		if addr == "" {
			return nil, fmt.Errorf("-audit-wotan needs WOTAN_ADDR (Wotan's HTTP host:port)")
		}
		wotanClient.InitServiceIdentity("zhen-agentd") // ADR-103 §6: Wotan calls carry zhen-agentd's service token
		c, err := wotanClient.NewClientWithGRPC(addr, transport.WotanGRPCAddr(addr, os.Getenv("WOTAN_GRPC_ADDR")))
		if err != nil {
			return nil, fmt.Errorf("-audit-wotan: %w", err)
		}
		a.client = c
		a.closers = append(a.closers, func() { _ = c.Close() })
		wa, err := claudebridge.NewWotanAuditor(claudebridge.WotanAuditorConfig{
			Pub: claudebridge.WotanClientPublisher{C: c}, Name: "zhen-agentd", Backend: claudebridge.BackendLocal,
		})
		if err != nil {
			return nil, err
		}
		a.wotan = wa
		chain = append(chain, wa)
	}
	if len(chain) > 0 {
		a.auditor = chain
	}
	return a, nil
}

func agentdWellAuditor(ctx context.Context, eventsDSN, requestsDSN string, a *agentdAudit) (*claudebridge.WellAuditor, error) {
	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	open := func(dsn string) (*sql.DB, error) {
		db, err := database.OpenDSN(dsn)
		if err != nil {
			return nil, err
		}
		db.SetMaxOpenConns(2)
		a.closers = append(a.closers, func() { _ = db.Close() })
		return db, db.PingContext(pctx)
	}
	db, err := open(eventsDSN)
	if err != nil {
		return nil, err
	}
	events, err := storage.NewDatabaseStorage(db, "")
	if err != nil {
		return nil, err
	}
	if err := events.MayAppend(pctx, "zhen-agentd", envWellAuditDSN); err != nil {
		return nil, err
	}
	var requests claudebridge.RequestSink
	switch requestsDSN {
	case "":
		zlog.Warn().Msgf("%s is not set: gate decisions are recorded, llm_requests rows are not", envWellOpsDSN)
	default:
		if db, err := open(requestsDSN); err != nil {
			// The trail does not wait for the telemetry.
			zlog.Warn().Msgf("%s: the Well is unreachable (%v); llm_requests rows are not recorded", envWellOpsDSN, err)
		} else {
			requests = requestSink(pctx, db)
		}
	}
	// The gate's decisions are a record: LOG_LEVEL can add to it, not hide it.
	log := slog.New(slog.NewJSONHandler(os.Stderr, klog.SlogOptions(min(klog.InUse(), klog.InfoLevel)))).With("service", "zhen-agentd")
	return agentdWellSink(requests, events, log)
}

func requestSink(ctx context.Context, db *sql.DB) claudebridge.RequestSink {
	energy := claudebridge.LLMRequestsHasEnergy(ctx, db)
	if !energy {
		zlog.Warn().Msg("llm_requests has no energy columns until migration 044 is applied; estimates are dropped")
	}
	return claudebridge.SQLRequestSink{DB: db, Energy: energy}
}

// agentdWellSink says every record the Well refused in the journal: the metric
// (ZhenAuditRecordsLost) only counts them.
func agentdWellSink(requests claudebridge.RequestSink, events audit.Storage, log *slog.Logger) (*claudebridge.WellAuditor, error) {
	return claudebridge.NewWellAuditor(claudebridge.WellAuditorConfig{
		Source: "zhen-agentd", Backend: claudebridge.BackendLocal, Requests: requests, Events: events, Log: log,
	})
}

// auditActionStore turns each Champion gate decision (a tool_call_attempt
// action and its completion) into one audit event, then passes the call
// on to the real store.
//
// The two records do not depend on each other: a decision the action log did
// not take (it refuses a caller's name of more than 20 characters, say, which
// the caller chooses) is an audit event all the same.
type auditActionStore struct {
	inner   champion.ActionStore
	auditor claudebridge.Auditor

	mu      sync.Mutex
	pending map[int64]champion.Action
	unknown int64 // the last id given to a decision the action log did not take, below 0
}

func newAuditActionStore(inner champion.ActionStore, a claudebridge.Auditor) champion.ActionStore {
	if a == nil {
		return inner
	}
	return &auditActionStore{inner: inner, auditor: a, pending: map[int64]champion.Action{}}
}

const maxPendingGateActions = 4096

// LogAction keeps a gate decision until it is complete. Where the action log
// refuses it, the error goes on to the Champion (it counts it, and refuses a
// mutation) with an id of this store's own, below 0, so that the decision comes
// back to UpdateAction.
func (s *auditActionStore) LogAction(ctx context.Context, action *champion.Action) (int64, error) {
	id, err := s.inner.LogAction(ctx, action)
	if action == nil || action.ActionType != "tool_call_attempt" {
		return id, err
	}
	s.mu.Lock()
	if err != nil || id <= 0 {
		s.unknown--
		id = s.unknown
	}
	full := len(s.pending) >= maxPendingGateActions
	if !full {
		s.pending[id] = *action
	}
	s.mu.Unlock()
	if full {
		s.auditor.ToolCall(ctx, gateRecord(*action, "", "", "too many gate decisions are open at once: this one's outcome is not held", 0))
	}
	return id, err
}

func (s *auditActionStore) UpdateAction(ctx context.Context, id int64, status, result, errMsg string, elapsedMs int) error {
	var err error
	if id > 0 {
		err = s.inner.UpdateAction(ctx, id, status, result, errMsg, elapsedMs)
	}
	s.mu.Lock()
	act, ok := s.pending[id]
	delete(s.pending, id)
	s.mu.Unlock()
	if ok {
		s.auditor.ToolCall(ctx, gateRecord(act, status, result, errMsg, elapsedMs))
	}
	return err
}

func (s *auditActionStore) GetActions(ctx context.Context, sessionID string, limit int) ([]champion.Action, error) {
	return s.inner.GetActions(ctx, sessionID, limit)
}

// gateRecord maps a completed tool_call_attempt to a ToolRecord. The
// argument summary is hashed, never recorded.
func gateRecord(act champion.Action, status, result, errMsg string, elapsedMs int) claudebridge.ToolRecord {
	name := strings.TrimSpace(strings.TrimPrefix(act.Intent, "ToolCall:"))
	r := claudebridge.ToolRecord{
		Conversation: act.SessionID,
		Name:         name,
		Provider:     "champion",
		Reason:       errMsg,
		Model:        act.TriggeredBy,
		Backend:      claudebridge.BackendLocal,
		InputBytes:   len(result),
		InputSHA256:  claudebridge.SHA256Hex([]byte(result)),
		Duration:     time.Duration(elapsedMs) * time.Millisecond,
	}
	switch status {
	case "accepted":
		r.Decision = "allowed"
	case "denied_untrusted_justification":
		r.Decision, r.Pending, r.IsError = "refused", true, true
	default:
		r.Decision, r.IsError = "refused", true
	}
	return r
}

// buildConfirmQueue opens the Well's confirmation queue as app_zhen when
// -confirm-queue is set. Unlike the audit sink this is not optional once
// asked for: a queue that cannot be reached would silently turn queued
// writes into denials, so startup fails instead.
func buildConfirmQueue(ctx context.Context, want bool) (claudebridge.ConfirmQueue, func(), error) {
	if !want {
		return nil, func() {}, nil
	}
	db, err := pools.zhen(ctx, "-confirm-queue")
	if err != nil {
		return nil, func() {}, err
	}
	// The pool is shared (pools.go); main closes it.
	return claudebridge.SQLConfirmQueue{DB: db}, func() {}, nil
}
