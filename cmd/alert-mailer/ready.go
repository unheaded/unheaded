// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

// /ready says whether the mailer can do its work, and names what it cannot
// (S-MONITOR-MONITORS: until 2026-12-25 it answered a constant 200). The
// shared middleware asks it on a ticker and exports the answer as
// unheaded_service_ready{service="alert-mailer"}; the registry row
// west/ready/alert-mailer owes it.
//
// The answer is read from what the checks below last found. Nothing is asked
// when /ready is: a probe that hangs cannot hang the route, and a scrape
// cannot make the mailer open a connection.
//
//	tick       one tick has ended with the state written, and the last one
//	           ended under five tick intervals ago: a main loop that
//	           stopped is said
//	state      the last write of state.json held, and a file can be made in
//	           the state directory
//	beats      the last write of beats.json held (with BEAT_HOSTS)
//	certificate  the beats' listener's certificate is inside its dates
//	           (with BEAT_HOSTS)
//	policy     the policy on disk still loads: a restart would not fail on it
//	listeners  every listen address is bound (one the host does not hold
//	           yet is retried, and the mailer is not ready until it is)
//	relay      mode send: the relay's port took a connection and greeted
//	password   mode send with a login: the password file is there, not
//	           readable by others and not empty
//	send       mode send: the last mail handed to the relay was taken
//	answer     mode send: the relay has not taken two mails in a row and
//	           answered neither
//
// A check that has never run counts as failed: "not known" is not "ready".

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"unheaded/pkg/httputil"
)

const (
	readyTick      = "tick"
	readyState     = "state"
	readyBeats     = "beats"
	readyCert      = "certificate"
	readyPolicy    = "policy"
	readyListeners = "listeners"
	readyRelay     = "relay"
	readyPassword  = "password"
	readySend      = "send"
	readyAnswer    = "answer"
)

// readyChecks holds each check's last verdict. A nil *readyChecks takes
// verdicts and keeps none, for a Mailer built without one.
type readyChecks struct {
	mu sync.Mutex
	ok map[string]bool // every check that counts; false until it has held
}

// newReadyChecks starts every named check as failed, but those in pass,
// which hold until something says otherwise (a send that has not been tried
// has not failed).
func newReadyChecks(names []string, pass ...string) *readyChecks {
	r := &readyChecks{ok: map[string]bool{}}
	for _, n := range names {
		r.ok[n] = false
	}
	for _, n := range pass {
		r.ok[n] = true
	}
	return r
}

// set records a verdict for a check that counts; others are ignored.
func (r *readyChecks) set(name string, ok bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, counts := r.ok[name]; counts {
		r.ok[name] = ok
	}
}

// failed is the checks that do not hold, sorted.
func (r *readyChecks) failed() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for n, ok := range r.ok {
		if !ok {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// handler is GET /ready: 200, or 503 with the names of what does not hold.
func (r *readyChecks) handler() http.HandlerFunc {
	return httputil.ProbeMethods(func(w http.ResponseWriter, _ *http.Request) {
		failed := r.failed()
		if len(failed) == 0 {
			httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "ready", "service": "alert-mailer"})
			return
		}
		httputil.WriteJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "not ready", "service": "alert-mailer", "failed": failed})
	})
}

// readyNames is the checks that count for a configuration.
func readyNames(cfg *runConfig) (names, pass []string) {
	names = []string{readyTick, readyState, readyPolicy, readyListeners}
	if cfg.beat != nil {
		names, pass = append(names, readyBeats, readyCert), append(pass, readyBeats, readyCert)
	}
	if cfg.settings.Mode == "send" {
		names, pass = append(names, readyRelay, readySend, readyAnswer), append(pass, readySend, readyAnswer)
		if cfg.sender != nil && cfg.sender.user != "" {
			names = append(names, readyPassword)
		}
	}
	return names, pass
}

// prober renews the checks nothing else renews.
type prober struct {
	ready      *readyChecks
	stateDir   string
	policyPath string
	sender     *smtpSender // nil: no relay to ask
	relayWait  time.Duration
	dial       func(ctx context.Context, network, addr string) (net.Conn, error)

	now       func() time.Time
	lastTick  func() time.Time // when the mailer's last tick ended; zero: none yet
	tickStale time.Duration    // a last tick older than this fails the tick check
	certFrom  time.Time        // the beats' certificate's dates; zero: no beats
	certUntil time.Time
}

// local is the checks that touch this host only.
func (p *prober) local() {
	if err := writable(p.stateDir); err != nil {
		// Only a failure is said here: that the last write held is the
		// mailer's own word (save).
		p.ready.set(readyState, false)
	}
	_, err := loadSettings(p.policyPath)
	p.ready.set(readyPolicy, err == nil)
	// A tick that never ended is the mailer's own to say (Tick); here only
	// that the last one is old: the main loop stopped, on a disk that does
	// not answer or a mail that does not end.
	if p.lastTick != nil {
		if last := p.lastTick(); !last.IsZero() && p.now().Sub(last) > p.tickStale {
			p.ready.set(readyTick, false)
		}
	}
	if !p.certUntil.IsZero() {
		now := p.now()
		p.ready.set(readyCert, !now.After(p.certUntil) && !now.Before(p.certFrom))
	}
	if p.sender != nil && p.sender.user != "" {
		p.ready.set(readyPassword, checkSecretFile(p.sender.passFile, 1) == nil)
	}
}

// relay opens one connection to the relay, reads its greeting and says QUIT.
// It logs in nowhere and sends nothing. The whole exchange has one deadline.
func (p *prober) relay(ctx context.Context) {
	if p.sender == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, p.relayWait)
	defer cancel()
	ok := false
	if conn, err := p.dial(ctx, "tcp", p.sender.addr); err == nil {
		_ = conn.SetDeadline(time.Now().Add(p.relayWait))
		line, err := bufio.NewReaderSize(conn, 512).ReadString('\n')
		ok = err == nil && strings.HasPrefix(line, "220")
		_, _ = conn.Write([]byte("QUIT\r\n"))
		_ = conn.Close()
	}
	p.ready.set(readyRelay, ok)
}

// run does the local checks now and every interval, and asks the relay now
// and every relayEvery, until ctx ends. The relay is asked on a goroutine of
// its own turn: a relay that does not answer delays no local check.
func (p *prober) run(ctx context.Context, every, relayEvery time.Duration) {
	go func() {
		t := time.NewTicker(relayEvery)
		defer t.Stop()
		for {
			p.relay(ctx)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		p.local()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
