// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package ops

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sync"
	"time"

	"unheaded/cmd/zhen-app/internal/outbound"
	"unheaded/pkg/httputil"
)

const maxStatus = 32 // runes

// ownSlots are the keys of the state that are the app's own.
var ownSlots = []string{"timestamp", "webui", "vor", "llama_server", "agentd"}

// OwnSlot reports whether a health target may not have that name.
func OwnSlot(name string) bool { return slices.Contains(ownSlots, name) }

// Stats is GET /api/v1/stats: what the sidebar shows, and what the page polls
// for the model that is loaded.
func (o *Ops) Stats(w http.ResponseWriter, r *http.Request) {
	var vor json.RawMessage
	var model string
	var both sync.WaitGroup
	both.Go(func() { vor, _ = o.cfg.Probes.Health(r.Context(), o.cfg.VorURL+"/api/health") })
	both.Go(func() { model = o.cfg.Probes.LoadedModel(r.Context(), o.cfg.InferenceURL) })
	both.Wait()
	httputil.WriteJSON(w, http.StatusOK, object{
		"backend": "vor", "vor_url": outbound.Origin(o.cfg.VorURL), "vor_health": vor,
		"inference_url": outbound.Origin(o.cfg.InferenceURL), "inference_model": or(model, o.cfg.Model),
		"local_max_tokens": o.cfg.LocalMaxTokens,
		"memory_match":     "postgres full-text (english)", "memory_recall": "display-only (T1 closed)",
	})
}

// State is GET /api/v1/system/state: a slot for each service, null when it is
// down. All are asked at once, and none is waited for past the probe's limit.
func (o *Ops) State(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	asks := map[string]func() any{
		"vor": func() any {
			says, _ := o.cfg.Probes.Health(ctx, o.cfg.VorURL+"/api/health")
			return says
		},
		"llama_server": func() any {
			name, up := o.cfg.Probes.Model(ctx, o.cfg.InferenceURL)
			switch {
			case !up:
				return nil
			case name == "":
				return object{"status": "ok", "model": nil}
			}
			return object{"status": "ok", "model": name}
		},
		"agentd": func() any {
			if !o.cfg.Probes.Up(ctx, o.cfg.AgentdURL+"/health")[0] {
				return nil
			}
			return object{"status": "ok", "url": outbound.Origin(o.cfg.AgentdURL)}
		},
		// An app that cannot start serves no page, so there is no error to show.
		"webui": func() any {
			return object{"status": "ok", "rag_ready": true, "well_connected": o.wellAnswers(), "startup_error": nil}
		},
	}
	for _, t := range o.cfg.Targets {
		asks[t.Name] = func() any { return o.target(ctx, t) }
	}
	state := object{"timestamp": time.Now().UTC().Format("2006-01-02T15:04:05Z")}
	var mu sync.Mutex
	var all sync.WaitGroup
	for name, ask := range asks {
		all.Go(func() {
			slot := ask()
			mu.Lock()
			defer mu.Unlock()
			state[name] = slot
		})
	}
	all.Wait()
	httputil.WriteJSON(w, http.StatusOK, state)
}

// target is a service's slot: where it is, and the few things the page shows
// of what it says.
func (o *Ops) target(ctx context.Context, t Target) any {
	says, up := o.cfg.Probes.Health(ctx, t.URL)
	if !up {
		return nil
	}
	slot := object{"status": "ok", "url": outbound.Origin(t.URL)}
	// Each field by itself: one of another type is left out alone.
	var said map[string]json.RawMessage
	_ = json.Unmarshal(says, &said) // without it the service is up and says nothing
	var status string
	if json.Unmarshal(said["status"], &status) == nil && status != "" {
		if r := []rune(status); len(r) > maxStatus {
			status = string(r[:maxStatus])
		}
		slot["status"] = status
	}
	var on bool
	if json.Unmarshal(said["wotan_enabled"], &on) == nil {
		slot["wotan_enabled"] = on
	}
	for _, key := range []string{"rooms", "total_members"} {
		var n float64
		if json.Unmarshal(said[key], &n) == nil {
			slot[key] = n
		}
	}
	return slot
}

// wellAnswers is Connected inside the probe's limit. A check that takes longer
// ends by itself, and the next request has its word.
func (o *Ops) wellAnswers() bool {
	answer := make(chan bool, 1)
	go func() { answer <- o.cfg.Connected() }()
	select {
	case up := <-answer:
		return up
	case <-time.After(o.cfg.Probes.Timeout):
		return false
	}
}
