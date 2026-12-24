// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package agentd

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	toolPath      = "/api/v1/tool/exec"
	schedulerPath = "/api/v1/scheduler/"
	// emittedBy names this app to the daemon, which gives a pending token to
	// a person's client and never to a model's loop.
	emittedBy = "zhen-web-ui"
)

// reference says why a call is made: here always that the person did it
// themselves. The daemon's gate judges it (champion.Reference).
type reference struct {
	Topic       string `json:"topic"`
	Category    string `json:"category"`
	SourceKind  string `json:"source_kind"`
	SourceTrust string `json:"source_trust"`
	SourceLabel string `json:"source_label"`
}

func byHand(topic, label string) []reference {
	return []reference{{Topic: topic, Category: "user-action", SourceKind: "user-action", SourceTrust: "direct-user", SourceLabel: label}}
}

// tool is one of the daemon's tools this app may call, and no other is.
type tool struct {
	topic string
	limit func(Limits) time.Duration
}

var tools = map[string]tool{
	"model_switch":    {"user-clicked-model-switch", func(l Limits) time.Duration { return l.ModelSwitch }},
	"runbook_execute": {"user-clicked-runbook-execute", func(l Limits) time.Duration { return l.Runbook }},
	"kanban_create":   {"user-clicked-kanban-create", func(l Limits) time.Duration { return l.Kanban }},
}

// ToolExec runs one of the daemon's tools as who. label is the route the
// person's click came in on. The daemon's status and body are the answer; one
// it holds for a confirmation says where to confirm it.
func (c *Client) ToolExec(ctx context.Context, who Caller, name string, args map[string]any, label string) (Reply, error) {
	t, ok := tools[name]
	if !ok {
		return Reply{}, fmt.Errorf("%w: the web UI does not call the tool %q", ErrUnreachable, name)
	}
	reply, err := c.do(ctx, who, call{name: name, path: toolPath, limit: t.limit(c.cfg.Limits), finish: true, body: map[string]any{
		"tool": name, "args": args, "session_id": "zhen-ui-" + uuid.NewString(), "emitted_by": emittedBy, "justification": byHand(t.topic, label),
	}})
	if err != nil {
		return reply, err
	}
	var body map[string]json.RawMessage
	_ = json.Unmarshal(reply.Body, &body) // an object: do has seen to that
	var pending string
	if json.Unmarshal(body["pending_token"], &pending) != nil || pending == "" {
		return reply, nil
	}
	body["confirm_endpoint"] = json.RawMessage(`"` + confirmPath + `"`)
	reply.Body, err = encode(body)
	return reply, err
}

// Schedule has the daemon run a runbook every so often.
func (c *Client) Schedule(ctx context.Context, who Caller, name, every string) (Reply, error) {
	return c.scheduler(ctx, who, "add", map[string]any{"name": name, "every": every})
}

// Unschedule takes a job off the schedule.
func (c *Client) Unschedule(ctx context.Context, who Caller, name string) (Reply, error) {
	return c.scheduler(ctx, who, "remove", map[string]any{"name": name})
}

// PauseScheduler stops every scheduled job from starting, or lets them again.
func (c *Client) PauseScheduler(ctx context.Context, who Caller, paused bool) (Reply, error) {
	return c.scheduler(ctx, who, "pause", map[string]any{"paused": paused})
}

func (c *Client) scheduler(ctx context.Context, who Caller, op string, body map[string]any) (Reply, error) {
	body["justification"], body["emitted_by"] = byHand("user-typed-schedule-command", "chat: "+op), emittedBy
	return c.do(ctx, who, call{name: "schedule " + op, path: schedulerPath + op, limit: c.cfg.Limits.Scheduler, body: body, finish: true, urgent: body["paused"] == true})
}

// Job is one scheduled runbook.
type Job struct {
	Name       string `json:"name"`
	Runbook    string `json:"runbook"`
	Every      string `json:"every"`
	Enabled    bool   `json:"enabled"`
	LastStatus string `json:"last_status"`
	LastError  string `json:"last_error"`
	Refused    string `json:"refused"`
	Note       string `json:"note"`
	NextDue    string `json:"next_due"`
}

// Jobs is the daemon's schedule.
type Jobs struct {
	Jobs   []Job  `json:"jobs"`
	Paused bool   `json:"paused"`
	Config string `json:"config"`
}

// Schedules is the daemon's schedule as it stands.
func (c *Client) Schedules(ctx context.Context, who Caller) (Reply, error) {
	return c.do(ctx, who, call{name: "schedule list", path: schedulerPath + "list", limit: c.cfg.Limits.Scheduler, read: true})
}

// Reason is why the daemon did not do what it was asked, for a chat answer.
// A held change has a token the chat cannot redeem, so the answer names the
// client that can and does not show the token.
func (r Reply) Reason() string {
	var body map[string]json.RawMessage
	_ = json.Unmarshal(r.Body, &body)
	word := func(key string) string {
		var s string
		_ = json.Unmarshal(body[key], &s)
		return strings.TrimSpace(s)
	}
	if word("status") == "pending_confirmation" {
		return "this change answers to a person: use `/schedule` in zhen-cli, then `/confirm <token>`"
	}
	for _, key := range []string{"reason", "error"} {
		if s := word(key); s != "" {
			return s
		}
	}
	return "zhen-agentd gave no reason"
}
