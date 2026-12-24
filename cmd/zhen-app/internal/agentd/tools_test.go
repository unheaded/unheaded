// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package agentd

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"unheaded/cmd/zhen-app/internal/gate/gatetest"
)

// seen is a daemon that answers every call with one body and keeps the last.
type seen struct {
	method, path, bearer string
	body                 map[string]any
	calls                int
}

func (s *seen) client(t *testing.T, status int, reply string) *Client {
	t.Helper()
	return client(t, func(w http.ResponseWriter, r *http.Request) {
		s.calls++
		s.method, s.path, s.bearer, s.body = r.Method, r.URL.Path, r.Header.Get("Authorization"), nil
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &s.body)
		answers(status, reply)(w, r)
	}, time.Minute)
}

func directUser(topic, label string) []any {
	return []any{map[string]any{"topic": topic, "category": "user-action", "source_kind": "user-action", "source_trust": "direct-user", "source_label": label}}
}

func TestAToolIsRunAsThePersonWhoClicked(t *testing.T) {
	for tool, topic := range map[string]string{
		"model_switch": "user-clicked-model-switch", "runbook_execute": "user-clicked-runbook-execute", "kanban_create": "user-clicked-kanban-create",
	} {
		var s seen
		c := s.client(t, http.StatusOK, `{"status":"ok","result":{"a":"<b>"}}`)
		reply, err := c.ToolExec(t.Context(), gatetest.Operator(), tool, map[string]any{"key": "k"}, "/api/v1/x")
		if err != nil || reply.Status != http.StatusOK || string(reply.Body) != `{"status":"ok","result":{"a":"<b>"}}` {
			t.Errorf("%s: %d %s %v", tool, reply.Status, reply.Body, err)
		}
		session, _ := s.body["session_id"].(string)
		delete(s.body, "session_id")
		want := map[string]any{"tool": tool, "args": map[string]any{"key": "k"}, "emitted_by": "zhen-web-ui", "justification": directUser(topic, "/api/v1/x")}
		if s.method != http.MethodPost || s.path != "/api/v1/tool/exec" || s.bearer != "Bearer test-olga" || len(session) < 20 || !reflect.DeepEqual(s.body, want) {
			t.Errorf("%s: %s %s %q session %q\n%v", tool, s.method, s.path, s.bearer, session, s.body)
		}
	}
	var s seen
	if _, err := s.client(t, http.StatusOK, `{}`).ToolExec(t.Context(), gatetest.Operator(), "file_write", nil, "x"); err == nil || s.calls != 0 {
		t.Errorf("a tool the web UI has no button for: %v, %d calls", err, s.calls)
	}
}

func TestAHeldCallSaysWhereToConfirmIt(t *testing.T) {
	var s seen
	c := s.client(t, http.StatusForbidden, `{"status":"pending_confirmation","pending_token":"pend-1","reason":"held"}`)
	reply, err := c.ToolExec(t.Context(), gatetest.Operator(), "model_switch", nil, "x")
	var got map[string]any
	_ = json.Unmarshal(reply.Body, &got)
	want := map[string]any{"status": "pending_confirmation", "pending_token": "pend-1", "reason": "held", "confirm_endpoint": "/api/v1/agent/confirm"}
	if err != nil || reply.Status != http.StatusForbidden || !reflect.DeepEqual(got, want) {
		t.Errorf("%d %v %v", reply.Status, got, err)
	}
	for _, body := range []string{`{"status":"denied","reason":"no"}`, `{"status":"denied","pending_token":""}`, `{"status":"denied","pending_token":null}`} {
		reply, err := s.client(t, http.StatusForbidden, body).ToolExec(t.Context(), gatetest.Operator(), "model_switch", nil, "x")
		if err != nil || string(reply.Body) != body {
			t.Errorf("a refusal comes back changed: %s, %v", reply.Body, err)
		}
	}
}

func TestTheModelsAreRead(t *testing.T) {
	var s seen
	reply, err := s.client(t, http.StatusOK, `{"models":[]}`).Models(t.Context(), gatetest.Viewer())
	if err != nil || string(reply.Body) != `{"models":[]}` || s.method != http.MethodGet || s.path != "/api/v1/models" || s.bearer != "Bearer test-vic" || s.body != nil {
		t.Errorf("%s %v: %+v", reply.Body, err, s)
	}
}

// ── the scheduler (raft/tests/test_zhen_scheduler_client.py) ────────────

func TestTheSchedulerIsChangedAsThePersonWhoTyped(t *testing.T) {
	var s seen
	c := s.client(t, http.StatusOK, `{"status":"ok","result":{"runbook":"observe/service-health-sweep"}}`)
	for op, do := range map[string]struct {
		call func() (Reply, error)
		body map[string]any
	}{
		"add": {func() (Reply, error) {
			return c.Schedule(t.Context(), gatetest.Operator(), "service-health-sweep", "6h")
		}, map[string]any{"name": "service-health-sweep", "every": "6h"}},
		"remove": {func() (Reply, error) { return c.Unschedule(t.Context(), gatetest.Operator(), "a") }, map[string]any{"name": "a"}},
		"pause":  {func() (Reply, error) { return c.PauseScheduler(t.Context(), gatetest.Operator(), true) }, map[string]any{"paused": true}},
	} {
		reply, err := do.call()
		do.body["emitted_by"], do.body["justification"] = "zhen-web-ui", directUser("user-typed-schedule-command", "chat: "+op)
		if err != nil || reply.Status != http.StatusOK || s.method != http.MethodPost || s.path != "/api/v1/scheduler/"+op ||
			s.bearer != "Bearer test-olga" || !reflect.DeepEqual(s.body, do.body) {
			t.Errorf("%s: %d %v\n%+v", op, reply.Status, err, s)
		}
	}
	if _, err := c.PauseScheduler(t.Context(), gatetest.Operator(), false); err != nil || s.body["paused"] != false {
		t.Errorf("resume: %v, %v", s.body, err)
	}
	if _, err := c.Schedules(t.Context(), gatetest.Operator()); err != nil || s.method != http.MethodGet || s.path != "/api/v1/scheduler/list" || s.body != nil {
		t.Errorf("list: %+v, %v", s, err)
	}
}

func TestAReasonForTheChat(t *testing.T) {
	const held = "this change answers to a person: use `/schedule` in zhen-cli, then `/confirm <token>`"
	for body, want := range map[string]string{
		`{"status":"error","reason":"runbook x: status \"draft\""}`:                        `runbook x: status "draft"`,
		`{"error":"no such job"}`:                                                          "no such job",
		`{"status":"pending_confirmation","reason":"held","pending_token":"canary-token"}`: held,
		`{"status":"error","pending_token":"canary-token"}`:                                "zhen-agentd gave no reason",
		`{"reason":7}`: "zhen-agentd gave no reason",
	} {
		if got := (Reply{Body: json.RawMessage(body)}).Reason(); got != want || strings.Contains(got, "canary") {
			t.Errorf("%s: %q", body, got)
		}
	}
}

// TestEachCallHasItsOwnLimit: one limit is short and the rest are long, and
// only its call ends.
func TestEachCallHasItsOwnLimit(t *testing.T) {
	hold := make(chan struct{})
	who := gatetest.Operator()
	calls := map[string]func(*Client) error{
		"ask":     func(c *Client) error { _, err := c.Ask(t.Context(), who, NewQuestion("q", "q")); return err },
		"runbook": func(c *Client) error { _, err := c.ToolExec(t.Context(), who, "runbook_execute", nil, ""); return err },
		"confirm": func(c *Client) error { _, err := c.Confirm(t.Context(), who, "t"); return err },
		"switch":  func(c *Client) error { _, err := c.ToolExec(t.Context(), who, "model_switch", nil, ""); return err },
		"kanban":  func(c *Client) error { _, err := c.ToolExec(t.Context(), who, "kanban_create", nil, ""); return err },
		"schedule": func(c *Client) error {
			_, err := c.PauseScheduler(t.Context(), who, true)
			return err
		},
		"models": func(c *Client) error { _, err := c.Models(t.Context(), who); return err },
	}
	short := map[string]func(*Limits) *time.Duration{
		"ask": func(l *Limits) *time.Duration { return &l.Ask }, "runbook": func(l *Limits) *time.Duration { return &l.Runbook },
		"confirm": func(l *Limits) *time.Duration { return &l.Runbook }, "switch": func(l *Limits) *time.Duration { return &l.ModelSwitch },
		"kanban": func(l *Limits) *time.Duration { return &l.Kanban }, "schedule": func(l *Limits) *time.Duration { return &l.Scheduler },
		"models": func(l *Limits) *time.Duration { return &l.Probe },
	}
	base := client(t, func(http.ResponseWriter, *http.Request) { <-hold }, time.Minute).cfg.BaseURL
	t.Cleanup(func() { close(hold) }) // before the server's own Close
	for name, do := range calls {
		one := clientAt(t, base, time.Minute, io.Discard)
		*short[name](&one.cfg.Limits) = 50 * time.Millisecond
		ended := make(chan error, 1)
		go func() { ended <- do(one) }()
		select {
		case err := <-ended:
			if !errors.Is(err, ErrUnreachable) && !errors.Is(err, ErrGate) {
				t.Errorf("%s: %v", name, err)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("%s does not end at its limit", name)
		}
	}
}
