// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package ops

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"unheaded/cmd/zhen-app/internal/gate"
	"unheaded/cmd/zhen-app/internal/runbooks"
	"unheaded/pkg/httputil"
)

const (
	usualRisk = "medium"
	gatedVia  = "cmd/zhen-agentd /api/v1/tool/exec (Champion gate)"
)

// trust is a trust level: what it is called, and the risks a runbook may not
// have to run at it without "force".
type trust struct {
	says string
	held []string
}

var trusts = map[int]trust{
	1: {"Read-only — all executions require approval", []string{"low", "medium", "high", "critical"}},
	2: {"Write with snapshot — high/critical risk require approval", []string{"high", "critical"}},
	3: {"Autonomous — only critical risk requires approval", []string{"critical"}},
}

// Trust is GET /api/v1/trust.
func (o *Ops) Trust(w http.ResponseWriter, _ *http.Request) {
	level := trusts[o.cfg.TrustLevel]
	httputil.WriteJSON(w, http.StatusOK, object{"trust_level": o.cfg.TrustLevel, "description": level.says, "requires_approval": level.held})
}

// list is every runbook. It answers itself when there is no tree.
func (o *Ops) list(w http.ResponseWriter, r *http.Request) ([]runbooks.Runbook, bool) {
	if o.cfg.RunbooksDir == "" {
		refuse(w, http.StatusServiceUnavailable, "runbooks_not_configured") // ZHEN_PROJECT_ROOT
		return nil, false
	}
	all, err := runbooks.List(o.cfg.RunbooksDir)
	if err != nil {
		o.warn(r, err, "the runbooks cannot be listed")
		refuse(w, http.StatusServiceUnavailable, "runbooks_not_readable")
		return nil, false
	}
	return all, true
}

// find is the runbook the path names, looked up in the list and nowhere else.
// It answers itself when there is none, or more than one.
func (o *Ops) find(w http.ResponseWriter, r *http.Request) (runbooks.Runbook, bool) {
	all, ok := o.list(w, r)
	if !ok {
		return runbooks.Runbook{}, false
	}
	name := r.PathValue("name")
	found, err := runbooks.Find(all, name)
	switch {
	case errors.Is(err, runbooks.ErrUnknown):
		refuse(w, http.StatusNotFound, "Runbook not found: "+name)
	case err != nil:
		refuse(w, http.StatusConflict, err.Error())
	}
	return found, err == nil
}

func (o *Ops) describe(book runbooks.Runbook) (runbooks.Metadata, error) {
	text, err := runbooks.Read(o.cfg.RunbooksDir, book)
	if err != nil {
		return runbooks.Metadata{}, err
	}
	return runbooks.Describe(text)
}

// Runbooks is GET /api/v1/runbooks. One that cannot be read is on the list
// and says so. The name is the one that is looked up, confirmed and run; what
// the file calls itself is beside it when that is another.
func (o *Ops) Runbooks(w http.ResponseWriter, r *http.Request) {
	all, ok := o.list(w, r)
	if !ok {
		return
	}
	type row struct {
		Name        string `json:"name"`
		Other       string `json:"metadata_name,omitempty"`
		Path        string `json:"path"`
		Description string `json:"description"`
		Risk        string `json:"risk"`
		Duration    string `json:"estimated_duration"`
	}
	rows := []row{}
	for _, book := range all {
		about, err := o.describe(book)
		if err != nil {
			about = runbooks.Metadata{Description: "parse error"}
		}
		rows = append(rows, row{Name: book.Path, Other: about.OtherName(book), Path: book.Path + ".yaml", Description: about.Description,
			Risk: or(about.Risk, "unknown"), Duration: or(about.Duration, "?")})
	}
	httputil.WriteJSON(w, http.StatusOK, object{"runbooks": rows, "total": len(rows)})
}

func or(s, other string) string {
	if s == "" {
		return other
	}
	return s
}

// Runbook is GET /api/v1/runbooks/<name>: its text, and the same as JSON.
func (o *Ops) Runbook(w http.ResponseWriter, r *http.Request) {
	book, ok := o.find(w, r)
	if !ok {
		return
	}
	text, err := runbooks.Read(o.cfg.RunbooksDir, book)
	if err != nil {
		o.warn(r, err, "a runbook cannot be read")
		refuse(w, http.StatusServiceUnavailable, "runbook_not_readable")
		return
	}
	var parsed any
	if yaml.Unmarshal(text, &parsed) != nil || parsed == nil {
		parsed = object{}
	}
	httputil.WriteJSON(w, http.StatusOK, object{"name": book.Path, "path": book.Path + ".yaml", "content": string(text), "parsed": asJSON(parsed)})
}

// asJSON is a YAML value as one that encoding/json takes: a mapping's key may
// be a number there, and a number may be infinite.
func asJSON(v any) any {
	switch v := v.(type) {
	case map[string]any:
		for k, item := range v {
			v[k] = asJSON(item)
		}
	case map[any]any:
		out := object{}
		for k, item := range v {
			out[fmt.Sprint(k)] = asJSON(item)
		}
		return out
	case []any:
		for i, item := range v {
			v[i] = asJSON(item)
		}
	case float64:
		if math.IsInf(v, 0) || math.IsNaN(v) {
			return fmt.Sprint(v)
		}
	}
	return v
}

// Execute is POST /api/v1/runbooks/<name>/execute: the daemon's tool
// runbook_execute. A dry run goes through; a live one the daemon holds for the
// person, and runs only when it is approved and sealed. Its status and its
// reason are the answer.
//
// The trust level is a courtesy before that: a person hears that a risk is
// held back here without a call, and may say "force".
func (o *Ops) Execute(w http.ResponseWriter, r *http.Request) {
	var in struct {
		DryRun bool `json:"dry_run"`
		Force  bool `json:"force"`
	}
	// No body is no option.
	if r.ContentLength != 0 && !o.readCall(w, r, &in) {
		return
	}
	book, ok := o.find(w, r)
	if !ok {
		return
	}
	about, err := o.describe(book)
	if !in.DryRun && !in.Force {
		risk := strings.ToLower(or(about.Risk, usualRisk))
		if err != nil {
			o.cfg.Log.Debug().Err(err).Str("runbook", book.Path).Msg("its risk cannot be read; zhen-agentd decides")
		} else if slices.Contains(trusts[o.cfg.TrustLevel].held, risk) {
			httputil.WriteJSON(w, http.StatusForbidden, object{
				"error":       fmt.Sprintf(`Runbook "%s" has risk level "%s" which requires approval at trust level %d`, book.Path, risk, o.cfg.TrustLevel),
				"action":      "Set force=true to execute with explicit approval, or increase ZHENAI_TRUST_LEVEL",
				"trust_level": o.cfg.TrustLevel, "risk": risk,
			})
			return
		}
	}
	reply, err := o.cfg.Daemon.ToolExec(r.Context(), gate.PersonFrom(r.Context()), "runbook_execute",
		object{"name": book.Path, "dry_run": in.DryRun}, "/api/v1/runbooks/<name>/execute")
	if err != nil {
		o.notDone(w, r, "a runbook was not run", err, object{"name": book.Path, "path": book.Path + ".yaml"})
		return
	}
	var said map[string]json.RawMessage
	_ = json.Unmarshal(reply.Body, &said) // an object: the client has seen to that
	out := object{"name": book.Path, "path": book.Path + ".yaml", "dry_run": in.DryRun, "status": "unknown", "gated_via": gatedVia}
	if other := about.OtherName(book); other != "" {
		out["metadata_name"] = other
	}
	for _, key := range []string{"status", "result", "reason", "error", "pending_token", "confirm_endpoint"} {
		if v, ok := said[key]; ok {
			out[key] = v
		}
	}
	httputil.WriteJSON(w, reply.Status, out)
}
