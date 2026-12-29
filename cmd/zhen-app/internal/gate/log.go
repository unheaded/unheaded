// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package gate

import (
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/rs/zerolog"

	"unheaded/cmd/zhen-app/internal/listen"
	"unheaded/pkg/httputil"
)

// strangerLines is how many requests from nobody are logged a minute: anyone
// who reaches the front can send them.
const strangerLines = 60

// logs writes one line a request: who, from where, which route, what came of
// it, how much and how long. It holds nothing a person or a browser wrote but
// the login name (gate G14): the route is the table's, not the path that was
// asked for, and no header and no query is in it.
type logs struct{ known, strangers zerolog.Logger }

func newLogs(log zerolog.Logger) logs {
	return logs{known: log, strangers: log.Sample(&zerolog.BurstSampler{Burst: strangerLines, Period: time.Minute})}
}

// entry is what the gate learns of a request while it judges it.
type entry struct {
	route   string // "" for one that is not in the table
	open    bool
	subject string // "" for nobody
}

type entryKey struct{}

func entryOf(r *http.Request) *entry {
	if e, ok := r.Context().Value(entryKey{}).(*entry); ok {
		return e
	}
	return &entry{}
}

// follow runs next and logs what it did.
func (l logs) follow(w http.ResponseWriter, r *http.Request, next func(http.ResponseWriter, *http.Request)) {
	began, e, a, ended := time.Now(), &entry{}, &answer{ResponseWriter: w}, false
	r = r.WithContext(context.WithValue(r.Context(), entryKey{}, e))
	defer func() {
		// Nothing was written: the browser left, or the handler broke.
		cut := a.status == 0 && (!ended || r.Context().Err() != nil)
		if a.status == 0 && !cut {
			a.status = http.StatusOK // as net/http sends it
		}
		if e.open && !cut && a.status < http.StatusBadRequest {
			return // the page's files, and a probe every few seconds
		}
		to := l.known
		if e.subject == "" {
			to = l.strangers
		}
		came := httputil.Answer(a.status)
		line := to.WithLevel(came.Level()).Str("method", method(r.Method)).Str("route", e.route).EmbedObject(came).
			Str("client", listen.From(r.Context()).Client).
			Int64("bytes_in", max(r.ContentLength, 0)).Int64("bytes_out", a.bytes).Dur("ms", time.Since(began))
		if e.subject != "" {
			line = line.Str("subject", e.subject)
		}
		if cut {
			line = line.Bool("cut_off", true)
		}
		line.Msg("request")
	}()
	next(a, r)
	ended = true
}

// method is a method for the log: a client may send any word as one.
func method(m string) string {
	if slices.Contains([]string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions}, m) {
		return m
	}
	return "other"
}

// answer counts what is written.
type answer struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (a *answer) WriteHeader(status int) {
	if a.status == 0 {
		a.status = status
	}
	a.ResponseWriter.WriteHeader(status)
}

func (a *answer) Write(b []byte) (int, error) {
	if a.status == 0 {
		a.status = http.StatusOK
	}
	n, err := a.ResponseWriter.Write(b)
	a.bytes += int64(n)
	return n, err
}

// Unwrap is for http.ResponseController.
func (a *answer) Unwrap() http.ResponseWriter { return a.ResponseWriter }
