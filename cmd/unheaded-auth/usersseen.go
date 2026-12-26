// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/rs/zerolog/log"
)

// The audit of what the host does to a person's factors. The host commands
// only write the users file; the issuer, whose log is kept, compares each
// file it loads with what it last saw and writes one line for each password
// or set of roles changed, and each key or user added or removed. A hand
// edit is told the same way, and so is a key enrolled in the browser.
// What it last saw is kept in AUTH_STATE_DIR, so an act followed by a
// restart is still told. The users file has no field for this: an issuer
// that does not know a field refuses the whole file.

// usersSeenFile, under AUTH_STATE_DIR, is the record.
const usersSeenFile = "users-seen.json"

// maxSeenBytes bounds the record. It holds less per user than the users
// file (maxUsersFileBytes), but JSON escapes may lengthen a key's name.
const maxSeenBytes = 4 * maxUsersFileBytes

// seenUser is one user as last seen: the mark of the password's row (a
// digest, never the hash), the keys' names by credential id, the roles, the
// factorMark, and when that mark last changed.
type seenUser struct {
	Mark    string            `json:"mark"`
	Factors string            `json:"factors"`
	Roles   []string          `json:"roles"`
	Keys    map[string]string `json:"keys,omitempty"`
	Changed time.Time         `json:"changed"`
}

type seenLedger struct {
	path string
	m    map[string]seenUser
	// baseline: there was no file. The first load is taken as it stands
	// and tells nothing.
	baseline bool
}

// loadSeenLedger reads the record: a missing one is the baseline, a corrupt
// one or one others can read refuses to start (as loadResetLedger).
func loadSeenLedger(path string) (*seenLedger, error) {
	l := &seenLedger{path: path}
	raw, err := readPrivateFile(path, maxSeenBytes)
	if errors.Is(err, os.ErrNotExist) {
		l.baseline = true
		return l, nil
	}
	if err != nil {
		return nil, fmt.Errorf("users seen: %w", err)
	}
	if err := json.Unmarshal(raw, &l.m); err != nil {
		return nil, fmt.Errorf("users seen %s: %w (remove the file to take the users file as the baseline again)", path, err)
	}
	return l, nil
}

func seenOf(u user) seenUser {
	s := seenUser{Mark: u.hash.rowMark(), Factors: u.factorMark(), Roles: u.roles}
	for _, k := range u.keys {
		if s.Keys == nil {
			s.Keys = map[string]string{}
		}
		s.Keys[base64.RawURLEncoding.EncodeToString(k.cred.ID)] = k.name
	}
	return s
}

func (a seenUser) equal(b seenUser) bool {
	if a.Mark != b.Mark || a.Factors != b.Factors || !slices.Equal(a.Roles, b.Roles) || len(a.Keys) != len(b.Keys) {
		return false
	}
	for id, name := range a.Keys {
		if got, ok := b.Keys[id]; !ok || got != name {
			return false
		}
	}
	return true
}

func (a seenUser) keyNames() []string {
	names := make([]string, 0, len(a.Keys))
	for _, n := range a.Keys {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// noticeChanges writes the audit lines for what changed since the file last
// seen, then records it. written is when the file was put in place, so no
// change in it is later. Called with reloadMu, with the new users. The lines
// come before the write: if the write fails they are written again at the
// next start rather than never.
func (s *issuer) noticeChanges(users map[string]user, written time.Time) {
	l := s.seen
	now := make(map[string]seenUser, len(users))
	changed := l.baseline || len(users) != len(l.m)
	for name, u := range users {
		is, was := seenOf(u), l.m[name]
		is.Changed = was.Changed
		if is.Factors != was.Factors {
			// With no record nothing says when, so it is the file's time.
			is.Changed = written.UTC()
		}
		now[name] = is
		changed = changed || !is.equal(was)
	}
	at := make(map[string]time.Time, len(now))
	for name, is := range now {
		at[name] = is.Changed
	}
	s.changedMu.Lock()
	s.changedAt = at
	s.changedMu.Unlock()
	if !changed {
		return
	}
	if l.baseline {
		log.Info().Int("users", len(users)).Str("file", l.path).
			Msg("no record of the users last seen: the users file as it stands is the baseline")
	} else {
		tellChanges(l.m, now)
	}
	l.m, l.baseline = now, false
	raw, err := json.Marshal(now)
	if err == nil {
		err = writeFileAtomic(l.path, ".users-seen-*.json", raw)
	}
	if err != nil {
		log.Warn().Err(err).Str("file", l.path).
			Msg("cannot record the users last seen (AUTH_STATE_DIR): a change followed by a restart may go untold, or be told twice")
	}
}

// tellChanges writes the audit lines between two states of the users file.
func tellChanges(before, now map[string]seenUser) {
	for name, was := range before {
		if _, ok := now[name]; !ok {
			log.Warn().Str("user", name).Strs("keys", was.keyNames()).Str("event", "auth.user_removed").
				Msg("this user was removed at the host, with every security key they had")
		}
	}
	for name, is := range now {
		was, known := before[name]
		if !known {
			log.Warn().Str("user", name).Strs("roles", is.Roles).Strs("keys", is.keyNames()).Str("event", "auth.user_added").
				Msg("this user was added at the host")
			continue
		}
		if is.Mark != was.Mark {
			log.Warn().Str("user", name).Int("keys_left", len(is.Keys)).Strs("keys", is.keyNames()).Str("event", "auth.password_changed").
				Msg("this user's password was changed at the host; the security keys named still work")
		}
		if !slices.Equal(is.Roles, was.Roles) {
			log.Warn().Str("user", name).Strs("roles", is.Roles).Strs("before", was.Roles).Str("event", "auth.roles_changed").
				Msg("this user's roles were changed at the host")
		}
		for id, key := range was.Keys {
			if _, kept := is.Keys[id]; !kept {
				log.Warn().Str("user", name).Str("key", key).Int("keys_left", len(is.Keys)).Str("event", "auth.key_removed").
					Msg("a security key of this user was removed at the host")
			}
		}
		for id, key := range is.Keys {
			if _, had := was.Keys[id]; !had {
				log.Warn().Str("user", name).Str("key", key).Int("keys", len(is.Keys)).Str("event", "auth.key_added").
					Msg("a security key was added for this user; one enrolled in the browser has its own line, one with none was put in the users file by hand")
			}
		}
	}
}

// loginIsOld reports whether a login at authTime (Unix seconds) was made
// before the local user's factors last changed, or cannot be told to be
// after it: such a login begins no enrolment and no key check. Whoever held
// it may hold a factor that has since been taken away. A federated person
// has no row in the users file and nothing here removes their keys.
func (s *issuer) loginIsOld(name string, authTime int64) bool {
	s.changedMu.RLock()
	defer s.changedMu.RUnlock()
	at, ok := s.changedAt[name]
	return !ok || authTime <= at.Unix()
}
