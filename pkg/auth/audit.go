// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package auth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"unheaded/pkg/auth/internal/once"
	"unheaded/pkg/httputil"
	"unheaded/pkg/metrics/auto"
	"unheaded/pkg/metrics/prom"
)

// Audit event types.
const (
	AuditJWTSuccess    = "jwt_validation_success"
	AuditJWTFailure    = "jwt_validation_failure"
	AuditAPIKeySuccess = "apikey_validation_success" // #nosec G101 -- audit event name, not a credential
	AuditAPIKeyFailure = "apikey_validation_failure" // #nosec G101 -- audit event name, not a credential
	AuditServiceToken  = "service_token_validation"
	AuditRBACAllowed   = "rbac_allowed"
	AuditRBACDenied    = "rbac_denied"
	AuditRateLimited   = "rate_limited"
	AuditUnauthorized  = "unauthorized_access"
	// AuditAuthenticated is a caller's credential being accepted; RBAC, where
	// the service has it, records its own decision after this one.
	AuditAuthenticated = "authenticated"
)

// maxAuditField caps the request-supplied fields of an event, so one request
// cannot write an arbitrarily long line.
const maxAuditField = 512

// resultAllowed is the Result of an event that let a request through.
const resultAllowed = "allowed"

// AuditEvent represents a single auth audit log entry.
type AuditEvent struct {
	Timestamp string `json:"timestamp"`
	EventType string `json:"event_type"`
	Result    string `json:"result"`
	Subject   string `json:"subject,omitempty"`
	Service   string `json:"service,omitempty"`
	Endpoint  string `json:"endpoint,omitempty"`
	Method    string `json:"method,omitempty"`
	IP        string `json:"ip,omitempty"`     // the socket's peer
	Client    string `json:"client,omitempty"` // whom the peer spoke for, as far as this host believes it (httputil.ClientAddr)
	Via       string `json:"via,omitempty"`    // direct, trusted, relayed or unknown (httputil.Via)
	Reason    string `json:"reason,omitempty"`
	// Status is the HTTP answer of a refusal, and StatusClass its class (Log
	// sets it). An event that let the request through has neither: its answer
	// is not made yet. Nor has a gRPC call.
	Status      int    `json:"status,omitempty"`
	StatusClass string `json:"status_class,omitempty"`
}

// AuditLogger writes structured audit events to an io.Writer.
type AuditLogger struct {
	mu      sync.Mutex // serialises Write on w, unless w does that itself; guards closed
	w       io.Writer
	ordered bool // w serialises its own writes (a rotating file): one lock a line, not two
	service string
	log     func(AuditEvent) // Log, as a value made once
	closed  bool
}

// NewAuditLogger creates a new audit logger writing to the given writer.
func NewAuditLogger(w io.Writer, serviceName string) *AuditLogger {
	a := &AuditLogger{w: w, service: serviceName}
	_, a.ordered = w.(*rotatingFile)
	a.log = a.Log
	return a
}

// NewFileAuditLogger creates an audit logger for AUTH_AUDIT_LOG's value.
//
// /dev/stdout, /dev/stderr and /dev/fd/N are the process's own streams (a
// read-only container logs that way): the descriptor is written as it is,
// nothing rotates and no directory is opened (auditStreamFD, openAuditStream).
//
// Any other path is a file that rotates by size (rotatingFile): made 0600 if
// it is not there, refused if its last part is a symbolic link or anything but
// a regular file. Every logger of one path in a process shares one rotating
// file.
func NewFileAuditLogger(path, serviceName string) (*AuditLogger, error) {
	if fd, ok := auditStreamFD(path); ok {
		stream, err := openAuditStream(path, fd)
		if err != nil {
			return nil, err
		}
		return NewAuditLogger(stream, serviceName), nil
	}
	f, err := openRotatingFile(path, auditRotateBytes, auditRotateKeep)
	if err != nil {
		return nil, err
	}
	return NewAuditLogger(f, serviceName), nil
}

// auditStreamFD reports whether path names one of the process's own streams,
// and which descriptor it is: /dev/stdout is 1, /dev/stderr is 2, /dev/fd/N
// is N. Those names are symbolic links (to /proc/self/fd/N on Linux), and
// what they lead to is a pipe, a terminal or a socket: nothing to rotate, and
// no directory of the service's own. They are told by name, before anything
// is opened, so that the rule for files (no link as the last part) does not
// meet them.
func auditStreamFD(path string) (fd int, ok bool) {
	switch clean := filepath.Clean(path); {
	case clean == "/dev/stdout":
		return 1, true
	case clean == "/dev/stderr":
		return 2, true
	case strings.HasPrefix(clean, "/dev/fd/"):
		digits := clean[len("/dev/fd/"):]
		if digits == "" || strings.Trim(digits, "0123456789") != "" {
			return 0, false
		}
		n, err := strconv.Atoi(digits)
		return n, err == nil
	}
	return 0, false
}

// Log writes an audit event with automatic timestamp and service name: one
// Write of the whole line, made before Log returns. A line is never held for
// a later one and nothing flushes behind the caller: an event that is in
// memory when the process dies is evidence lost.
func (a *AuditLogger) Log(event AuditEvent) {
	if event.Timestamp == "" {
		event.Timestamp = auditTimestamp()
	}
	if event.Service == "" {
		event.Service = a.service
	}
	if event.Status != 0 {
		event.StatusClass = httputil.StatusClass(event.Status)
	}
	event.Endpoint = capAuditField(event.Endpoint)
	event.Method = capAuditField(event.Method)

	buf, ok := auditBuffers.Get().(*[]byte)
	if !ok { // the pool holds nothing else: for the linter, and for whoever changes the pool
		buf = new([]byte)
	}
	line := appendAuditEvent((*buf)[:0], &event)

	var written int
	var err error
	if a.ordered {
		written, err = a.w.Write(line)
	} else {
		a.mu.Lock()
		written, err = a.w.Write(line)
		a.mu.Unlock()
	}
	if err != nil || written < len(line) {
		auditWriteFailures.Inc()
	} else {
		auditLines.Inc()
	}
	if cap(line) <= auditBufferKeep {
		*buf = line[:0]
		auditBuffers.Put(buf)
	}
}

// auditWriteFailures counts audit lines that could not be written whole
// (a write error, a short write). It used to be
// `_, _ = a.w.Write(data)`: a lost audit line left no trace (ADR-147,
// BlackMage F11; NIST AU-5). monitoring/prometheus/rules/compliance.yml
// AuditWriteFailing reads it.
var auditWriteFailures = auto.NewCounter(prom.CounterOpts{
	Name: "unheaded_auth_audit_write_failures_total",
	Help: "Audit lines pkg/auth could not write whole (write error or short write)",
})

// auditLines counts audit lines written whole, by every logger of the
// process: with the failures above, how much of the trail arrived.
var auditLines = auto.NewCounter(prom.CounterOpts{
	Name: "unheaded_auth_audit_lines_total",
	Help: "Audit lines pkg/auth wrote whole, to a file, a stream or stderr",
})

// auditFilesOpen is the rotating audit files this process holds open
// (auditTrails): 1 where AUTH_AUDIT_LOG names a file, 0 where it names a
// stream or is unset. More than one is a process with trails on several
// paths.
var auditFilesOpen = auto.NewGauge(prom.GaugeOpts{
	Name: "unheaded_auth_audit_files_open",
	Help: "Rotating audit log files this process holds open: 1 where AUTH_AUDIT_LOG names a file, 0 for a stream or unset",
})

// auditDirReplaced counts the times a rotation found another directory at
// the audit log's configured path than the one the log was opened in
// (rotatingFile.followDir). The trail follows the path, so this is how a
// moved or swapped log directory shows on /metrics; no alert rule reads it
// yet.
var auditDirReplaced = auto.NewCounter(prom.CounterOpts{
	Name: "unheaded_auth_audit_directory_replaced_total",
	Help: "Times a rotation of the auth audit log found its directory replaced by another at the configured path",
})

// capAuditField shortens s to maxAuditField bytes.
func capAuditField(s string) string {
	if len(s) > maxAuditField {
		return s[:maxAuditField]
	}
	return s
}

// LogFunc returns a function suitable for RBACConfig.AuditFunc.
func (a *AuditLogger) LogFunc() func(AuditEvent) {
	return a.log
}

// Close closes the underlying writer if it implements io.Closer, once: a
// second Close does nothing. A rotating file is shared by every logger of its
// path and closes with its last user, so a logger must give it up only once.
func (a *AuditLogger) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return nil
	}
	a.closed = true
	if c, ok := a.w.(io.Closer); ok {
		return c.Close()
	}
	return nil
}

// auditStderr is the default sink: a service's stderr is its journal.
var auditStderr io.Writer = os.Stderr

// NewServiceAudit is where a service's auth decisions go. AUTH_AUDIT_LOG keeps
// every decision in that file (or stream). Without it, refusals go to stderr;
// allowed requests do not, as one line per Wotan publish would drown the
// journal. An audit log that cannot be opened is an error, for the caller to
// refuse to start on.
//
// One process has one audit trail for a destination. A service reaches this
// function by several roads (NewServiceChain for HTTP, NewServiceAuthenticator
// for gRPC, SetupMiddleware's fallback, and its own call for decisions it
// makes itself), and every one of them gets the same logger: one file, one
// lock, one count of its size. No caller has to hand its trail to the next.
// Before, each call opened the file again, and the loggers rotated it under
// one another (wotan held two, protocol-api three).
func NewServiceAudit(cfg ServiceAuthConfig) (func(AuditEvent), error) {
	if cfg.AuditLog == "" {
		// Nothing is opened and nothing is kept between lines here: each
		// refusal is one write to the process's stderr.
		return stderrAudit(cfg), nil
	}
	l, err := serviceTrailFor(cfg.AuditLog, cfg.ServiceName)
	switch {
	case errors.Is(err, errAuditTrailOfAnother):
		return nil, fmt.Errorf("auth: %w", err)
	case err != nil:
		return nil, fmt.Errorf("auth: AUTH_AUDIT_LOG unusable: %w", err)
	}
	return l.log, nil
}

// serviceTrails is the process's audit trails. A trail is found by what it
// writes to, not by how that was spelled: a rotating file is one object for
// a file under every name (auditTrails), and a stream is the open file its
// descriptor leads to (os.SameFile), so /dev/stderr, /dev/fd/2 and a second
// descriptor on the same pipe are one. byName is only the short way back for
// a spelling already seen. A trail stays for the life of the process, as the
// services that hold one do.
var serviceTrails = struct {
	sync.Mutex
	byName map[string]*AuditLogger
}{byName: map[string]*AuditLogger{}}

// A process that is asked to forget what it holds (a test's start and end)
// closes its trails: they hold a file and a directory, or a descriptor.
func init() {
	once.Register(func() {
		serviceTrails.Lock()
		defer serviceTrails.Unlock()
		for _, l := range serviceTrails.byName {
			_ = l.Close()
		}
		serviceTrails.byName = map[string]*AuditLogger{}
	})
}

// errAuditTrailOfAnother is two service names asking for one trail.
var errAuditTrailOfAnother = errors.New("one audit trail, two service names")

// serviceTrailFor is the process's logger for AUTH_AUDIT_LOG's value, opened
// at the first call. A process is one service to its trail: every line
// carries the name, and a second name on the same destination is a fault in
// the program (two configurations built for one process), not in a setting,
// so it is refused in those words and not papered over.
func serviceTrailFor(path, service string) (*AuditLogger, error) {
	name, err := filepath.Abs(path)
	if fd, stream := auditStreamFD(path); stream {
		name, err = "/dev/fd/"+strconv.Itoa(fd), nil
	}
	if err != nil {
		return nil, fmt.Errorf("audit log %s: %w", path, err)
	}
	serviceTrails.Lock()
	defer serviceTrails.Unlock()
	l := serviceTrails.byName[name]
	if l == nil {
		opened, err := NewFileAuditLogger(path, service)
		if err != nil {
			return nil, err
		}
		l = opened
		for _, held := range serviceTrails.byName {
			if sameAuditDestination(held, opened) {
				// Another name of a trail this process has: the logger just
				// made gives up its share of the file, or its descriptor.
				_ = opened.Close()
				l = held
				break
			}
		}
		serviceTrails.byName[name] = l
	}
	if l.service != service {
		return nil, fmt.Errorf("%w: %s is the trail of %q in this process and %q asks for it; this is a fault in the program, which builds its auth with two names, not in AUTH_AUDIT_LOG", errAuditTrailOfAnother, path, l.service, service)
	}
	return l, nil
}

// sameAuditDestination reports whether two loggers write to one thing: the
// same rotating file, or streams that are one open file.
func sameAuditDestination(a, b *AuditLogger) bool {
	if a.w == b.w {
		return true
	}
	fa, ok := a.w.(*os.File)
	if !ok {
		return false
	}
	fb, ok := b.w.(*os.File)
	if !ok {
		return false
	}
	ia, erra := fa.Stat()
	ib, errb := fb.Stat()
	return erra == nil && errb == nil && os.SameFile(ia, ib)
}

// stderrAudit records refusals in the service's journal.
func stderrAudit(cfg ServiceAuthConfig) func(AuditEvent) {
	l := NewAuditLogger(auditStderr, cfg.ServiceName)
	return func(e AuditEvent) {
		if e.Result != resultAllowed {
			l.Log(e)
		}
	}
}

// auditedAuthenticator records every decision of the authenticator it wraps.
type auditedAuthenticator struct {
	Authenticator
	proxies httputil.Proxies
	audit   func(AuditEvent)
}

// Authenticate implements Authenticator.
func (a auditedAuthenticator) Authenticate(ctx context.Context, r *http.Request) (*Identity, error) {
	id, err := a.Authenticator.Authenticate(ctx, r)
	if err == nil && id != nil {
		e := requestEvent(r, a.proxies)
		e.EventType, e.Result, e.Subject = AuditAuthenticated, resultAllowed, id.Subject
		a.audit(e)
		return id, nil
	}
	a.recordRefusal(r, err)
	return id, err
}

// refusalRecorder is an authenticator that keeps a trail, for a refusal made
// before it is reached (a gRPC call with no credential at all).
type refusalRecorder interface {
	recordRefusal(r *http.Request, err error)
}

// recordRefusal writes one refusal, with a fixed reason rather than err's
// text and never a credential.
func (a auditedAuthenticator) recordRefusal(r *http.Request, err error) {
	e := requestEvent(r, a.proxies)
	e.EventType, e.Result, e.Reason = AuditUnauthorized, "denied", "unauthenticated"
	if r.Method != auditMethodGRPC {
		e.Status = refusalStatus(err)
	}
	switch {
	case errors.Is(err, ErrRateLimited):
		e.EventType, e.Reason = AuditRateLimited, "rate limited"
	case errors.Is(err, ErrForbidden):
		e.Reason = "forbidden"
	}
	a.audit(e)
}

// requestEvent is an event naming where r came from and what it asked for.
// IP is the socket's peer whatever a header says; Client and Via say whom it
// spoke for (ADR-168 D6).
func requestEvent(r *http.Request, proxies httputil.Proxies) AuditEvent {
	from := httputil.ClientAddr(r, proxies)
	e := AuditEvent{Method: r.Method, IP: peerIP(r), Client: from.Client, Via: string(from.Via)}
	if r.URL != nil {
		e.Endpoint = r.URL.Path
	}
	return e
}

// peerIP is the address the request came from, without its port.
func peerIP(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

// NopAuditLogger returns an audit function that discards events.
func NopAuditLogger() func(AuditEvent) {
	return func(AuditEvent) {}
}
