// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package agentd calls zhen-agentd, the gate everything a person changes
// goes through. Each call is the logged-in person's: it carries their token
// (Caller.Authorize) and never a key of the app's own, which has none.
package agentd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

const (
	confirmPath = "/api/v1/agent/confirm"
	maxReply    = 1 << 20
)

var (
	// ErrUnreachable: the call was not sent, or the daemon did not answer it
	// in time.
	ErrUnreachable = errors.New("zhen-agentd unreachable")
	// ErrBadReply: it answered with something that is no answer: a redirect,
	// no JSON object, or more than 1 MiB.
	ErrBadReply = errors.New("zhen-agentd gave no usable answer")
)

// Caller is the person a call is made for (gate.Person).
type Caller interface {
	Authorize(req *http.Request) error
}

// Config is what a Client is built from.
type Config struct {
	BaseURL string
	// Transport is http.DefaultTransport when nil.
	Transport http.RoundTripper
	// ConfirmTimeout is a live runbook's: a confirmed call runs inside it.
	ConfirmTimeout time.Duration
}

// Client is safe for concurrent use.
type Client struct {
	cfg  Config
	http *http.Client
}

// New returns a client of the daemon at cfg.BaseURL.
func New(cfg Config) *Client {
	return &Client{cfg: cfg, http: &http.Client{
		Transport: cfg.Transport,
		// A person's token goes where it was sent and nowhere else.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Reply is the daemon's own status and body, a refusal included.
type Reply struct {
	Status int
	Body   json.RawMessage
}

// Confirm redeems a pending token as who. The daemon bound the token to the
// person whose call it held, and refuses anybody else.
func (c *Client) Confirm(ctx context.Context, who Caller, token string) (Reply, error) {
	return c.post(ctx, who, confirmPath, c.cfg.ConfirmTimeout, map[string]string{"token": token})
}

// post sends one call as who. It is not cancelled with ctx: the daemon does
// its work inside the request, and a closed tab must not stop it halfway.
func (c *Client) post(ctx context.Context, who Caller, path string, limit time.Duration, body any) (Reply, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return Reply{}, err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.BaseURL+path, bytes.NewReader(b))
	if err != nil {
		return Reply{}, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	if who == nil {
		return Reply{}, fmt.Errorf("%w: a call with nobody behind it is not sent", ErrUnreachable)
	}
	if err := who.Authorize(req); err != nil {
		return Reply{}, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return Reply{}, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return Reply{}, fmt.Errorf("%w: HTTP %d", ErrBadReply, resp.StatusCode)
	}
	got, err := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
	if err != nil {
		return Reply{}, fmt.Errorf("%w: HTTP %d: %w", ErrUnreachable, resp.StatusCode, err)
	}
	var object map[string]json.RawMessage
	if len(got) > maxReply || json.Unmarshal(got, &object) != nil || object == nil {
		return Reply{}, fmt.Errorf("%w: HTTP %d, %d bytes or more", ErrBadReply, resp.StatusCode, len(got))
	}
	return Reply{Status: resp.StatusCode, Body: got}, nil
}
