// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

// The mailer's listeners. The webhooks and the old heartbeat are plain HTTP:
// Alertmanager, the compose healthcheck and the heartbeat's sender speak
// http to them, and the process's UNHEADED_TLS_* variables are the Wotan
// client's (TestListenersDoNotReadTheTLSVariable). The beats' listener is
// TLS with a certificate of its own (beat.go).
//
// Every address is bound before anything is served, so an address in use,
// or one the unit may not bind, ends the start with its name. One case is
// waited for instead: an address the host does not hold yet. A host unit is
// started at boot before Docker has made the containers' gateway address,
// and the mailer must mail before the stack is up; that listener is tried
// again every ALERT_MAILER_BIND_RETRY while the others serve, and /ready is
// 503 until it is bound.

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync"
	"syscall"
	"time"

	"github.com/rs/zerolog/log"

	pqtls "unheaded/pkg/tls"
)

// endpoint is one address and what is served on it.
type endpoint struct {
	what  string // webhooks, heartbeat, beat
	addr  string
	srv   *http.Server
	tls   bool // served through pkg/tls with the server's own TLS config
	limit int  // at most this many connections at once; 0: no bound of its own
	// perSource: of those, at most this many from one address (0: no bound);
	// one more from it is closed unread and turnedAway is called.
	perSource  int
	turnedAway func()
}

// listeners binds and serves the endpoints.
type listeners struct {
	endpoints []*endpoint
	retry     time.Duration
	ready     *readyChecks
	fatal     func(what string, err error) // a listener that stopped serving

	mu      sync.Mutex
	bound   map[*endpoint]net.Listener
	pending int
}

// bind opens one endpoint's socket.
func (e *endpoint) bind() (net.Listener, error) {
	ln, err := net.Listen("tcp", e.addr)
	if err != nil {
		return nil, err
	}
	if e.limit > 0 {
		ln = newLimitListener(ln, e.limit, e.perSource, e.turnedAway)
	}
	return ln, nil
}

// serve runs one endpoint on its socket until the server is shut down.
func (l *listeners) serve(e *endpoint, ln net.Listener) {
	l.mu.Lock()
	l.bound[e] = ln
	l.mu.Unlock()
	go func() {
		// A plain endpoint is net/http's alone, and is told apart by its own
		// word, never by whether the server has a TLS config: net/http gives
		// a plain server one when it first serves (for HTTP/2), and a second
		// address of the same server would then be wrapped in TLS.
		var err error
		if e.tls {
			err = pqtls.Serve(e.srv, ln)
		} else {
			err = e.srv.Serve(ln)
		}
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			l.fatal(e.what, err)
		}
	}()
	log.Info().Str("listener", e.what).Str("addr", ln.Addr().String()).Bool("tls", e.tls).Msg("listening")
}

// start binds every endpoint and serves it. An address the host does not
// hold yet is tried again in the background until ctx ends; any other
// failure closes what was opened and is returned.
func (l *listeners) start(ctx context.Context) error {
	l.bound = map[*endpoint]net.Listener{}
	opened := map[*endpoint]net.Listener{}
	var later []*endpoint
	for _, e := range l.endpoints {
		ln, err := e.bind()
		switch {
		case err == nil:
			opened[e] = ln
		case errors.Is(err, syscall.EADDRNOTAVAIL):
			later = append(later, e)
		default:
			for _, o := range opened {
				_ = o.Close()
			}
			return err
		}
	}
	for e, ln := range opened {
		l.serve(e, ln)
	}
	l.mu.Lock()
	l.pending = len(later)
	l.mu.Unlock()
	l.ready.set(readyListeners, len(later) == 0)
	for _, e := range later {
		log.Warn().Str("listener", e.what).Str("addr", e.addr).Dur("retry", l.retry).Msg("the host does not hold this address yet: trying again, the other listeners serve")
		go l.bindLater(ctx, e)
	}
	return nil
}

// bindLater tries one endpoint again until it binds or ctx ends.
func (l *listeners) bindLater(ctx context.Context, e *endpoint) {
	t := time.NewTicker(l.retry)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		ln, err := e.bind()
		if errors.Is(err, syscall.EADDRNOTAVAIL) {
			continue
		}
		if err != nil {
			l.fatal(e.what, err)
			return
		}
		if ctx.Err() != nil {
			_ = ln.Close()
			return
		}
		l.serve(e, ln)
		l.mu.Lock()
		l.pending--
		done := l.pending == 0
		l.mu.Unlock()
		if done {
			l.ready.set(readyListeners, true)
		}
		return
	}
}

// addrs is where each bound endpoint listens, for tests and the start line.
func (l *listeners) addrs(what string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, e := range l.endpoints {
		if ln, ok := l.bound[e]; ok && e.what == what {
			out = append(out, ln.Addr().String())
		}
	}
	return out
}

// shutdown stops every server, waiting at most wait for requests in flight.
func (l *listeners) shutdown(wait time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	seen := map[*http.Server]bool{}
	for _, e := range l.endpoints {
		if !seen[e.srv] {
			seen[e.srv] = true
			_ = e.srv.Shutdown(ctx)
		}
	}
}
