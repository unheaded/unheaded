// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package agentd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
)

const (
	askPath = "/api/v1/agent/ask"
	// maxSeedRunes is how much of the question seeds the daemon's retrieval.
	maxSeedRunes = 2000

	gateDown = "zhen-agentd not reachable; the gate is required"
	noAnswer = "(empty answer from zhen-agentd)"
)

// ErrGate: zhen-agentd could not gate the question. There is no other way to
// the model, so there is no answer.
var ErrGate = errors.New(gateDown)

// gateError is an ErrGate with what the page says of it.
type gateError string

func (e gateError) Error() string        { return string(e) }
func (e gateError) Is(target error) bool { return target == ErrGate }

// Question is a question as the daemon takes it.
type Question struct {
	// Goal is all the model is given: the question, and what stands before it.
	Goal string `json:"goal"`
	// Seed is the question alone. It chooses the daemon's sources, so the
	// words before the question do not.
	Seed        string  `json:"question"`
	K           int     `json:"k"`
	MaxTokens   int     `json:"max_tokens"`
	MaxTurns    int     `json:"max_turns"`
	Temperature float64 `json:"temperature"`
	RandomSeed  int     `json:"seed"`
	// Tainted says that Goal holds more than the person's question. The daemon
	// then holds the first change of the run for a person too. A daemon from
	// before the field does not know it, and holds only what comes after a
	// tool's output.
	Tainted bool `json:"tainted"`
}

// NewQuestion is a question with the settings the web UI asks with.
func NewQuestion(goal, question string) Question {
	tainted := goal != question
	if r := []rune(question); len(r) > maxSeedRunes {
		question = string(r[:maxSeedRunes])
	}
	return Question{Goal: goal, Seed: question, K: 5, MaxTokens: 600, MaxTurns: 4, Temperature: 0, RandomSeed: 42, Tainted: tainted}
}

// Size is how many bytes the daemon is sent.
func (q Question) Size() int {
	b, err := encode(q)
	if err != nil {
		return math.MaxInt
	}
	return len(b)
}

// Answer is what the model said, and how many tokens it took to say it.
type Answer struct {
	Text   string
	Tokens int
}

// Ask puts a question to the model through the daemon's gate, as who. It ends
// with ctx: nobody reads the answer to a closed tab, and there is one model
// for everybody.
//
// An error is ErrGate when the daemon is away, refuses, is full or fails. The
// log has one line when that begins and one when it is over, however many ask.
func (c *Client) Ask(ctx context.Context, who Caller, q Question) (Answer, error) {
	reply, err := c.do(ctx, who, call{name: "question", path: askPath, limit: c.cfg.Limits.Ask, body: q})
	switch {
	case errors.Is(err, ErrPersonFull) || errors.Is(err, ErrFull):
		return Answer{}, err // never sent: it says nothing of the daemon
	case ctx.Err() != nil:
		return Answer{}, ctx.Err()
	case reply.Status == http.StatusUnauthorized, reply.Status == http.StatusForbidden:
		return Answer{}, c.gateIsDown(gateError(fmt.Sprintf("zhen-agentd refused the web UI (HTTP %d): check the login's role "+
			"and the daemon's ZHEN_UI_FRONTS", reply.Status)), err)
	case reply.Status == http.StatusTooManyRequests, reply.Status >= 500:
		return Answer{}, c.gateIsDown(gateError(fmt.Sprintf("%s (HTTP %d)", gateDown, reply.Status)), err)
	case errors.Is(err, ErrUnreachable):
		return Answer{}, c.gateIsDown(gateError(gateDown), err)
	case err != nil:
		return Answer{}, err
	case reply.Status > 299:
		return Answer{}, fmt.Errorf("%w: HTTP %d", ErrBadReply, reply.Status)
	}
	c.gateIsUp()
	// Each field by itself: one of the wrong type does not lose the other.
	var body struct {
		Answer json.RawMessage `json:"answer"`
		Tokens json.RawMessage `json:"tokens_output"`
	}
	_ = json.Unmarshal(reply.Body, &body) // an object: do has seen to that
	var a Answer
	_ = json.Unmarshal(body.Answer, &a.Text)
	if a.Text = strings.TrimSpace(a.Text); a.Text == "" {
		a.Text = noAnswer
	}
	if n, err := strconv.ParseInt(string(body.Tokens), 10, 32); err == nil && n > 0 {
		a.Tokens = int(n)
	}
	return a, nil
}

func (c *Client) gateIsDown(say gateError, cause error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.down {
		c.down = true
		c.cfg.Log.Warn().AnErr("reason", cause).Msg(string(say))
	}
	return say
}

func (c *Client) gateIsUp() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.down {
		c.down = false
		c.cfg.Log.Info().Msg("zhen-agentd gates questions again")
	}
}
