// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package agentd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"unheaded/cmd/zhen-app/internal/gate/gatetest"
)

func client(t *testing.T, h http.HandlerFunc, limit time.Duration) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return clientAt(t, srv.URL, limit, io.Discard)
}

// clientAt is a client of base whose every call may take limit.
func clientAt(t *testing.T, base string, limit time.Duration, log io.Writer) *Client {
	t.Helper()
	c, err := New(Config{BaseURL: base, Transport: &http.Transport{}, MaxCalls: 4, MaxCallsPerPerson: 2, Log: zerolog.New(log),
		Limits: Limits{Ask: limit, Runbook: limit, ModelSwitch: limit, Kanban: limit, Scheduler: limit, Probe: limit}})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestAClientNeedsATransport: the default one takes a proxy from the
// environment, and the person's token with it.
func TestAClientNeedsATransport(t *testing.T) {
	for name, cfg := range map[string]Config{
		"no transport": {MaxCalls: 1, MaxCallsPerPerson: 1},
		"no calls":     {Transport: &http.Transport{}, MaxCallsPerPerson: 1},
		"none each":    {Transport: &http.Transport{}, MaxCalls: 1},
	} {
		if _, err := New(cfg); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
}

func TestConfirmIsThePersonsCall(t *testing.T) {
	var got *http.Request
	var body []byte
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		got = r
		body, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"status":"denied","reason":"another person's"}`)
	}, time.Minute)
	reply, err := c.Confirm(t.Context(), gatetest.Operator(), "pend-1")
	if err != nil || reply.Status != http.StatusForbidden || string(reply.Body) != `{"status":"denied","reason":"another person's"}` {
		t.Fatalf("%d %s %v", reply.Status, reply.Body, err)
	}
	if got.Method != http.MethodPost || got.URL.Path != "/api/v1/agent/confirm" || got.Header.Get("Authorization") != "Bearer test-olga" ||
		got.Header.Get("Content-Type") != "application/json" || got.Header.Get("X-Api-Key") != "" || string(body) != `{"token":"pend-1"}` {
		t.Errorf("%s %s %v %s", got.Method, got.URL, got.Header, body)
	}
}

type refuses struct{}

func (refuses) Subject() string { return "nobody" }

func (refuses) Authorize(*http.Request) error { return errors.New("not this one") }

func TestACallWithNobodyBehindItIsNotSent(t *testing.T) {
	c := client(t, func(http.ResponseWriter, *http.Request) { t.Error("the daemon was called") }, time.Minute)
	for _, who := range []Caller{nil, refuses{}} {
		if _, err := c.Confirm(t.Context(), who, "pend-1"); !errors.Is(err, ErrUnreachable) {
			t.Errorf("%v: %v", who, err)
		}
	}
}

func TestAReplyThatIsNoAnswer(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"a redirect": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
		},
		"no JSON": func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "<html>") },
		"nothing": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) },
		"a redirect with a body": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(http.StatusFound)
			_, _ = io.WriteString(w, `{"status":"ok"}`)
		},
		"null": func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "null") },
		// Cut at the cap, this one would still parse.
		"over the cap with blanks": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"status":"ok"}`+strings.Repeat(" ", maxReply))
		},
		"no JSON object": func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `["ok"]`) },
		"two objects":    func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{} {}`) },
		"a status no answer has": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(999)
			_, _ = io.WriteString(w, `{"status":"ok"}`)
		},
		"over the cap": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"x":"`+strings.Repeat("a", maxReply)+`"}`)
		},
	} {
		seen := 0
		c := client(t, func(w http.ResponseWriter, r *http.Request) {
			if seen++; seen > 3 { // a redirect followed ends here
				_, _ = io.WriteString(w, `{}`)
				return
			}
			h(w, r)
		}, time.Minute)
		if reply, err := c.Confirm(t.Context(), gatetest.Operator(), "t"); !errors.Is(err, ErrBadReply) {
			t.Errorf("%s: %d %.40s %v", name, reply.Status, reply.Body, err)
		}
		if seen != 1 {
			t.Errorf("%s: %d calls; a redirect is not followed", name, seen)
		}
	}
	// Just under the cap is an answer.
	c := client(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"x":"`+strings.Repeat("a", maxReply-8)+`"}`)
	}, time.Minute)
	if _, err := c.Confirm(t.Context(), gatetest.Operator(), "t"); err != nil {
		t.Errorf("a reply of the cap's size: %v", err)
	}
}

func TestADaemonThatDoesNotAnswer(t *testing.T) {
	hold := make(chan struct{})
	c := client(t, func(http.ResponseWriter, *http.Request) { <-hold }, 100*time.Millisecond)
	t.Cleanup(func() { close(hold) }) // before the server's own Close
	ended := make(chan error, 1)
	go func() {
		_, err := c.Confirm(context.Background(), gatetest.Operator(), "t")
		ended <- err
	}()
	select {
	case err := <-ended:
		if !errors.Is(err, ErrUnreachable) {
			t.Errorf("a daemon that does not answer: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Error("a call past its limit is still waiting")
	}
	gone := clientAt(t, "http://127.0.0.1:1/canary-path", time.Second, io.Discard)
	if _, err := gone.Confirm(t.Context(), gatetest.Operator(), "canary-88"); !errors.Is(err, ErrUnreachable) || strings.Contains(err.Error(), "canary") {
		t.Errorf("nothing listens: %v", err)
	}
}

// TestAReplyIsNotReadPastItsCap counts what the daemon got to send: refusing
// a long reply after reading all of it would hold all of it.
func TestAReplyIsNotReadPastItsCap(t *testing.T) {
	const slack = 8 << 20 // what the sockets between the two may hold
	sent := make(chan int, 1)
	c := client(t, func(w http.ResponseWriter, _ *http.Request) {
		chunk, n := bytes.Repeat([]byte(" "), 64<<10), 0
		for ; n < maxReply+4*slack; n += len(chunk) {
			if _, err := w.Write(chunk); err != nil {
				break
			}
		}
		sent <- n
	}, time.Minute)
	if _, err := c.Confirm(t.Context(), gatetest.Operator(), "t"); !errors.Is(err, ErrBadReply) {
		t.Errorf("a reply without end: %v", err)
	}
	if n := <-sent; n > maxReply+slack {
		t.Errorf("the daemon got to send %d bytes", n)
	}
}

// TestAConfirmedCallIsNotEndedByAClosedTab: the daemon runs what was
// confirmed inside this request, so ending it would stop a runbook halfway.
func TestAConfirmedCallIsNotEndedByAClosedTab(t *testing.T) {
	entered, left := make(chan struct{}), make(chan struct{})
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(entered)
		<-left
		select {
		case <-r.Context().Done():
			t.Error("the daemon's request was cancelled")
		case <-time.After(200 * time.Millisecond):
		}
		_, _ = io.WriteString(w, `{"status":"ok"}`)
	}, time.Minute)
	ctx, leave := context.WithCancel(t.Context())
	go func() { <-entered; leave(); close(left) }()
	if reply, err := c.Confirm(ctx, gatetest.Operator(), "t"); err != nil || reply.Status != http.StatusOK {
		t.Errorf("%d, %v", reply.Status, err)
	}
}
