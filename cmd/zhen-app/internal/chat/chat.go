// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package chat answers a question: its sources come from vor, its answer from
// the model through zhen-agentd's gate, and there is no other way to the
// model. A stored memory that matches is shown beside the answer and is in
// nothing the daemon is sent.
//
// What vor returns, what the model says and what stands on the board are
// other people's text. It is held to a size, and a tool call in it does not
// go back to the model.
package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"

	"unheaded/cmd/zhen-app/internal/agentd"
	"unheaded/cmd/zhen-app/internal/gate"
	"unheaded/cmd/zhen-app/internal/outbound"
	"unheaded/cmd/zhen-app/internal/well"
	"unheaded/pkg/httputil"
)

const (
	maxSources      = 5
	maxPreviewRunes = 200
	maxResultRunes  = 500
	usualResults    = 10
	maxResults      = 50
	maxSessionBytes = 200
)

// Well is what the chat asks of the Well (internal/well.Store).
type Well interface {
	Connected() bool
	// Command answers the chat commands that read past conversations.
	Command(ctx context.Context, question string) (answer string, ok bool)
	// SideNote is the stored memory that matches a question, or nil.
	SideNote(ctx context.Context, question string) *well.Memory
	Save(ctx context.Context, turns ...well.Turn)
	// The live rows as text for the model, or "".
	BoardContext(ctx context.Context) string
	ActionsContext(ctx context.Context) string
	RunsContext(ctx context.Context) string
}

// Target is a service the live state says is up or down.
type Target struct{ Label, URL string }

// Config is what a Chat is built from.
type Config struct {
	Retriever *Retriever
	Daemon    *agentd.Client
	Well      Well
	Probes    outbound.Probes
	// InferenceURL is llama-server's. It is asked which model it has loaded,
	// and nothing else.
	InferenceURL string
	Health       []Target
	RunbooksDir  string // "": no runbooks
	// Model names the model on the page and in the saved rows, ServedBy says
	// to the model what it runs on.
	Model, ServedBy string
	TrustLevel      int
	// Proc is where the kernel's meminfo is. nil: /proc.
	Proc fs.FS

	MaxBodyBytes, MaxQuestionBytes, MaxFileBytes, MaxTurnBytes, MaxAskBytes int

	Log zerolog.Logger
}

// refusalsLogged is how many questions a minute that found no place are in the
// log: a page that asks in a loop would fill it.
const refusalsLogged = 10

// Chat is the handlers of the chat.
type Chat struct {
	cfg     Config
	history *history
	full    zerolog.Logger // for the questions that found no place
}

// New returns a Chat.
func New(cfg Config) *Chat {
	return &Chat{cfg: cfg, history: newHistory(cfg.MaxTurnBytes),
		full: cfg.Log.Sample(&zerolog.BurstSampler{Burst: refusalsLogged, Period: time.Minute})}
}

// object is a JSON answer; its keys are written in order of name.
type object map[string]any

func refuse(w http.ResponseWriter, status int, word string) {
	httputil.WriteJSON(w, status, object{"error": word})
}

// read reads a request's body into v. It answers 400 or 413 itself.
func (c *Chat) read(w http.ResponseWriter, r *http.Request, v any) bool {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, int64(c.cfg.MaxBodyBytes)))
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		refuse(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("the request is over %d bytes (ZHEN_MAX_BODY_BYTES)", c.cfg.MaxBodyBytes))
	case err != nil:
		refuse(w, http.StatusBadRequest, "the request was not read to its end")
	case !utf8.Valid(b): // encoding/json would put another character in its place
		refuse(w, http.StatusBadRequest, "the body is not valid UTF-8")
	case json.Unmarshal(b, v) != nil:
		refuse(w, http.StatusBadRequest, "the body must be a JSON object with fields of the right type")
	default:
		return true
	}
	return false
}

// question checks what a person asked, in place. It answers itself when that
// is no question; none is what it then says of an empty one.
func (c *Chat) question(w http.ResponseWriter, q *string, none string) bool {
	*q = strings.TrimSpace(*q)
	switch {
	case *q == "":
		refuse(w, http.StatusBadRequest, none)
	case strings.Contains(*q, "\x00"):
		refuse(w, http.StatusBadRequest, "the question holds a NUL")
	case len(*q) > c.cfg.MaxQuestionBytes:
		refuse(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("the question is over %d bytes (ZHEN_MAX_QUESTION_BYTES)", c.cfg.MaxQuestionBytes))
	default:
		return true
	}
	return false
}

// cited is a source as the page lists it under an answer.
type cited struct {
	ID       string  `json:"id"`
	Source   string  `json:"source"`
	Type     string  `json:"type"`
	Preview  string  `json:"preview"`
	Distance float64 `json:"distance"`
}

// Query is POST /api/v1/query: a chat command, or a question to the model.
func (c *Chat) Query(w http.ResponseWriter, r *http.Request) {
	ctx, who := r.Context(), gate.PersonFrom(r.Context())
	if who == nil {
		refuse(w, http.StatusUnauthorized, "login_required")
		return
	}
	var in struct {
		Question string `json:"question"`
		File     string `json:"file_content"`
		Session  string `json:"session_id"`
	}
	if !c.read(w, r, &in) || !c.question(w, &in.Question, "Question required") {
		return
	}
	switch {
	case len(in.File) > c.cfg.MaxFileBytes:
		refuse(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("the attached file is over %d bytes (ZHEN_MAX_FILE_BYTES)", c.cfg.MaxFileBytes))
		return
	case len(in.Session) > maxSessionBytes:
		refuse(w, http.StatusBadRequest, fmt.Sprintf("session_id is longer than %d bytes", maxSessionBytes))
		return
	}
	if answer, ok := c.command(ctx, who, in.Question); ok {
		httputil.WriteJSON(w, http.StatusOK, object{"question": in.Question, "answer": answer, "model": "command", "tokens_used": 0,
			"sources": []cited{}, "elapsed_seconds": 0, "from_command": true})
		return
	}

	// The place comes before the work: a question that is refused has asked
	// neither the Well, nor the probes, nor vor.
	place, err := c.cfg.Daemon.Place(who)
	if err != nil {
		c.noAnswer(w, who, err)
		return
	}
	defer place.Leave()

	// For the page alone: a memory that went to the model could tell it what
	// to do (threat T1).
	memory := c.cfg.Well.SideNote(ctx, in.Question)

	// The name a browser gives its session is a name anybody can give.
	talk := session{person: who.Subject(), id: or(in.Session, "default")}
	ask, tooLong := c.fit(parts{live: c.liveState(ctx, in.Question), file: in.File, prior: c.history.last(talk, replayedTurns), question: in.Question})
	if tooLong != "" {
		refuse(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("%s makes the request over %d bytes (ZHEN_MAX_ASK_BYTES)", tooLong, c.cfg.MaxAskBytes))
		return
	}

	began := time.Now()
	sources := []cited{}
	for _, s := range c.cfg.Retriever.Retrieve(ctx, in.Question, maxSources) {
		sources = append(sources, cited{ID: s.ID, Source: s.Source, Type: s.Type, Preview: clip(s.Content, maxPreviewRunes), Distance: s.Distance})
	}
	answer, err := place.Ask(ctx, ask)
	if err != nil {
		if ctx.Err() == nil { // else nobody is there to read it
			c.noAnswer(w, who, err)
		}
		return
	}
	elapsed := time.Since(began)

	model := c.cfg.Model + "@agentd" // the saved row then says it went through the gate
	c.history.add(talk, in.Question, answer.Text)
	list, err := json.Marshal(sources)
	if err != nil {
		list = []byte("[]")
	}
	c.cfg.Well.Save(ctx, well.Turn{Role: "user", Content: in.Question},
		well.Turn{Role: "assistant", Content: answer.Text, Sources: string(list), Model: model, TokensOut: answer.Tokens, Elapsed: elapsed})
	httputil.WriteJSON(w, http.StatusOK, object{
		"question": in.Question, "answer": answer.Text, "sources": sources, "tokens_used": answer.Tokens,
		"elapsed_seconds": round(elapsed.Seconds(), 2), "model": model, "matched_memory": memory,
	})
}

// noAnswer says why there is none. The log of a gate that is down is the
// client's: one line for all who ask.
func (c *Chat) noAnswer(w http.ResponseWriter, who gate.Person, err error) {
	status, sentence := agentd.Refusal(err)
	body := object{"error": sentence}
	switch {
	case errors.Is(err, agentd.ErrGate):
		body["gate"] = "zhen-agentd"
	case errors.Is(err, agentd.ErrPersonFull), errors.Is(err, agentd.ErrFull):
		c.full.Warn().Err(err).Str("subject", who.Subject()).Msg("a question was refused")
	default:
		c.cfg.Log.Warn().Err(err).Str("subject", who.Subject()).Msg("a question was not answered")
	}
	httputil.WriteJSON(w, status, body)
}

// results holds a request's k to 1 and maxResults.
func results(k *int) int {
	if k == nil {
		return usualResults
	}
	return min(max(*k, 1), maxResults)
}

// Search is POST /api/v1/search: the sheets for a question, and no answer.
func (c *Chat) Search(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Query string `json:"query"`
		K     *int   `json:"k"`
	}
	if !c.read(w, r, &in) || !c.question(w, &in.Query, "Query required") {
		return
	}
	type result struct {
		ID       string  `json:"id"`
		Source   string  `json:"source"`
		Type     string  `json:"type"`
		Content  string  `json:"content"`
		Distance float64 `json:"distance"`
	}
	found := []result{}
	for _, s := range c.cfg.Retriever.Retrieve(r.Context(), in.Query, results(in.K)) {
		found = append(found, result{ID: s.ID, Source: s.Source, Type: s.Type, Content: clip(s.Content, maxResultRunes), Distance: s.Distance})
	}
	httputil.WriteJSON(w, http.StatusOK, object{"query": in.Query, "results": found, "total": len(found)})
}

// Context is POST /api/v1/context: the same sheets, whole, for an agent that
// is about to work on a task (raft/CLAUDE.md).
func (c *Chat) Context(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Task string `json:"task"`
		K    *int   `json:"k"`
	}
	if !c.read(w, r, &in) || !c.question(w, &in.Task, "task is required") {
		return
	}
	type sheet struct {
		Source    string  `json:"source"`
		Type      string  `json:"type"`
		Content   string  `json:"content"`
		Relevance float64 `json:"relevance"`
	}
	k := results(in.K)
	found := c.cfg.Retriever.Retrieve(r.Context(), in.Task, k)
	// 1 for the first, a third for the last: the rank is all there is.
	furthest := 1.0
	if n := len(found); n > 1 {
		furthest = found[n-1].Distance
	}
	sheets := []sheet{}
	for _, s := range found {
		sheets = append(sheets, sheet{Source: s.Source, Type: s.Type, Content: s.Content, Relevance: round(1-s.Distance/(furthest*1.5), 4)})
	}
	httputil.WriteJSON(w, http.StatusOK, object{"task": in.Task, "k": k, "context": sheets})
}

func round(f float64, digits int) float64 {
	scale := math.Pow10(digits)
	return math.Round(f*scale) / scale
}
