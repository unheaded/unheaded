// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package slots bounds how many large answers the app has in memory at once.
//
// A rendered sheet or a coloured body is up to 18 MB as JSON, several times
// that while it is made, and it stays until the client has read it. Twenty at
// once would take the app, and the chat with it, past its unit's memory.
package slots

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"

	"unheaded/pkg/httputil"
)

const (
	// patience is how long a request waits for a slot. The dearest sheet
	// takes 2 s to render.
	patience = 5 * time.Second
	// transfer is how long a client may take to send its body, and again to
	// read the answer: one that is slower is cut off, not waited for.
	transfer = 20 * time.Second
)

// Slots is a number of slots that several routes share.
type Slots struct {
	taken              chan struct{}
	patience, transfer time.Duration

	each   int // 0: no limit for one person
	person func(*http.Request) string
	mu     sync.Mutex
	own    map[string]int // a person's requests, those that wait among them
}

// New returns n slots.
func New(n int) *Slots {
	return &Slots{taken: make(chan struct{}, n), patience: patience, transfer: transfer}
}

// PerPerson bounds how many requests one person, as named by person, has
// running or waiting: one more is 429 at once.
func (s *Slots) PerPerson(each int, person func(*http.Request) string) *Slots {
	s.each, s.person, s.own = each, person, map[string]int{}
	return s
}

// enter counts a request as its person's, until leave.
func (s *Slots) enter(r *http.Request) (leave func(), ok bool) {
	if s.each == 0 {
		return func() {}, true
	}
	who := s.person(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.own[who] >= s.each {
		return nil, false
	}
	s.own[who]++
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.own[who]--; s.own[who] == 0 {
			delete(s.own, who)
		}
	}, true
}

// refuse is an answer to try again later.
func refuse(w http.ResponseWriter, status int, why string) {
	w.Header().Set("Retry-After", strconv.Itoa(int(patience/time.Second)))
	httputil.WriteJSON(w, status, map[string]string{"error": why})
}

// Hold is h with a slot held from before its first line until its answer is
// written. With none free in time the answer is 503.
func (s *Slots) Hold(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leave, ok := s.enter(r)
		if !ok {
			refuse(w, http.StatusTooManyRequests, "you have too many of these requests running already: wait for one to end, then send this again")
			return
		}
		defer leave()
		if !s.take(r.Context()) {
			refuse(w, http.StatusServiceUnavailable, "the app is busy with other large answers; try again in a few seconds")
			return
		}
		defer func() { <-s.taken }()
		conn := http.NewResponseController(w)
		// Not without a body: net/http is then already reading, to see the
		// client leave, and would take the deadline for that.
		if r.Body != nil && r.Body != http.NoBody {
			_ = conn.SetReadDeadline(time.Now().Add(s.transfer)) // no connection in a test's recorder
		}
		h.ServeHTTP(&answer{ResponseWriter: w, begin: sync.OnceFunc(func() {
			_ = conn.SetWriteDeadline(time.Now().Add(s.transfer)) // net/http sets the next request's itself
		})}, r)
	})
}

// take waits for a slot, and no longer than the client does.
func (s *Slots) take(ctx context.Context) bool {
	late := time.NewTimer(s.patience)
	defer late.Stop()
	select {
	case s.taken <- struct{}{}:
		return true
	case <-ctx.Done():
	case <-late.C:
	}
	return false
}

// answer starts the clock with the first byte.
type answer struct {
	http.ResponseWriter
	begin func()
}

func (a *answer) WriteHeader(status int) {
	a.begin()
	a.ResponseWriter.WriteHeader(status)
}

func (a *answer) Write(b []byte) (int, error) {
	a.begin()
	return a.ResponseWriter.Write(b)
}

// Unwrap is for http.ResponseController.
func (a *answer) Unwrap() http.ResponseWriter { return a.ResponseWriter }
