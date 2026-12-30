// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package httputil

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	"github.com/rs/zerolog/log"

	"unheaded/pkg/metrics"
)

// Readiness as a gauge (ADR-116, S-MONITOR-MONITORS D10). A program's /ready
// was asked by nobody: health checks and the SLOs read /health and up, and
// west's dashboard answered 503 for eight and a half hours on 2026-12-22
// with its container healthy and its target up. Every service now says of
// itself, on the scrape that already exists:
//
//	unheaded_service_ready{service}                          1 ready, 0 not
//	unheaded_service_ready_checked_timestamp_seconds{service} when that was asked
//
// The value is what the program's own GET /ready answers, asked in process
// on a ticker. A scrape reads the last verdict and never waits for one. While
// nothing is known (no /ready route, no check yet, a ticker that stopped)
// both series are absent: absent is for the rule's absent twin to say, and a
// number in its place would be believed.
//
// The time is when the verdict was made, so a reader outside the process can
// tell a gauge that is still checked from one that has stopped being checked:
// the registry row west/series/readiness-checked owes it to be under five
// minutes old (config/monitoring/expectations.yaml).
const (
	// EnvReadyCheckInterval is how often a program asks its own /ready: a
	// duration from readyCheckMin to ReadyCheckIntervalMax. Anything else is
	// refused at start.
	EnvReadyCheckInterval = "READY_CHECK_INTERVAL"
	// EnvReadyCheckTimeout is how long one answer may take before the
	// program counts as not ready: from readyCheckMin to ReadyCheckTimeoutMax.
	EnvReadyCheckTimeout = "READY_CHECK_TIMEOUT"

	// readyCheckMin is the floor of both: a check more often than once a
	// second is load, not knowledge, and a /ready that asks a dependency
	// needs that long.
	readyCheckMin = time.Second
	// ReadyCheckIntervalMax and ReadyCheckTimeoutMax are the ceilings. With
	// both at their ceiling a healthy service's verdict is at most three
	// minutes old, under the five its rule allows (defaults.ready_max_silence
	// in the registry, and the row that reads the checked-at time). Above
	// them the gauge would hold a 1 for hours after /ready turned, and say
	// so to no one: READY_CHECK_INTERVAL=6h is a slip for 6s.
	ReadyCheckIntervalMax = 2 * time.Minute
	ReadyCheckTimeoutMax  = time.Minute

	// DefaultReadyCheckInterval is the scrape interval of Prometheus here.
	DefaultReadyCheckInterval = 15 * time.Second
	// DefaultReadyCheckTimeout is over the two-second limits the services
	// give their own dependency checks, and under the interval.
	DefaultReadyCheckTimeout = 5 * time.Second
)

// ReadyProbe answers whether a program can do its work. known false means
// the probe has nothing to say (a mux with no /ready route), and then no
// series is exported. It must return when ctx ends.
type ReadyProbe func(ctx context.Context) (ready, known bool)

// Readiness holds one service's last verdict and the ticker that renews it.
type Readiness struct {
	service  string
	interval time.Duration
	timeout  time.Duration
	now      func() time.Time

	mu    sync.Mutex
	known bool
	ready bool
	at    time.Time
	why   string

	// waiting: a probe call that outlived its timeout has not come back.
	waiting atomic.Bool
	rounds  atomic.Int64

	// For Instrument (watch): the mux that served a request last, and the
	// life of the check, which starts with a request and ends when the
	// server that answered it is shut down.
	mux     atomic.Pointer[http.ServeMux]
	running atomic.Bool
	lastSrv atomic.Pointer[http.Server]
	life    sync.Mutex
	stop    context.CancelFunc                 // not nil while a check runs
	over    chan struct{}                      // closed when that check has ended
	servers map[weak.Pointer[http.Server]]bool // seen; true once shut down
}

// readyCheckSettings reads the two settings. One that is set and is not a
// duration inside its bounds is an error that names it and its value, never
// a fallback to the default: a check that silently runs at another pace than
// the one asked for is a setting nobody can trust.
func readyCheckSettings() (interval, timeout time.Duration, err error) {
	interval, timeout = DefaultReadyCheckInterval, DefaultReadyCheckTimeout
	for _, s := range []struct {
		env  string
		d    *time.Duration
		max  time.Duration
		like string
	}{
		{EnvReadyCheckInterval, &interval, ReadyCheckIntervalMax, "15s"},
		{EnvReadyCheckTimeout, &timeout, ReadyCheckTimeoutMax, "5s"},
	} {
		v := strings.TrimSpace(os.Getenv(s.env))
		if v == "" {
			continue
		}
		d, perr := time.ParseDuration(v)
		if perr != nil || d < readyCheckMin || d > s.max {
			return 0, 0, fmt.Errorf("%s=%q: want a duration from %s to %s, such as %s",
				s.env, v, short(readyCheckMin), short(s.max), s.like)
		}
		*s.d = d
	}
	return interval, timeout, nil
}

// short is a duration without its zero parts: 2m, not 2m0s.
func short(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// refuseStart is how a service that cannot be given its readiness check
// stops: one line on stderr with the service, the setting and its value, and
// status 1. Never a panic (a goroutine dump, status 2) and never a default.
// A test puts a recorder in its place.
var refuseStart = func(service string, err error) {
	fmt.Fprintf(os.Stderr, "%s: %v; refusing to start\n", service, err)
	os.Exit(1)
}

// RequireReadySettings refuses the start when READY_CHECK_INTERVAL or
// READY_CHECK_TIMEOUT cannot be used, or a setting that says which proxies to
// believe (ProxiesFromEnv). NewServiceMetrics does the same when
// the handler is built, which in every service is before it listens; a
// program that opens a store or a bus before that calls this first, so that
// it stops with nothing open.
func RequireReadySettings(service string) {
	_, _, err := readyCheckSettings()
	if err == nil {
		_, err = ProxiesFromEnv()
	}
	if err != nil {
		refuseStart(service, err)
	}
}

// NewReadiness registers the two readiness series of service with reg (nil:
// the default registry), with the interval and timeout of the environment.
// Nothing is checked until Run.
func NewReadiness(service string, reg *metrics.Registry) (*Readiness, error) {
	interval, timeout, err := readyCheckSettings()
	if err != nil {
		return nil, err
	}
	return newReadiness(service, reg, interval, timeout)
}

func newReadiness(service string, reg *metrics.Registry, interval, timeout time.Duration) (*Readiness, error) {
	if service == "" {
		return nil, errors.New("readiness: a service needs a name, it is the series' label")
	}
	if interval <= 0 || timeout <= 0 {
		return nil, fmt.Errorf("readiness of %s: interval %s and timeout %s must be above zero", service, interval, timeout)
	}
	if reg == nil {
		reg = metrics.DefaultRegistry
	}
	r := &Readiness{service: service, interval: interval, timeout: timeout, now: time.Now}
	labels := metrics.Labels{"service": service}
	for _, c := range []metrics.Collector{
		metrics.NewOptionalGauge("unheaded_service_ready",
			"1 while the service's own GET /ready answers 200, 0 while it does not; absent while nothing is known", labels, r.value),
		metrics.NewOptionalGauge("unheaded_service_ready_checked_timestamp_seconds",
			"Unix time of the readiness verdict", labels, r.checkedAt),
	} {
		if err := reg.Register(c); err != nil {
			return nil, fmt.Errorf("readiness of %s: %w", service, err)
		}
	}
	return r, nil
}

// WatchReady is the readiness gauge for a program outside the shared
// middleware: it registers the series of service with reg (nil: the default
// registry) and asks probe now and at every interval until ctx ends. Call it
// when the program can be asked. MuxReady(mux) is the probe of a program
// that has a /ready route.
func WatchReady(ctx context.Context, service string, reg *metrics.Registry, probe ReadyProbe) error {
	if probe == nil {
		return fmt.Errorf("readiness of %s: no probe", service)
	}
	r, err := NewReadiness(service, reg)
	if err != nil {
		return err
	}
	go r.Run(ctx, probe)
	return nil
}

// Run asks probe now and at every interval until ctx ends, and then takes
// the verdict away: a gauge nobody renews must not stand.
func (r *Readiness) Run(ctx context.Context, probe ReadyProbe) {
	defer r.set(false, false, "stopped")
	t := time.NewTicker(r.interval)
	defer t.Stop()
	for ctx.Err() == nil {
		r.round(ctx, probe)
		select {
		case <-ctx.Done():
		case <-t.C:
		}
	}
}

// round is one check. It returns within the timeout whatever probe does.
func (r *Readiness) round(ctx context.Context, probe ReadyProbe) {
	defer r.rounds.Add(1)
	if r.waiting.Load() {
		// The call that hung is still out. It has not answered, so the
		// program is not ready; a second call on top of it would be one
		// goroutine a round for as long as the hang lasts.
		r.set(false, true, "an earlier check has not come back")
		return
	}
	type verdict struct {
		ready, known bool
		why          string
	}
	cctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	done := make(chan verdict, 1)
	r.waiting.Store(true)
	go func() {
		v := verdict{false, true, "the check panicked"}
		defer func() {
			// On a connection net/http recovers a handler's panic; here it
			// would end the program.
			_ = recover()
			r.waiting.Store(false)
			done <- v
		}()
		ready, known := probe(cctx)
		v = verdict{ready, known, "the check answered"}
	}()
	select {
	case v := <-done:
		r.set(v.ready, v.known, v.why)
	case <-cctx.Done():
		if ctx.Err() == nil {
			r.set(false, true, "no answer within "+r.timeout.String())
		}
	}
}

// set records a verdict, and logs it when it differs from the last one.
func (r *Readiness) set(ready, known bool, why string) {
	r.mu.Lock()
	changed := known && (!r.known || r.ready != ready || (!ready && r.why != why))
	r.ready, r.known, r.at, r.why = ready, known, r.now(), why
	r.mu.Unlock()
	if !changed {
		return
	}
	e := log.Info()
	if !ready {
		e = log.Warn()
	}
	e.Str("service", r.service).Str("event", "readiness").Bool("ready", ready).Str("why", why).Msg("readiness changed")
}

// fresh reports whether the last verdict may still be given. One older than
// two rounds is not: the ticker has stopped or is stuck, and what it last
// said is no longer known to be so. Caller holds mu.
func (r *Readiness) fresh() bool {
	return r.known && r.now().Sub(r.at) <= 2*(r.interval+r.timeout)
}

// value is the gauge: 1, 0, or nothing.
func (r *Readiness) value() (float64, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.fresh() {
		return 0, false
	}
	if r.ready {
		return 1, true
	}
	return 0, true
}

// checkedAt is when the verdict was made, while there is one.
func (r *Readiness) checkedAt() (float64, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.fresh() {
		return 0, false
	}
	return float64(r.at.Unix()), true
}

// MuxReady is the probe that asks mux's own GET /ready, in process: no
// socket, no TLS, no token, none of the middleware around the mux, so the
// request is in no counter and no access log. Only a route registered as
// "/ready" or "GET /ready" is asked: a catch-all would answer 200 for a
// program that has no readiness to report, and a route of another method
// may change something. Ready is status 200 and nothing else.
func MuxReady(mux *http.ServeMux) ReadyProbe {
	return func(ctx context.Context) (ready, known bool) { return askReady(ctx, mux) }
}

func askReady(ctx context.Context, mux *http.ServeMux) (ready, known bool) {
	if mux == nil {
		return false, false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "/ready", nil)
	if err != nil {
		return false, false
	}
	req.RequestURI = "/ready"
	req.RemoteAddr = "127.0.0.1:0"
	req.Header.Set("User-Agent", "unheaded-ready-check")
	if _, pattern := mux.Handler(req); pattern != "/ready" && pattern != "GET /ready" {
		return false, false
	}
	w := &readyWriter{header: http.Header{}, status: http.StatusOK}
	mux.ServeHTTP(w, req)
	return w.status == http.StatusOK, true
}

// readyWriter keeps the status of an answer and drops the rest.
type readyWriter struct {
	header http.Header
	status int
	wrote  bool
}

func (w *readyWriter) Header() http.Header { return w.header }

func (w *readyWriter) WriteHeader(code int) {
	if !w.wrote {
		w.status, w.wrote = code, true
	}
}

func (w *readyWriter) Write(b []byte) (int, error) {
	w.wrote = true
	return len(b), nil
}

// watch is Instrument's part, called with every request served: note the mux
// that serves, start the check if none runs, and tie its end to the server
// that answered.
//
// The check starts with a request and not before: main may still be building
// what the /ready handler reads, and a request on a connection proves it is
// done. Its first round comes one interval later, so a process that serves
// for less than that (nearly every test) is never asked behind its back.
//
// It ends when a server that served it is shut down (http.Server.Shutdown):
// from then on /ready would be asked against dependencies that are being
// closed. Another server that still serves the same handler starts it again
// with its next request. A handler called with no server (a test's recorder)
// has nothing to end its check but the process.
func (r *Readiness) watch(mux *http.ServeMux, req *http.Request) {
	if r == nil {
		return
	}
	if r.mux.Load() != mux {
		r.mux.Store(mux)
	}
	srv, _ := req.Context().Value(http.ServerContextKey).(*http.Server)
	if r.running.Load() && r.lastSrv.Load() == srv {
		return // every request but the first of a server
	}
	r.life.Lock()
	defer r.life.Unlock()
	if srv != nil {
		key := weak.Make(srv)
		down, seen := r.servers[key]
		if down {
			return // still answering while it shuts down: starts nothing
		}
		if !seen {
			if r.servers == nil {
				r.servers = map[weak.Pointer[http.Server]]bool{}
			}
			for k := range r.servers { // servers that are gone (tests build many)
				if k.Value() == nil {
					delete(r.servers, k)
				}
			}
			r.servers[key] = false
			srv.RegisterOnShutdown(func() { r.serverDown(key) })
		}
	}
	r.lastSrv.Store(srv)
	if r.stop != nil {
		return
	}
	ctx, stop := context.WithCancel(context.Background())
	before, over := r.over, make(chan struct{})
	r.stop, r.over = stop, over
	r.running.Store(true)
	go func() {
		defer close(over)
		if before != nil {
			<-before // the check that was stopped takes its verdict away first
		}
		first := time.NewTimer(r.interval)
		defer first.Stop()
		select {
		case <-ctx.Done():
			return
		case <-first.C:
		}
		r.Run(ctx, func(ctx context.Context) (bool, bool) { return askReady(ctx, r.mux.Load()) })
	}()
}

// serverDown ends the check: a server that served it is shutting down.
func (r *Readiness) serverDown(key weak.Pointer[http.Server]) {
	r.life.Lock()
	defer r.life.Unlock()
	r.servers[key] = true
	if r.stop != nil {
		r.stop()
		r.stop = nil
		r.running.Store(false)
	}
}

// ended is closed when the check that runs now has ended; nil when none runs.
func (r *Readiness) ended() <-chan struct{} {
	r.life.Lock()
	defer r.life.Unlock()
	if r.stop == nil {
		return nil
	}
	return r.over
}
