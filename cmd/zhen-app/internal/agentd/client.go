// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package agentd calls zhen-agentd, the gate every question and everything a
// person changes goes through. Each call is the logged-in person's: it
// carries their token (Caller.Authorize) and never a key of the app's own,
// which has none.
package agentd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"
	"golang.org/x/time/rate"

	"unheaded/cmd/zhen-app/internal/outbound"
)

const (
	confirmPath = "/api/v1/agent/confirm"
	modelsPath  = "/api/v1/models"
	maxReply    = 1 << 20
	// stopAgain is how long a stop that the daemon's rate limit refused waits
	// before it is sent again.
	stopAgain = 200 * time.Millisecond
	// stopWithin is how long it is sent again before the person hears that it
	// failed: they are waiting, and zhen-cli can stop the scheduler too.
	stopWithin = 5 * time.Second
)

var (
	// ErrUnreachable: the call was not sent, or the daemon did not answer it
	// in time.
	ErrUnreachable = errors.New("zhen-agentd unreachable")
	// ErrBadReply: it answered with something that is no answer: a redirect,
	// a status no answer has, no JSON object, or more than 1 MiB.
	ErrBadReply = errors.New("zhen-agentd gave no usable answer")
	// ErrPersonFull: the person has as many calls running as one may have.
	ErrPersonFull = errors.New("you have too many calls running in zhen-agentd already: wait for one to end, then send this again")
	// ErrFull: the app has as many calls running as it may have.
	ErrFull = errors.New("too many calls are running in zhen-agentd: try again in a moment")

	errNobody = fmt.Errorf("%w: a call with nobody behind it is not sent", ErrUnreachable)
)

// Refusal is what the browser is told of an error of this package: a status
// and a fixed sentence. The reason is for the log.
func Refusal(err error) (status int, sentence string) {
	var gate gateError
	switch {
	case errors.As(err, &gate):
		return http.StatusServiceUnavailable, gate.Error()
	case errors.Is(err, ErrPersonFull):
		return http.StatusTooManyRequests, ErrPersonFull.Error()
	case errors.Is(err, ErrFull):
		return http.StatusServiceUnavailable, ErrFull.Error()
	case errors.Is(err, ErrBadReply):
		return http.StatusBadGateway, ErrBadReply.Error()
	}
	return http.StatusServiceUnavailable, ErrUnreachable.Error()
}

// Caller is the person a call is made for (gate.Person).
type Caller interface {
	Subject() string
	Authorize(req *http.Request) error
}

// Limits is the longest each kind of call may take.
type Limits struct {
	// Ask is a question's.
	Ask time.Duration
	// Runbook is a live runbook's, and so a confirmed call's: what was held
	// runs inside the redeem.
	Runbook                        time.Duration
	ModelSwitch, Kanban, Scheduler time.Duration
	// Probe is a read's.
	Probe time.Duration
}

// Config is what a Client is built from.
type Config struct {
	BaseURL string
	// Transport must be given: http.DefaultTransport uses whatever proxy the
	// environment names and does not know the deployment's CA.
	Transport http.RoundTripper
	Limits    Limits
	// MaxCalls is how many calls may run at once, MaxCallsPerPerson how many
	// of them for one person.
	MaxCalls, MaxCallsPerPerson int
	// CallsPerSecond is how many calls are sent a second, and twice as many at
	// once after a pause; the others wait their turn. 0 is no limit. The daemon
	// has a limit for each address and the app is one address: under it, there
	// is always room left for the emergency stop, which waits for nothing.
	CallsPerSecond int
	Log            zerolog.Logger
}

// Client is safe for concurrent use.
type Client struct {
	cfg  Config
	http *http.Client
	// work is what a person starts, reads what they look at while that hangs,
	// and stops the emergency stop, which must get through whatever hangs.
	work, reads, stops *room
	pace               *rate.Limiter

	unavailable atomic.Uint64 // questions that could not be gated

	mu   sync.Mutex
	down bool // the last question could not be gated, and the log says so
}

// New returns a client of the daemon at cfg.BaseURL.
func New(cfg Config) (*Client, error) {
	if cfg.Transport == nil {
		return nil, errors.New("agentd: no transport")
	}
	if cfg.MaxCalls < 1 || cfg.MaxCallsPerPerson < 1 {
		return nil, errors.New("agentd: the most calls at once must be at least 1")
	}
	pace := rate.NewLimiter(rate.Inf, 0)
	if n := cfg.CallsPerSecond; n > 0 {
		pace = rate.NewLimiter(rate.Limit(n), 2*n)
	}
	return &Client{
		cfg:  cfg,
		pace: pace,
		// A person's token goes where it was sent and nowhere else.
		http:  &http.Client{Transport: cfg.Transport, CheckRedirect: outbound.NoRedirect},
		work:  newRoom(cfg.MaxCalls, cfg.MaxCallsPerPerson),
		reads: newRoom(cfg.MaxCalls, cfg.MaxCallsPerPerson),
		stops: newRoom(cfg.MaxCalls, cfg.MaxCallsPerPerson),
	}, nil
}

// Running names the calls that are running now, oldest first: what a stopping
// app cuts.
func (c *Client) Running() []string {
	return slices.Concat(c.work.list(), c.reads.list(), c.stops.list())
}

// Unavailable is how many questions had no answer because the daemon was away,
// refused or failed (ErrGate), since the start.
func (c *Client) Unavailable() uint64 { return c.unavailable.Load() }

// Reply is the daemon's own status and body, a refusal included.
type Reply struct {
	Status int
	Body   json.RawMessage
}

// Confirm redeems a pending token as who. The daemon bound the token to the
// person whose call it held, and refuses anybody else.
func (c *Client) Confirm(ctx context.Context, who Caller, token string) (Reply, error) {
	return c.do(ctx, who, call{name: "confirm", path: confirmPath, limit: c.cfg.Limits.Runbook, body: map[string]string{"token": token}, finish: true})
}

// Models is the daemon's list of models: which are allowed and which is
// loaded.
func (c *Client) Models(ctx context.Context, who Caller) (Reply, error) {
	return c.do(ctx, who, call{name: "models", path: modelsPath, limit: c.cfg.Limits.Probe, read: true})
}

// call is one request to the daemon.
type call struct {
	name  string // for Running
	path  string
	limit time.Duration
	body  any
	// read is a GET.
	read bool
	// urgent is the emergency stop: it has places of its own, does not wait its
	// turn, and is sent again, for a while (stopWithin), when the daemon's rate
	// limit refuses it.
	urgent bool
	// finish: the call changes something, and the daemon does its work inside
	// the request, so a closed tab must neither stop it halfway nor keep it from
	// being sent. A stopping app
	// waits for it (ZHEN_STOP_GRACE) and then does cut it.
	finish bool
}

// do sends one call as who.
func (c *Client) do(ctx context.Context, who Caller, q call) (Reply, error) {
	if who == nil {
		return Reply{}, errNobody
	}
	places := c.work
	switch {
	case q.urgent:
		places = c.stops
	case q.read:
		places = c.reads
	}
	leave, err := places.enter(who.Subject(), q.name)
	if err != nil {
		return Reply{}, err
	}
	defer leave()
	return c.send(ctx, who, q)
}

// send is do for a caller that has a place. The person is asked for their
// token once, before anything waits: the front names them only while their
// request lasts, and a stop that is sent again, or a change that waits its
// turn, outlives a closed tab.
func (c *Client) send(ctx context.Context, who Caller, q call) (Reply, error) {
	token, err := c.token(ctx, who, q)
	if err != nil {
		return Reply{}, err
	}
	if q.finish {
		ctx = context.WithoutCancel(ctx)
	}
	ctx, cancel := context.WithTimeout(ctx, q.limit)
	defer cancel()
	for began := time.Now(); q.urgent; {
		reply, err := c.once(ctx, token, q)
		if reply.Status != http.StatusTooManyRequests || time.Since(began) >= stopWithin {
			return reply, err
		}
		select {
		case <-ctx.Done():
			return reply, err
		case <-time.After(stopAgain):
		}
	}
	if err := c.pace.Wait(ctx); err != nil {
		return Reply{}, ErrFull // its turn does not come inside its limit
	}
	return c.once(ctx, token, q)
}

// token is the headers that make a call to q's path who's.
func (c *Client) token(ctx context.Context, who Caller, q call) (http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.BaseURL+q.path, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnreachable, outbound.Reason(err))
	}
	if err := who.Authorize(req); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	return req.Header, nil
}

// once is one request.
func (c *Client) once(ctx context.Context, token http.Header, q call) (Reply, error) {
	method, body := http.MethodGet, io.Reader(http.NoBody)
	if !q.read {
		b, err := encode(q.body)
		if err != nil {
			return Reply{}, err
		}
		method, body = http.MethodPost, bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.cfg.BaseURL+q.path, body)
	if err != nil {
		return Reply{}, fmt.Errorf("%w: %w", ErrUnreachable, outbound.Reason(err))
	}
	maps.Copy(req.Header, token)
	if !q.read {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return Reply{}, fmt.Errorf("%w: %w", ErrUnreachable, outbound.Reason(err))
	}
	defer func() { _ = resp.Body.Close() }()
	if s := resp.StatusCode; s < 200 || s > 599 || s >= 300 && s < 400 {
		return Reply{Status: s}, fmt.Errorf("%w: HTTP %d", ErrBadReply, s)
	}
	got, err := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
	if err != nil {
		return Reply{Status: resp.StatusCode}, fmt.Errorf("%w: HTTP %d: %w", ErrUnreachable, resp.StatusCode, outbound.Reason(err))
	}
	var object map[string]json.RawMessage
	if len(got) > maxReply || json.Unmarshal(got, &object) != nil || object == nil {
		return Reply{Status: resp.StatusCode}, fmt.Errorf("%w: HTTP %d, %d bytes or more", ErrBadReply, resp.StatusCode, len(got))
	}
	return Reply{Status: resp.StatusCode, Body: got}, nil
}

// encode is v as JSON with <, > and & as they are: the daemon reads JSON, not
// a page, and \u003c is six bytes of its cap where < is one.
func encode(v any) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}
