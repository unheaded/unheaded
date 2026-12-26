// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"unheaded/pkg/agent"
	"unheaded/pkg/champion"
	"unheaded/pkg/claudebridge"
	"unheaded/pkg/metrics/prom"
)

type recAudit struct {
	mu    sync.Mutex
	reqs  []claudebridge.RequestRecord
	tools []claudebridge.ToolRecord
}

func (a *recAudit) Request(_ context.Context, r claudebridge.RequestRecord) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.reqs = append(a.reqs, r)
}

func (a *recAudit) ToolCall(_ context.Context, r claudebridge.ToolRecord) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.tools = append(a.tools, r)
}

func fakeLlama(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestLlamaLLM_AuditsOneLocalRowPerCall(t *testing.T) {
	srv := fakeLlama(t, 200, `{"model":"qwen-7b.gguf","choices":[{"finish_reason":"stop","message":{"content":"the answer S2B-SECRET-MARKER"}}],"usage":{"prompt_tokens":120,"completion_tokens":30}}`)
	rec := &recAudit{}
	l := &llamaLLM{client: srv.Client(), baseURL: srv.URL, model: "qwen-7b", audit: rec}
	ctx := withRunID(context.Background())
	for i := 0; i < 2; i++ {
		if _, err := l.Complete(ctx, []agent.Message{{Role: "user", Content: "q S2B-SECRET-MARKER"}}, 64, 0, 42); err != nil {
			t.Fatal(err)
		}
	}
	if len(rec.reqs) != 2 {
		t.Fatalf("records = %d, want 2", len(rec.reqs))
	}
	r := rec.reqs[0]
	if r.Backend != claudebridge.BackendLocal || r.Cost != 0 || r.InputTokens != 120 || r.OutputTokens != 30 ||
		r.Model != "qwen-7b" || r.ServedBy != "qwen-7b.gguf" || r.StopReason != "stop" || !r.Sent || r.Err != "" {
		t.Errorf("record = %+v", r)
	}
	if rec.reqs[0].Conversation != rec.reqs[1].Conversation || rec.reqs[0].Conversation != runIDFrom(ctx) {
		t.Error("calls of one run do not share its conversation id")
	}
}

func TestLlamaLLM_AuditsFailures(t *testing.T) {
	srv := fakeLlama(t, 503, `loading model`)
	rec := &recAudit{}
	l := &llamaLLM{client: srv.Client(), baseURL: srv.URL, model: "qwen-7b", audit: rec}
	if _, err := l.Complete(context.Background(), []agent.Message{{Role: "user", Content: "q"}}, 64, 0, 0); err == nil {
		t.Fatal("503 accepted")
	}
	if len(rec.reqs) != 1 || rec.reqs[0].Err == "" || rec.reqs[0].Conversation == "" {
		t.Errorf("records = %+v", rec.reqs)
	}
}

func TestLlamaLLM_NoAuditorStillWorks(t *testing.T) {
	srv := fakeLlama(t, 200, `{"choices":[{"message":{"content":"ok"}}]}`)
	l := &llamaLLM{client: srv.Client(), baseURL: srv.URL, model: "m"}
	if got, err := l.Complete(context.Background(), []agent.Message{{Role: "user", Content: "q"}}, 8, 0, 0); err != nil || got != "ok" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestAuditActionStore_OneEventPerGateDecision(t *testing.T) {
	rec := &recAudit{}
	store := newAuditActionStore(&stderrActionStore{}, rec)
	root := t.TempDir()
	champ, err := champion.New(champion.Config{ProjectRoot: root, SessionID: "run-1"}, store)
	if err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(root, "a.txt")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := champ.Dispatch(ctx, champion.ToolCall{Name: "read_file", Args: map[string]any{"path": f}, EmittedBy: "zhen-agent/qwen-7b"}); err != nil {
		t.Fatal(err)
	}
	_, _ = champ.Dispatch(ctx, champion.ToolCall{Name: "write_file", Args: map[string]any{"path": f, "content": "S2B-SECRET-MARKER"}, EmittedBy: "zhen-agent/qwen-7b"})
	_, _ = champ.Dispatch(ctx, champion.ToolCall{Name: "write_file", Args: map[string]any{"path": f, "content": "rm -rf /"}, EmittedBy: "zhen-agent/qwen-7b"})

	if len(rec.tools) != 3 {
		t.Fatalf("gate events = %d, want 3: %+v", len(rec.tools), rec.tools)
	}
	got := []string{}
	for _, r := range rec.tools {
		got = append(got, r.Name+":"+r.Decision)
		if strings.Contains(r.Reason+r.InputSHA256+r.Name, "S2B-SECRET-MARKER") {
			t.Error("argument text reached the audit record")
		}
		if r.Backend != claudebridge.BackendLocal || r.Model != "zhen-agent/qwen-7b" || r.Conversation != "run-1" {
			t.Errorf("record = %+v", r)
		}
	}
	if strings.Join(got, ",") != "read_file:allowed,write_file:refused,write_file:refused" {
		t.Errorf("decisions = %v", got)
	}
	if !rec.tools[1].Pending || rec.tools[2].Pending {
		t.Errorf("pending flags: untrusted write %v, destructive write %v", rec.tools[1].Pending, rec.tools[2].Pending)
	}
}

func TestNewAuditActionStore_NilAuditorIsPassThrough(t *testing.T) {
	inner := &stderrActionStore{}
	if got := newAuditActionStore(inner, nil); got != champion.ActionStore(inner) {
		t.Error("nil auditor should leave the store as is")
	}
}

func TestBuildAgentdAudit_FlagWithoutEnvFails(t *testing.T) {
	t.Setenv("WELL_OPS_DSN", "")
	t.Setenv("WELL_AUDIT_DSN", "")
	t.Setenv("WOTAN_ADDR", "")
	if _, err := buildAgentdAudit(context.Background(), true, false); err == nil || !strings.Contains(err.Error(), "WELL_AUDIT_DSN") {
		t.Errorf("-audit-well without env: %v", err)
	}
	if _, err := buildAgentdAudit(context.Background(), false, true); err == nil || !strings.Contains(err.Error(), "WOTAN_ADDR") {
		t.Errorf("-audit-wotan without env: %v", err)
	}
	a, err := buildAgentdAudit(context.Background(), false, false)
	if err != nil || a.auditor != nil {
		t.Errorf("no flags: %v, auditor %v", err, a.auditor)
	}
}

// The trail has a login of its own; request rows need ops_writer's.
func TestAuditDSNs(t *testing.T) {
	for _, c := range []struct{ audit, ops, events, requests string }{
		{"", "", "", ""}, {"a", "", "a", ""}, {"", "o", "o", "o"}, {" a ", " o ", "a", "o"},
	} {
		t.Setenv("WELL_AUDIT_DSN", c.audit)
		t.Setenv("WELL_OPS_DSN", c.ops)
		if events, requests := auditDSNs(); events != c.events || requests != c.requests {
			t.Errorf("%q and %q: events %q, requests %q", c.audit, c.ops, events, requests)
		}
	}
}

func TestBuildAgentdAudit_WellDownWarnsAndContinues(t *testing.T) {
	t.Setenv("WELL_AUDIT_DSN", "postgres://audit_writer:x@127.0.0.1:1/unheaded_ops?sslmode=disable&connect_timeout=2")
	t.Setenv("WELL_OPS_DSN", "")
	a, err := buildAgentdAudit(context.Background(), true, false)
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	if a.well != nil || a.auditor != nil {
		t.Error("an unreachable Well was wired as a sink")
	}
}

type refusingSink struct{}

func (refusingSink) InsertLLMRequest(context.Context, claudebridge.LLMRequestRow) error {
	return errors.New("the Well said no")
}

func TestAgentdWellSink_SaysWhatTheWellRefused(t *testing.T) {
	var journal bytes.Buffer
	w, err := agentdWellSink(refusingSink{}, nil, slog.New(slog.NewJSONHandler(&journal, nil)))
	if err != nil {
		t.Fatal(err)
	}
	w.Request(context.Background(), claudebridge.RequestRecord{Conversation: "c", Model: "m"})
	if err := w.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(journal.String(), "audit_sink_error") || !strings.Contains(journal.String(), "the Well said no") {
		t.Errorf("a lost audit record is not in the journal: %q", journal.String())
	}
}

// The packaged unit's switch is one the daemon has, off until a host has the
// login it needs.
func TestUnit_AuditWellSwitch(t *testing.T) {
	unit, err := os.ReadFile("../../deploy/systemd/zhen-agentd.service")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"\nEnvironment=ZHEN_AUDIT_WELL=false\n", "\n    -audit-well=${ZHEN_AUDIT_WELL} \\\n"} {
		if !strings.Contains(string(unit), want) {
			t.Errorf("the unit lacks %q", want)
		}
	}
}

// refusingActions is an action log that takes nothing, as the Well's does for
// a caller's name of more than 20 characters.
type refusingActions struct{ champion.ActionStore }

func (refusingActions) LogAction(context.Context, *champion.Action) (int64, error) {
	return 0, errors.New("value too long for type character varying(20)")
}

func (refusingActions) UpdateAction(_ context.Context, id int64, _, _, _ string, _ int) error {
	return fmt.Errorf("no such action %d", id)
}

// A gate decision the action log does not take is still an audit event, with
// the decision: what a caller says of itself cannot keep both quiet.
func TestAuditActionStore_ActionLogRefuses(t *testing.T) {
	rec := &recAudit{}
	root := t.TempDir()
	champ, err := champion.New(champion.Config{ProjectRoot: root, SessionID: "run-1"}, newMetricsActionStore(newAuditActionStore(refusingActions{}, rec)))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	_, _ = champ.Dispatch(ctx, champion.ToolCall{Name: "kanban_list", EmittedBy: "a-caller-with-a-name-of-its-own"})
	_, _ = champ.Dispatch(ctx, champion.ToolCall{Name: "write_file", Args: map[string]any{"path": filepath.Join(root, "x"), "content": "rm -rf /"}, EmittedBy: "a-caller-with-a-name-of-its-own"})
	_, _ = champ.Dispatch(ctx, champion.ToolCall{Name: "no\x00tool", EmittedBy: "a-caller-with-a-name-of-its-own"})
	got := []string{}
	for _, r := range rec.tools {
		got = append(got, r.Name+":"+r.Decision)
		if r.Model != "a-caller-with-a-name-of-its-own" {
			t.Errorf("who asked: %+v", r)
		}
	}
	if want := "kanban_list:allowed,write_file:refused,no\x00tool:refused"; strings.Join(got, ",") != want {
		t.Errorf("%q, want %q", got, want)
	}
	// A mutation is refused when its own row cannot be written.
	if err := champ.WriteFile(ctx, filepath.Join(root, "y"), "text"); !errors.Is(err, champion.ErrAuditUnavailable) {
		t.Errorf("a write with no row in the action log: %v", err)
	}
}

// More decisions open at once than are held: each is still an event.
func TestAuditActionStore_ManyOpen(t *testing.T) {
	rec := &recAudit{}
	s := newAuditActionStore(refusingActions{}, rec)
	ids := make([]int64, 0, maxPendingGateActions+3)
	for range maxPendingGateActions + 3 {
		id, err := s.LogAction(context.Background(), &champion.Action{ActionType: "tool_call_attempt", Intent: "ToolCall: x"})
		if err == nil {
			t.Fatal("the Champion is not told that the action log refused")
		}
		ids = append(ids, id)
	}
	for _, id := range ids {
		_ = s.UpdateAction(context.Background(), id, "accepted", "", "", 0)
	}
	if len(rec.tools) != maxPendingGateActions+3 {
		t.Errorf("%d events of %d decisions", len(rec.tools), maxPendingGateActions+3)
	}
}

// One store serves every Champion, so calls come at once (-race).
func TestMetricsActionStore_ManyAtOnce(t *testing.T) {
	m := newMetricsActionStore(&countingActions{})
	m.maxRecorded = 8
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 500 {
				id, _ := m.LogAction(context.Background(), &champion.Action{ActionType: "x"})
				_ = m.UpdateAction(context.Background(), id, "accepted", "", "", 0)
			}
		})
	}
	wg.Wait()
}

type countingActions struct {
	champion.ActionStore
	n atomic.Int64
}

func (c *countingActions) LogAction(context.Context, *champion.Action) (int64, error) {
	return c.n.Add(1), nil
}
func (c *countingActions) UpdateAction(context.Context, int64, string, string, string, int) error {
	return nil
}

// A trail that was asked for and is not there is a number a rule can read.
func TestAuditTrailUp(t *testing.T) {
	t.Setenv("WELL_AUDIT_DSN", "postgres://audit_writer:x@127.0.0.1:1/unheaded_ops?sslmode=disable&connect_timeout=2")
	t.Setenv("WELL_OPS_DSN", "")
	claudebridge.AuditTrailUp(true)
	a, err := buildAgentdAudit(context.Background(), true, false)
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	if !a.wellMissing() || !strings.Contains(auditSeries(t), `zhen_audit_trail_up{sink="well"} 0`) {
		t.Errorf("missing %v:\n%s", a.wellMissing(), auditSeries(t))
	}
	if b, err := buildAgentdAudit(context.Background(), false, false); err != nil || b.wellMissing() {
		t.Errorf("not asked for: %v", err)
	}
}

func auditSeries(t *testing.T) string {
	t.Helper()
	w := httptest.NewRecorder()
	prom.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return w.Body.String()
}

// The unknown ids of decisions the action log refused go no further.
func TestAuditActionStore_UnknownIDStaysHere(t *testing.T) {
	inner := &updatedActions{}
	s := newAuditActionStore(inner, &recAudit{})
	id, _ := s.LogAction(context.Background(), &champion.Action{ActionType: "tool_call_attempt"})
	if err := s.UpdateAction(context.Background(), id, "accepted", "", "", 0); err != nil || inner.n != 0 || id >= 0 {
		t.Errorf("id %d: %v, %d updates", id, err, inner.n)
	}
}

type updatedActions struct {
	refusingActions
	n int
}

func (u *updatedActions) UpdateAction(context.Context, int64, string, string, string, int) error {
	u.n++
	return nil
}
