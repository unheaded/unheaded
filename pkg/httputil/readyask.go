// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package httputil

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"
)

// ReadyAsk is one question a /ready puts to something outside the program: a
// database, a journal on disk. A /ready is open to anyone and is asked every
// few seconds, so the question
//
//   - ends within a time (EnvReadyAskTimeout) whatever is asked: a dependency
//     that hangs costs the caller that long and never the /ready itself;
//   - is asked once for every caller of the next few seconds (EnvReadyAskKeep);
//   - is not put again on top of one that has not come back, so a hang holds
//     one goroutine and not one for every probe.
//
// What stands in the answer is only yes or no: the error's text goes to the
// log, once when the answer changes, and never to the caller.
type ReadyAsk struct {
	service, what string
	ask           func(context.Context) error
	timeout, keep time.Duration
	now           func() time.Time

	waiting atomic.Bool // a question that outlived its time is still out

	mu    sync.Mutex // held while one caller asks; the next ones read its answer
	asked bool
	at    time.Time
	err   error
}

const (
	// EnvReadyAskTimeout is how long a /ready waits for what it asks: a
	// duration from readyAskMin to readyAskTimeoutMax. Keep it under
	// READY_CHECK_TIMEOUT, or the gauge gives up first.
	EnvReadyAskTimeout = "READY_ASK_TIMEOUT"
	// EnvReadyAskKeep is how long an answer is kept before it is asked for
	// again: a duration up to readyAskKeepMax; 0s keeps none.
	EnvReadyAskKeep = "READY_ASK_KEEP"

	defaultReadyAskTimeout = time.Second
	defaultReadyAskKeep    = 5 * time.Second
	readyAskMin            = 100 * time.Millisecond
	readyAskTimeoutMax     = 10 * time.Second
	readyAskKeepMax        = time.Minute
)

var (
	errReadyAskOut   = errors.New("an earlier question has not come back")
	errReadyAskPanic = errors.New("the question panicked")
)

func readyAskSettings() (timeout, keep time.Duration, err error) {
	timeout, keep = defaultReadyAskTimeout, defaultReadyAskKeep
	for _, s := range []struct {
		env      string
		d        *time.Duration
		min, max time.Duration
	}{
		{EnvReadyAskTimeout, &timeout, readyAskMin, readyAskTimeoutMax},
		{EnvReadyAskKeep, &keep, 0, readyAskKeepMax},
	} {
		v := strings.TrimSpace(os.Getenv(s.env))
		if v == "" {
			continue
		}
		d, perr := time.ParseDuration(v)
		if perr != nil || d < s.min || d > s.max {
			return 0, 0, fmt.Errorf("%s=%q: want a duration from %s to %s", s.env, v, short(s.min), short(s.max))
		}
		*s.d = d
	}
	return timeout, keep, nil
}

// NewReadyAsk makes the question what of service, with the times of the
// environment. A time that cannot be used is an error, never the default.
func NewReadyAsk(service, what string, ask func(context.Context) error) (*ReadyAsk, error) {
	if ask == nil {
		return nil, fmt.Errorf("readiness of %s: nothing to ask about %s", service, what)
	}
	timeout, keep, err := readyAskSettings()
	if err != nil {
		return nil, err
	}
	return &ReadyAsk{service: service, what: what, ask: ask, timeout: timeout, keep: keep, now: time.Now}, nil
}

// Err is nil when the last answer, at most READY_ASK_KEEP old, was yes. It
// returns within READY_ASK_TIMEOUT of the moment it asks.
func (a *ReadyAsk) Err() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.asked && a.now().Sub(a.at) < a.keep {
		return a.err
	}
	err := a.once()
	if (err == nil) != (a.err == nil) || !a.asked && err != nil {
		e := log.Info()
		if err != nil {
			e = log.Warn().Err(err)
		}
		e.Str("service", a.service).Str("event", "readiness").Str("asked", a.what).Bool("ok", err == nil).Msg("readiness: an answer changed")
	}
	a.asked, a.at, a.err = true, a.now(), err
	return err
}

// once puts the question, not with a caller's context: one that hangs up
// would leave a false no for the next.
func (a *ReadyAsk) once() error {
	if !a.waiting.CompareAndSwap(false, true) {
		return errReadyAskOut
	}
	ctx, cancel := context.WithTimeout(context.Background(), a.timeout)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		err := errReadyAskPanic
		defer func() {
			_ = recover() // in a goroutine of ours it would end the program
			a.waiting.Store(false)
			done <- err
		}()
		err = a.ask(ctx)
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}
