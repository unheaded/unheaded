// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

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
	IP        string `json:"ip,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// AuditLogger writes structured audit events to an io.Writer.
type AuditLogger struct {
	mu      sync.Mutex
	w       io.Writer
	service string
}

// NewAuditLogger creates a new audit logger writing to the given writer.
func NewAuditLogger(w io.Writer, serviceName string) *AuditLogger {
	return &AuditLogger{w: w, service: serviceName}
}

// openAuditFile opens name in the log directory for appending, creating it
// 0600 if needed. The directory is an os.Root: a symbolic link at name is
// followed only while it stays inside the directory, so a planted link cannot
// start the trail, or a rotation's new file, anywhere else.
func openAuditFile(dir *os.Root, name string) (*os.File, error) {
	return dir.OpenFile(name, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
}

// NewFileAuditLogger creates an audit logger that appends to a file, creating
// it if needed. The file rotates by size (see rotatingFile).
func NewFileAuditLogger(path, serviceName string) (*AuditLogger, error) {
	f, err := openRotatingFile(path, auditRotateBytes, auditRotateKeep)
	if err != nil {
		return nil, err
	}
	return NewAuditLogger(f, serviceName), nil
}

// Log writes an audit event with automatic timestamp and service name.
func (a *AuditLogger) Log(event AuditEvent) {
	if event.Timestamp == "" {
		event.Timestamp = time.Now().UTC().Format(time.RFC3339)
	}
	if event.Service == "" {
		event.Service = a.service
	}
	event.Endpoint = capAuditField(event.Endpoint)
	event.Method = capAuditField(event.Method)

	data, err := json.Marshal(event)
	if err != nil {
		auditWriteFailures.Inc()
		return
	}
	data = append(data, '\n')

	a.mu.Lock()
	written, err := a.w.Write(data)
	a.mu.Unlock()
	if err != nil || written < len(data) {
		auditWriteFailures.Inc()
	}
}

// auditWriteFailures counts audit lines that could not be written whole
// (a marshal error, a write error, a short write). It used to be
// `_, _ = a.w.Write(data)`: a lost audit line left no trace (ADR-147,
// BlackMage F11; NIST AU-5). monitoring/prometheus/rules/compliance.yml
// AuditWriteFailing reads it.
var auditWriteFailures = auto.NewCounter(prom.CounterOpts{
	Name: "unheaded_auth_audit_write_failures_total",
	Help: "Audit lines pkg/auth could not write whole (marshal error, write error or short write)",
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
	return a.Log
}

// Close closes the underlying writer if it implements io.Closer.
func (a *AuditLogger) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if c, ok := a.w.(io.Closer); ok {
		return c.Close()
	}
	return nil
}

// auditStderr is the default sink: a service's stderr is its journal.
var auditStderr io.Writer = os.Stderr

// NewServiceAudit is where a service's auth decisions go. AUTH_AUDIT_LOG keeps
// every decision in that file. Without it, refusals go to stderr; allowed
// requests do not, as one line per Wotan publish would drown the journal. An
// audit log that cannot be opened is an error, for the caller to refuse to
// start on.
func NewServiceAudit(cfg ServiceAuthConfig) (func(AuditEvent), error) {
	if cfg.AuditLog != "" {
		l, err := NewFileAuditLogger(cfg.AuditLog, cfg.ServiceName)
		if err != nil {
			return nil, fmt.Errorf("auth: AUTH_AUDIT_LOG unusable: %w", err)
		}
		return l.LogFunc(), nil
	}
	return stderrAudit(cfg), nil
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
	audit func(AuditEvent)
}

// Authenticate implements Authenticator.
func (a auditedAuthenticator) Authenticate(ctx context.Context, r *http.Request) (*Identity, error) {
	id, err := a.Authenticator.Authenticate(ctx, r)
	if err == nil && id != nil {
		e := requestEvent(r)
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
	e := requestEvent(r)
	e.EventType, e.Result, e.Reason = AuditUnauthorized, "denied", "unauthenticated"
	switch {
	case errors.Is(err, ErrRateLimited):
		e.EventType, e.Reason = AuditRateLimited, "rate limited"
	case errors.Is(err, ErrForbidden):
		e.Reason = "forbidden"
	}
	a.audit(e)
}

// requestEvent is an event naming where r came from and what it asked for.
func requestEvent(r *http.Request) AuditEvent {
	e := AuditEvent{Method: r.Method, IP: peerIP(r)}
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
