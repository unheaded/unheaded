// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// Package member is Wotan's room membership: join requests start pending and
// are approved or refused; EnsureApproved gives a verified publisher its
// approved member.
package member

import (
	"sync"
	"time"

	"github.com/google/uuid"
)

// Status represents the approval status of a member
type Status string

const (
	StatusPending  Status = "pending"
	StatusApproved Status = "approved"
	StatusDenied   Status = "denied"
)

// Member represents a user in a room
type Member struct {
	ID          uuid.UUID  `json:"id"`
	Name        string     `json:"name"`
	Status      Status     `json:"status"`
	RequestedAt time.Time  `json:"requested_at"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	ApprovedAt  *time.Time `json:"approved_at,omitempty"`
	ApprovedBy  string     `json:"approved_by,omitempty"`
	RoomID      string     `json:"room_id"`
	PublicKey   string     `json:"public_key,omitempty"` // For future mTLS
}

// Bounds on what a join request may leave in memory: a pending member is held
// until it is approved or expires, and up to SetMaxMembers of them exist.
const (
	MaxNameLen      = 255
	MaxPublicKeyLen = 4096 // an ML-DSA-87 key is 3456 characters in base64
)

// Manager handles member lifecycle and approval workflow. The members it
// returns are copies: Approve changes its own while a caller still reads one.
type Manager struct {
	mu      sync.RWMutex
	members map[uuid.UUID]*Member  // member ID -> member
	byRoom  map[string][]uuid.UUID // room ID -> member IDs
	auto    map[autoKey]uuid.UUID  // (room, name) -> its auto-approved publisher
	max     int                    // SetMaxMembers; 0 means no cap
}

type autoKey struct{ room, name string }

// NewManager creates a new member manager
func NewManager() *Manager {
	return &Manager{
		members: make(map[uuid.UUID]*Member),
		byRoom:  make(map[string][]uuid.UUID),
		auto:    make(map[autoKey]uuid.UUID),
	}
}

// Remove deletes a member, e.g. a stream's subscriber when the stream ends.
// It reports whether the member existed.
func (m *Manager) Remove(memberID uuid.UUID) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	member, ok := m.members[memberID]
	if !ok {
		return false
	}
	m.unlink(member)
	return true
}

// unlink drops member from every index, and its room's byRoom key once the
// room has no members left: Deny and CleanupExpiredPending used to leave an
// empty slice behind for every room name ever used. Callers hold mu.
func (m *Manager) unlink(member *Member) {
	delete(m.members, member.ID)
	ids := m.byRoom[member.RoomID]
	for i, id := range ids {
		if id == member.ID {
			ids = append(ids[:i], ids[i+1:]...)
			break
		}
	}
	if len(ids) == 0 {
		delete(m.byRoom, member.RoomID)
	} else {
		m.byRoom[member.RoomID] = ids
	}
	if key := (autoKey{member.RoomID, member.Name}); m.auto[key] == member.ID {
		delete(m.auto, key)
	}
}

// SetMaxMembers caps how many members exist at once (0 = none). Several
// unauthenticated paths create members (an allowlisted HTTP subscribe, a gRPC
// stream or publish) and approved members are never reaped, so without a cap
// a client could grow Wotan without bound.
func (m *Manager) SetMaxMembers(n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.max = n
}

// full reports whether creating a member would pass the cap. Callers hold mu.
func (m *Manager) full() bool {
	return m.max > 0 && len(m.members) >= m.max
}

// EnsureApproved returns the approved publisher member for (roomID, name),
// creating it on first use. Unnamed publishers (both Wotan gRPC clients send
// no sender_id) got a new member per message before, and approved members
// are never cleaned up: one member per message, forever (~245 B each).
// Callers must have authorized name for roomID already.
func (m *Manager) EnsureApproved(roomID, name, approvedBy string) (*Member, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	key := autoKey{roomID, name}
	if id, ok := m.auto[key]; ok {
		if member, ok := m.members[id]; ok && member.Status == StatusApproved {
			return member.copy(), nil
		}
	}
	if m.full() {
		return nil, ErrTooManyMembers
	}
	now := time.Now()
	member := &Member{
		ID:          uuid.New(),
		Name:        name,
		Status:      StatusApproved,
		RequestedAt: now,
		ApprovedAt:  &now,
		ApprovedBy:  approvedBy,
		RoomID:      roomID,
	}
	m.members[member.ID] = member
	m.byRoom[roomID] = append(m.byRoom[roomID], member.ID)
	m.auto[key] = member.ID
	return member.copy(), nil
}

// copy is what callers get instead of the manager's own member. The times it
// points at are set once and never written through.
func (m *Member) copy() *Member {
	c := *m
	return &c
}

// RequestJoin creates a new pending member request. A name or key too long
// to hold is ErrTooLong.
func (m *Manager) RequestJoin(roomID, name, publicKey string, timeout time.Duration) (*Member, error) {
	if len(name) > MaxNameLen || len(publicKey) > MaxPublicKeyLen {
		return nil, ErrTooLong
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.full() {
		return nil, ErrTooManyMembers
	}

	now := time.Now()
	expiresAt := now.Add(timeout)

	member := &Member{
		ID:          uuid.New(),
		Name:        name,
		Status:      StatusPending,
		RequestedAt: now,
		ExpiresAt:   &expiresAt,
		RoomID:      roomID,
		PublicKey:   publicKey,
	}

	m.members[member.ID] = member
	m.byRoom[roomID] = append(m.byRoom[roomID], member.ID)

	return member.copy(), nil
}

// Approve approves a pending member
func (m *Manager) Approve(memberID uuid.UUID, approvedBy string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	member, exists := m.members[memberID]
	if !exists {
		return ErrMemberNotFound
	}

	if member.Status != StatusPending {
		return ErrInvalidStatus
	}

	now := time.Now()
	member.Status = StatusApproved
	member.ApprovedAt = &now
	member.ApprovedBy = approvedBy

	return nil
}

// Deny denies a pending member and removes them
func (m *Manager) Deny(memberID uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	member, exists := m.members[memberID]
	if !exists {
		return ErrMemberNotFound
	}

	if member.Status != StatusPending {
		return ErrInvalidStatus
	}

	m.unlink(member)

	return nil
}

// Get retrieves a member by ID
func (m *Manager) Get(memberID uuid.UUID) (*Member, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	member, exists := m.members[memberID]
	if !exists {
		return nil, ErrMemberNotFound
	}

	return member.copy(), nil
}

// GetByRoom retrieves all members in a room
func (m *Manager) GetByRoom(roomID string, status Status) []*Member {
	m.mu.RLock()
	defer m.mu.RUnlock()

	memberIDs := m.byRoom[roomID]
	var result []*Member

	for _, id := range memberIDs {
		member := m.members[id]
		if status == "" || member.Status == status {
			result = append(result, member.copy())
		}
	}

	return result
}

// GetAllPending retrieves all pending members across all rooms
func (m *Manager) GetAllPending() []*Member {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var result []*Member
	for _, member := range m.members {
		if member.Status == StatusPending {
			result = append(result, member.copy())
		}
	}

	return result
}

// IsApproved checks if a member is approved
func (m *Manager) IsApproved(memberID uuid.UUID) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()

	member, exists := m.members[memberID]
	if !exists {
		return false
	}

	return member.Status == StatusApproved
}

// CountByStatus returns how many members have status s.
func (m *Manager) CountByStatus(s Status) int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	n := 0
	for _, member := range m.members {
		if member.Status == s {
			n++
		}
	}
	return n
}

// Count returns the total number of members
func (m *Manager) Count() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.members)
}

// CleanupExpiredPending removes pending members whose approval timeout has expired
func (m *Manager) CleanupExpiredPending() int {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now()
	var expiredIDs []uuid.UUID

	// Find all expired pending members
	for id, member := range m.members {
		if member.Status == StatusPending && member.ExpiresAt != nil && member.ExpiresAt.Before(now) {
			expiredIDs = append(expiredIDs, id)
		}
	}

	// Remove expired members
	for _, id := range expiredIDs {
		m.unlink(m.members[id])
	}

	return len(expiredIDs)
}

// Errors
var (
	ErrMemberNotFound = &MemberError{msg: "member not found"}
	ErrInvalidStatus  = &MemberError{msg: "invalid member status for this operation"}
	// ErrTooManyMembers: creating the member would pass SetMaxMembers.
	ErrTooManyMembers = &MemberError{msg: "too many members"}
	// ErrTooLong: the name or public key passes MaxNameLen or MaxPublicKeyLen.
	ErrTooLong = &MemberError{msg: "name or public key too long"}
)

type MemberError struct {
	msg string
}

func (e *MemberError) Error() string {
	return e.msg
}
