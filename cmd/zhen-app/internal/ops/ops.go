// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package ops

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/rs/zerolog"

	"unheaded/cmd/zhen-app/internal/agentd"
	"unheaded/cmd/zhen-app/internal/gate"
	"unheaded/cmd/zhen-app/internal/outbound"
	"unheaded/pkg/httputil"
	"unheaded/pkg/zhenrag"
)

const (
	// maxCall is the longest body whose text goes on to zhen-agentd. The
	// daemon reads 64 KiB of a call, and what stands around the text in one
	// takes less than the other 4.
	maxCall     = 60 << 10
	maxFileName = 100 // runes
	// maxReason is how much of a sentence of the daemon's the log takes: the
	// longest it has for a runbook, as in the chat (maxRefusal).
	maxReason = 600

	startIt = "Start the daemon: `sudo systemctl start zhen-agentd`"
)

// Target is one service of ZHEN_HEALTH_TARGETS.
type Target struct{ Name, URL string }

// Config is what an Ops is built from.
type Config struct {
	Daemon *agentd.Client
	Probes outbound.Probes
	// Connected is whether the Well answers. It may take its time.
	Connected func() bool

	VorURL, InferenceURL, AgentdURL string
	Targets                         []Target

	RunbooksDir string // "": no runbook routes
	// Model is what the page calls the model when llama-server does not say.
	Model          string
	LocalMaxTokens int
	TrustLevel     int // 1, 2 or 3
	MaxBodyBytes   int

	Log zerolog.Logger
}

// Ops is the handlers of the package.
type Ops struct{ cfg Config }

// New returns an Ops.
func New(cfg Config) *Ops { return &Ops{cfg} }

// Handlers are the routes of the package, by gate.Route's name.
func (o *Ops) Handlers() map[string]http.Handler {
	return map[string]http.Handler{
		"GET /api/v1/runbooks":                 http.HandlerFunc(o.Runbooks),
		"GET /api/v1/runbooks/<name>":          http.HandlerFunc(o.Runbook),
		"POST /api/v1/runbooks/<name>/execute": http.HandlerFunc(o.Execute),
		"GET /api/v1/trust":                    http.HandlerFunc(o.Trust),
		"GET /api/v1/models":                   http.HandlerFunc(o.Models),
		"POST /api/v1/models/switch":           http.HandlerFunc(o.SwitchModel),
		"POST /api/v1/kanban/create":           http.HandlerFunc(o.CreateCard),
		"POST /api/v1/agent/confirm":           Confirm(o.cfg.Daemon, o.cfg.Log),
		"POST /api/v1/generate-file":           http.HandlerFunc(o.GenerateFile),
		"GET /api/v1/stats":                    http.HandlerFunc(o.Stats),
		"GET /api/v1/system/state":             http.HandlerFunc(o.State),
	}
}

// object is a JSON answer; its keys are written in order of name.
type object map[string]any

func refuse(w http.ResponseWriter, status int, word string) {
	httputil.WriteJSON(w, status, object{"error": word})
}

// read reads a body of at most most bytes, a JSON object, into v. It answers
// 400 or 413 itself. A field of another type is a 400 and not its zero value:
// "dry_run": "yes" is no live run.
func (o *Ops) read(w http.ResponseWriter, r *http.Request, most int, v any) bool {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, int64(most)))
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		refuse(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("the request is over %d bytes", most))
	case err != nil:
		refuse(w, http.StatusBadRequest, "the request was not read to its end")
	case !utf8.Valid(b): // encoding/json would put another character in its place
		refuse(w, http.StatusBadRequest, "the body is not valid UTF-8")
	case !bytes.HasPrefix(bytes.TrimSpace(b), []byte("{")) || json.Unmarshal(b, v) != nil:
		refuse(w, http.StatusBadRequest, "the body must be a JSON object with fields of the right type")
	default:
		return true
	}
	return false
}

// readCall reads the body of a request whose text goes on to the daemon.
func (o *Ops) readCall(w http.ResponseWriter, r *http.Request, v any) bool {
	return o.read(w, r, min(o.cfg.MaxBodyBytes, maxCall), v)
}

// notDone says why a call was not made or not answered. more is what else the
// page is told.
func (o *Ops) notDone(w http.ResponseWriter, r *http.Request, what string, err error, more object) {
	status, sentence := agentd.Refusal(err)
	o.warn(r, err, what)
	body := object{"status": "error", "error": sentence}
	if errors.Is(err, agentd.ErrUnreachable) {
		body["note"] = startIt
	}
	for k, v := range more {
		body[k] = v
	}
	httputil.WriteJSON(w, status, body)
}

func (o *Ops) warn(r *http.Request, err error, what string) {
	line := o.cfg.Log.Warn().Err(err)
	if who := gate.PersonFrom(r.Context()); who != nil {
		line = line.Str("subject", who.Subject())
	}
	line.Msg(what)
}

// ── the models ──────────────────────────────────────────────────────────

// models is what the daemon may load and what it has loaded, by their keys.
// reply is the daemon's own answer when that is no list and no error.
func (o *Ops) models(r *http.Request) (keys []string, active string, reply agentd.Reply, err error) {
	reply, err = o.cfg.Daemon.Models(r.Context(), gate.PersonFrom(r.Context()))
	if err != nil || reply.Status != http.StatusOK {
		return nil, "", reply, err
	}
	var body struct {
		Active string `json:"active"`
		Models []struct {
			Key string `json:"key"`
		} `json:"models"`
	}
	if json.Unmarshal(reply.Body, &body) != nil {
		return nil, "", reply, fmt.Errorf("%w: no list of models", agentd.ErrBadReply)
	}
	for _, m := range body.Models {
		keys = append(keys, m.Key)
	}
	return keys, body.Active, reply, nil
}

// Models is GET /api/v1/models. A daemon that does not say is an empty list:
// the page then offers nothing to switch to.
func (o *Ops) Models(w http.ResponseWriter, r *http.Request) {
	keys, active, reply, err := o.models(r)
	if err == nil && reply.Status != http.StatusOK {
		err = fmt.Errorf("HTTP %d: %s", reply.Status, zhenrag.OneLine(reply.Reason(), maxReason))
	}
	if err != nil {
		o.warn(r, err, "zhen-agentd did not list the models")
	}
	body := object{"keys": append([]string{}, keys...), "count": len(keys), "current": nil, "current_label": nil}
	if active != "" {
		body["current"] = active
	} else {
		body["current_label"] = o.cfg.Model
	}
	httputil.WriteJSON(w, http.StatusOK, body)
}

// SwitchModel is POST /api/v1/models/switch: the daemon's tool model_switch.
// The daemon holds it for the person and has the allowlist; the check of the
// key here only answers sooner.
func (o *Ops) SwitchModel(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Key string `json:"key"`
	}
	if !o.readCall(w, r, &in) {
		return
	}
	key := strings.TrimSpace(in.Key)
	if key == "" {
		refuse(w, http.StatusBadRequest, "missing required field: key")
		return
	}
	keys, _, reply, err := o.models(r)
	switch {
	case err != nil:
		o.notDone(w, r, "a model was not switched: zhen-agentd did not list the models", err, nil)
		return
	case reply.Status != http.StatusOK:
		httputil.WriteJSON(w, reply.Status, reply.Body)
		return
	case !slices.Contains(keys, key):
		httputil.WriteJSON(w, http.StatusBadRequest, object{"error": "unknown model key: " + key, "allowed": append([]string{}, keys...)})
		return
	}
	reply, err = o.cfg.Daemon.ToolExec(r.Context(), gate.PersonFrom(r.Context()), "model_switch", object{"key": key}, "/api/v1/models/switch")
	if err != nil {
		o.notDone(w, r, "a model was not switched", err, nil)
		return
	}
	httputil.WriteJSON(w, reply.Status, reply.Body)
}

// ── a card ──────────────────────────────────────────────────────────────

// CreateCard is POST /api/v1/kanban/create: the daemon's tool kanban_create,
// with the card as the page wrote it.
func (o *Ops) CreateCard(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Task json.RawMessage `json:"task"`
	}
	if !o.readCall(w, r, &in) {
		return
	}
	var task struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(in.Task, &task) != nil || strings.TrimSpace(task.ID) == "" {
		fail(w, http.StatusBadRequest, "task object with an id required")
		return
	}
	reply, err := o.cfg.Daemon.ToolExec(r.Context(), gate.PersonFrom(r.Context()), "kanban_create", object{"task": in.Task}, "/api/v1/kanban/create")
	if err != nil {
		o.notDone(w, r, "a card was not made", err, nil)
		return
	}
	httputil.WriteJSON(w, reply.Status, reply.Body)
}

// ── a file ──────────────────────────────────────────────────────────────

// GenerateFile is POST /api/v1/generate-file: the text it is sent, back as a
// download. Nothing is written on this host.
func (o *Ops) GenerateFile(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name    string `json:"filename"`
		Content string `json:"content"`
	}
	if !o.read(w, r, o.cfg.MaxBodyBytes, &in) {
		return
	}
	if in.Content == "" {
		refuse(w, http.StatusBadRequest, "content required")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": fileName(in.Name)}))
	_, _ = io.WriteString(w, in.Content) // a failed write means the client left
}

// fileName is the last element of a path, by either separator, without what
// cannot be seen: a direction mark makes gnp.exe read as exe.png.
func fileName(s string) string {
	s = strings.Map(func(c rune) rune {
		switch {
		case c == '\\':
			return '/'
		case !unicode.IsPrint(c):
			return -1
		}
		return c
	}, s)
	s = strings.TrimSpace(path.Base(strings.TrimSpace(s)))
	if r := []rune(s); len(r) > maxFileName {
		s = string(r[:maxFileName])
	}
	switch s {
	case "", ".", "..", "/":
		return "output.txt"
	}
	return s
}
