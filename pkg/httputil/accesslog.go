// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package httputil

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"unheaded/pkg/logger"
)

// probePaths are the paths health checks and scrapers hit every few
// seconds. Answered well, they are a debug line: at info they were most of
// west's log lines (ADR-147, Developer D15: 247 lines a minute, the
// dashboard 114 of them, kanban 28).
var probePaths = map[string]bool{"/health": true, "/ready": true, "/live": true, "/metrics": true}

// staticPaths are the files every service with a login page serves.
var staticPaths = map[string]bool{"/auth/auth.js": true, "/auth/nav.js": true, "/favicon.ico": true}

// IsProbePath says whether path is one a monitor asks on a schedule. A rate
// limit passes these: a probe behind the address of a busy client would else
// read 429 and call a service down that is only busy.
func IsProbePath(path string) bool { return probePaths[path] }

// The two lines of a stream (AccessRecord.Event).
const (
	EventOpen = "open"
	EventEnd  = "end"
)

// Bounds on what a line repeats of the request: the line is written before
// anybody knows who asked, and a request line can be a megabyte long.
const (
	maxLogPath   = 1024
	maxLogMethod = 32
)

// AccessRecord is one answered request, or one end of a stream.
type AccessRecord struct {
	Method     string
	Path       string // without the query: tokens and codes travel there
	Status     int
	Duration   time.Duration
	RemoteAddr string // the connection's other end, with its port
	Client     string // whom it spoke for (ClientAddr)
	Via        Via
	RequestID  string
	// Event is empty for a request, and EventOpen or EventEnd for the two
	// lines of a stream: a WebSocket, or a text/event-stream answer. Such a
	// connection can last for days, and a line at its end alone would say
	// who is watching only once they have gone.
	Event string
	// Quiet: a probe or a static file. Answered below 400 it is a debug line.
	Quiet bool
}

// Level is the level the request logs at: 5xx error, 4xx warn, a probe or a
// static file answered below 400 debug, the rest info.
func (a AccessRecord) Level() zerolog.Level {
	if a.Quiet && a.Status < http.StatusBadRequest {
		return zerolog.DebugLevel
	}
	return Answer(a.Status).Level()
}

// AccessEvent is a log event of zerolog or of pkg/logger.
type AccessEvent[E any] interface {
	Str(key, value string) E
	Int(key string, value int) E
	Dur(key string, value time.Duration) E
}

// AccessFields writes the record's fields on e. Every access line is written
// through it, so they all have the same fields and none can carry the class
// of another code. An empty event or request id is left out.
func AccessFields[E AccessEvent[E]](e E, a AccessRecord) E {
	if a.Event != "" {
		e = e.Str("event", a.Event)
	}
	e = e.Str("method", a.Method).
		Str("path", a.Path).
		Int("status", a.Status).
		Str("status_class", StatusClass(a.Status)).
		Dur("duration", a.Duration).
		Str("remote_addr", a.RemoteAddr).
		Str("client", a.Client).
		Str("via", string(a.Via))
	if a.RequestID != "" {
		e = e.Str("request_id", a.RequestID)
	}
	return e
}

// AccessConfig is what an access log needs to know of its service. The zero
// value believes no proxy, knows no quiet path but the shared ones, and
// writes no request id.
type AccessConfig struct {
	Proxies Proxies
	// Quiet lists the paths of the files the service serves, and of a probe
	// under a name of its own: one ending in a slash is everything below it,
	// any other that path alone. Answered below 400 they are a debug line.
	// /health, /ready, /live, /metrics, /auth/auth.js, /auth/nav.js and
	// /favicon.ico count without being named.
	Quiet []string
	// RequestID finds the request's id in its context; nil: none.
	RequestID func(context.Context) string
}

func (c AccessConfig) quiet(path string) bool {
	if probePaths[path] || staticPaths[path] {
		return true
	}
	for _, s := range c.Quiet {
		if path == s || strings.HasSuffix(s, "/") && strings.HasPrefix(path, s) {
			return true
		}
	}
	return false
}

// Record is the record of r with all that is known before it is answered: a
// service that writes its line itself sets Status and Duration.
func (c AccessConfig) Record(r *http.Request) AccessRecord {
	from := ClientAddr(r, c.Proxies)
	a := AccessRecord{
		Method:     cut(r.Method, maxLogMethod),
		Path:       cut(r.URL.Path, maxLogPath),
		RemoteAddr: r.RemoteAddr,
		Client:     from.Client,
		Via:        from.Via,
		Quiet:      c.quiet(r.URL.Path),
	}
	if c.RequestID != nil {
		a.RequestID = c.RequestID(r.Context())
	}
	return a
}

// LogAccess writes records to l, for AccessLogFunc in a service that logs
// through pkg/logger.
func LogAccess(l *logger.Logger) func(AccessRecord) {
	return func(a AccessRecord) {
		// The two libraries number their levels alike.
		AccessFields(l.Log(logger.Level(a.Level())), a).Msg("request")
	}
}

// AccessLog logs each request to l with the message "request", at the
// record's Level and with AccessFields. A stream has a line when it opens and
// one when it ends.
func AccessLog(next http.Handler, l zerolog.Logger, cfg AccessConfig) http.Handler {
	return AccessLogFunc(next, func(a AccessRecord) {
		AccessFields(l.WithLevel(a.Level()), a).Msg("request")
	}, cfg)
}

// AccessLogFunc is AccessLog for a service whose logger is not zerolog's: it
// hands each record to emit (LogAccess).
// Mount it outside whatever can refuse a request, or the refusals have no
// line.
func AccessLogFunc(next http.Handler, emit func(AccessRecord), cfg AccessConfig) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		a := cfg.Record(r)
		say := func(event string, status int) {
			line := a
			line.Event, line.Status, line.Duration = event, status, time.Since(start)
			emit(line)
		}
		rec := &accessRecorder{statusRecorder: statusRecorder{ResponseWriter: w, status: http.StatusOK}, say: say}
		defer rec.over(func() {
			switch {
			case rec.hijacked: // its end is the connection's, not the handler's
			case rec.streams:
				say(EventEnd, rec.status)
			default:
				say("", rec.status)
			}
		})
		next.ServeHTTP(rec, r)
		rec.returned = true
	})
}

// cut is s, at most n bytes of it and an ellipsis.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "..."
}

// accessRecorder is a statusRecorder that says when a stream opens.
type accessRecorder struct {
	statusRecorder
	say      func(event string, status int)
	streams  bool
	hijacked bool
}

// begun is called once something of the answer is out.
func (r *accessRecorder) begun() {
	if !r.streams && !r.hijacked && r.wroteHeader && r.status < http.StatusBadRequest &&
		strings.HasPrefix(r.Header().Get("Content-Type"), "text/event-stream") {
		r.streams = true
		r.say(EventOpen, r.status)
	}
}

func (r *accessRecorder) WriteHeader(code int) {
	r.statusRecorder.WriteHeader(code)
	r.begun()
}

func (r *accessRecorder) Write(b []byte) (int, error) {
	n, err := r.statusRecorder.Write(b)
	r.begun()
	return n, err
}

func (r *accessRecorder) Flush() {
	r.statusRecorder.Flush()
	r.begun()
}

// Hijack writes the opening line; the closing one is written when the
// connection is closed, which is after the handler has returned where other
// goroutines go on with it.
func (r *accessRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := r.statusRecorder.Hijack()
	if err != nil {
		return conn, rw, err
	}
	r.hijacked = true
	status := r.status
	r.say(EventOpen, status)
	return &loggedConn{Conn: conn, ended: func() { r.say(EventEnd, status) }}, rw, nil
}

// loggedConn is a hijacked connection whose first Close is on record.
type loggedConn struct {
	net.Conn
	once  sync.Once
	ended func()
}

func (c *loggedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.ended)
	return err
}
