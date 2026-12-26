// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// The state of each enrolled key that moves on every login: its signature
// counter and when it was last used (S-KEY-GATE Step 62). It lives in its
// own file under AUTH_STATE_DIR, written by the server alone, so a login
// never rewrites the users file that holds the password hashes; that file
// stays the operator's. Losing this file resets the counters once: the next
// assertion of each key is accepted, and the issuer says so.

// errCounterRegressed means a key's counter did not go up: a cloned key, or
// a replayed assertion (ADR-157 section 1). The login is refused.
var errCounterRegressed = errors.New("the key's signature counter did not go up")

// defaultMaxMFAState caps the entries of the state file.
const defaultMaxMFAState = 8000

type mfaEntry struct {
	SignCount uint32    `json:"sign_count"`
	LastUsed  time.Time `json:"last_used"`
}

type mfaState struct {
	mu      sync.Mutex
	path    string
	max     int
	entries map[string]mfaEntry // base64url credential id
	missing bool                // the file was not there at load

	saveFailed atomic.Bool // the last accepted touch could not be written down, so it was refused
}

// loadMFAState reads the state file; a missing one is empty, a corrupt one
// or one others can read refuses to start.
func loadMFAState(path string) (*mfaState, error) {
	st := &mfaState{path: path, max: defaultMaxMFAState, entries: map[string]mfaEntry{}}
	raw, err := readPrivateFile(path, 4<<20)
	if errors.Is(err, os.ErrNotExist) {
		st.missing = true
		return st, nil
	}
	if err != nil {
		return nil, fmt.Errorf("mfa state: %w", err)
	}
	if err := json.Unmarshal(raw, &st.entries); err != nil {
		return nil, fmt.Errorf("mfa state %s: %w", path, err)
	}
	if st.entries == nil {
		st.entries = map[string]mfaEntry{}
	}
	return st, nil
}

func (s *mfaState) get(id []byte) (uint32, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[base64.RawURLEncoding.EncodeToString(id)]
	return e.SignCount, e.LastUsed
}

// advance records an accepted assertion's counter. A counter that does not
// go up is refused, except 0 after 0: keys without a counter send 0.
func (s *mfaState) advance(id []byte, count uint32, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := base64.RawURLEncoding.EncodeToString(id)
	old, seen := s.entries[k]
	if seen && count <= old.SignCount && !(count == 0 && old.SignCount == 0) {
		return fmt.Errorf("%w: %d after %d", errCounterRegressed, count, old.SignCount)
	}
	if !seen && len(s.entries) >= s.max {
		return fmt.Errorf("mfa state: more than %d keys", s.max)
	}
	s.entries[k] = mfaEntry{SignCount: count, LastUsed: at.UTC()}
	err := s.save()
	s.saveFailed.Store(err != nil)
	if err != nil {
		if seen {
			s.entries[k] = old
		} else {
			delete(s.entries, k)
		}
		return err
	}
	return nil
}

// save replaces the file atomically (writeFileAtomic). Called with mu held.
func (s *mfaState) save() error {
	raw, err := json.Marshal(s.entries)
	if err != nil {
		return err
	}
	return writeFileAtomic(s.path, ".mfa-state-*.json", raw)
}
