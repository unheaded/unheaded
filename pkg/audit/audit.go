// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// Package audit is the audit event of the Unheaded Kingdom.
// An event carries its version 1 hash; the chain it stands in is pkg/audit/chain,
// and pkg/audit/storage puts it there.
package audit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"
)

// EventType represents the category of audit event.
type EventType string

const (
	// EventTypeAuthentication covers login, logout, token refresh events.
	EventTypeAuthentication EventType = "authentication"
	// EventTypeAuthorization covers permission checks and access decisions.
	EventTypeAuthorization EventType = "authorization"
	// EventTypeConfiguration covers system and service configuration changes.
	EventTypeConfiguration EventType = "configuration"
	// EventTypeDataAccess covers read/write operations on sensitive data.
	EventTypeDataAccess EventType = "data_access"
	// EventTypeSystem covers system-level events like startup, shutdown.
	EventTypeSystem EventType = "system"
)

// Severity indicates the importance level of an audit event.
type Severity string

const (
	SeverityInfo     Severity = "info"
	SeverityWarning  Severity = "warning"
	SeverityError    Severity = "error"
	SeverityCritical Severity = "critical"
)

// Outcome represents the result of an audited action.
type Outcome string

const (
	OutcomeSuccess Outcome = "success"
	OutcomeFailure Outcome = "failure"
	OutcomePending Outcome = "pending"
)

// AuditEvent represents a single audit log entry with cryptographic integrity.
type AuditEvent struct {
	// ID is the unique identifier for this event.
	ID string `json:"id"`
	// Timestamp when the event occurred.
	Timestamp time.Time `json:"timestamp"`
	// Type categorizes the event.
	Type EventType `json:"type"`
	// Severity indicates importance level.
	Severity Severity `json:"severity"`
	// Action describes what was attempted.
	Action string `json:"action"`
	// Outcome indicates success or failure.
	Outcome Outcome `json:"outcome"`
	// Actor identifies who performed the action.
	Actor *Actor `json:"actor"`
	// Resource identifies what was acted upon.
	Resource *Resource `json:"resource,omitempty"`
	// Details contains action-specific data.
	Details map[string]interface{} `json:"details,omitempty"`
	// Source contains information about the request origin.
	Source *Source `json:"source,omitempty"`
	// PreviousHash links to the previous event for tamper detection.
	PreviousHash string `json:"previous_hash,omitempty"`
	// Hash is the cryptographic hash of this event.
	Hash string `json:"hash"`
	// Signature is an optional cryptographic signature.
	Signature string `json:"signature,omitempty"`
	// HashVersion, ChainSeq and ChainHash are the event's place in the Well's
	// chain (pkg/audit/chain), set by the storage that puts it there.
	HashVersion int    `json:"hash_version,omitempty"`
	ChainSeq    int64  `json:"chain_seq,omitempty"`
	ChainHash   string `json:"chain_hash,omitempty"`
}

// Actor represents the entity that performed an action.
type Actor struct {
	// ID is the unique identifier of the actor.
	ID string `json:"id"`
	// Type indicates if this is a user, service, system, etc.
	Type string `json:"type"`
	// Name is the human-readable name.
	Name string `json:"name,omitempty"`
	// Roles are the roles assigned to this actor.
	Roles []string `json:"roles,omitempty"`
	// Session identifies the session if applicable.
	Session string `json:"session,omitempty"`
}

// Resource represents the target of an action.
type Resource struct {
	// ID is the unique identifier of the resource.
	ID string `json:"id"`
	// Type indicates the kind of resource.
	Type string `json:"type"`
	// Name is the human-readable name.
	Name string `json:"name,omitempty"`
	// Path is the resource path or location.
	Path string `json:"path,omitempty"`
}

// Source contains information about where the request originated.
type Source struct {
	// IP is the source IP address.
	IP string `json:"ip,omitempty"`
	// UserAgent is the client user agent string.
	UserAgent string `json:"user_agent,omitempty"`
	// Service is the originating service name.
	Service string `json:"service,omitempty"`
	// RequestID links to the original request.
	RequestID string `json:"request_id,omitempty"`
}

// ComputeHash is the version 1 hash of the event. It leaves out the severity,
// who acted, on what and from where: rows written before version 2 are only
// proven for what it covers. Version 2 is unheaded/pkg/audit/chain, beside it.
func (e *AuditEvent) ComputeHash() string {
	return HashV1(e.ID, e.Timestamp, e.Type, e.Action, e.Outcome, e.PreviousHash, e.serializeDetails())
}

// HashV1 is ComputeHash over its parts; details is the JSON text, "" for none.
// Rows carry it, so what it computes never changes.
func HashV1(id string, at time.Time, typ EventType, action string, outcome Outcome, previousHash, details string) string {
	data := fmt.Sprintf("%s|%s|%s|%s|%s|%s|%s",
		id,
		at.UTC().Format(time.RFC3339Nano),
		typ,
		action,
		outcome,
		previousHash,
		details,
	)
	hash := sha256.Sum256([]byte(data))
	return hex.EncodeToString(hash[:])
}

// serializeDetails returns "" for nil and empty details alike: storage
// keeps both as {} and cannot tell them apart, so they must hash the same.
func (e *AuditEvent) serializeDetails() string {
	if len(e.Details) == 0 {
		return ""
	}
	data, _ := json.Marshal(e.Details)
	return string(data)
}

// Validate checks if the event has all required fields.
func (e *AuditEvent) Validate() error {
	if e.ID == "" {
		return fmt.Errorf("event ID is required")
	}
	if e.Timestamp.IsZero() {
		return fmt.Errorf("timestamp is required")
	}
	if e.Type == "" {
		return fmt.Errorf("event type is required")
	}
	if e.Action == "" {
		return fmt.Errorf("action is required")
	}
	if e.Actor == nil || e.Actor.ID == "" {
		return fmt.Errorf("actor with ID is required")
	}
	return nil
}

// VerifyHash checks if the stored hash matches the computed hash.
func (e *AuditEvent) VerifyHash() bool {
	return e.Hash == e.ComputeHash()
}

// AuditQuery defines parameters for querying audit events.
type AuditQuery struct {
	// StartTime is the beginning of the time range.
	StartTime time.Time `json:"start_time,omitzero"`
	// EndTime is the end of the time range.
	EndTime time.Time `json:"end_time,omitzero"`
	// Types filters by event types.
	Types []EventType `json:"types,omitempty"`
	// Severities filters by severity levels.
	Severities []Severity `json:"severities,omitempty"`
	// ActorIDs filters by actor identifiers.
	ActorIDs []string `json:"actor_ids,omitempty"`
	// ResourceTypes filters by resource types.
	ResourceTypes []string `json:"resource_types,omitempty"`
	// Actions filters by specific actions.
	Actions []string `json:"actions,omitempty"`
	// Outcomes filters by outcome.
	Outcomes []Outcome `json:"outcomes,omitempty"`
	// Limit maximum number of results.
	Limit int `json:"limit,omitempty"`
	// Offset for pagination.
	Offset int `json:"offset,omitempty"`
	// OrderBy field name to sort by.
	OrderBy string `json:"order_by,omitempty"`
	// Descending sort order.
	Descending bool `json:"descending,omitempty"`
}

// Storage is the interface for audit event persistence.
type Storage interface {
	// Store persists an audit event.
	Store(ctx context.Context, event *AuditEvent) error
	// StoreBatch persists multiple events.
	StoreBatch(ctx context.Context, events []*AuditEvent) error
	// Get retrieves a single event by ID.
	Get(ctx context.Context, id string) (*AuditEvent, error)
	// Query retrieves events matching the query.
	Query(ctx context.Context, query *AuditQuery) ([]*AuditEvent, error)
	// GetLastHash returns the hash of the most recent event.
	GetLastHash(ctx context.Context) (string, error)
	// Count returns the number of events matching the query.
	Count(ctx context.Context, query *AuditQuery) (int64, error)
	// Close releases resources.
	Close() error
}

// ChainStorage is a Storage that puts each event at the end of one hash chain
// itself, whoever else writes: Store sets PreviousHash and every hash, and what
// the caller put there is not used. For any other Storage the caller chains.
type ChainStorage interface {
	Storage
	// Chains marks the type.
	Chains()
}
