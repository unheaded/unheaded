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

	"github.com/rs/zerolog/log"
)

// The audit of what the host does to a person's factors. The host commands
// only write the users file; the issuer, whose log is kept, compares each
// file it loads with what it last saw and writes one line for each password
// changed, key removed and user removed. A hand edit is told the same way.
// What it last saw is kept in AUTH_STATE_DIR, so an act followed by a
// restart is still told. The users file has no field for this: an issuer
// that does not know a field refuses the whole file.

// usersSeenFile, under AUTH_STATE_DIR, is the record.
const usersSeenFile = "users-seen.json"

// maxSeenBytes bounds the record. It holds less per user than the users
// file (maxUsersFileBytes), but JSON escapes may lengthen a key's name.
const maxSeenBytes = 4 * maxUsersFileBytes

// seenUser is one user as last seen: the mark of the password's row (a
// digest, never the hash) and the keys' names by credential id.
type seenUser struct {
	Mark string            `json:"mark"`
	Keys map[string]string `json:"keys,omitempty"`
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
	s := seenUser{Mark: u.hash.rowMark()}
	for _, k := range u.keys {
		if s.Keys == nil {
			s.Keys = map[string]string{}
		}
		s.Keys[base64.RawURLEncoding.EncodeToString(k.cred.ID)] = k.name
	}
	return s
}

func (a seenUser) equal(b seenUser) bool {
	if a.Mark != b.Mark || len(a.Keys) != len(b.Keys) {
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
// seen, then records it. Called with reloadMu, with the new users. The lines
// come before the write: if the write fails they are written again at the
// next start rather than never.
func (s *issuer) noticeChanges(users map[string]user) {
	l := s.seen
	now := make(map[string]seenUser, len(users))
	changed := l.baseline || len(users) != len(l.m)
	for name, u := range users {
		now[name] = seenOf(u)
		changed = changed || !now[name].equal(l.m[name])
	}
	if !changed {
		return
	}
	for name, was := range l.m {
		is, ok := now[name]
		if !ok {
			log.Warn().Str("user", name).Strs("keys", was.keyNames()).Str("event", "auth.user_removed").
				Msg("this user was removed at the host, with every security key they had")
			continue
		}
		if is.Mark != was.Mark {
			log.Warn().Str("user", name).Int("keys_left", len(is.Keys)).Strs("keys", is.keyNames()).Str("event", "auth.password_changed").
				Msg("this user's password was changed at the host; the security keys named still work")
		}
		for id, key := range was.Keys {
			if _, kept := is.Keys[id]; !kept {
				log.Warn().Str("user", name).Str("key", key).Int("keys_left", len(is.Keys)).Str("event", "auth.key_removed").
					Msg("a security key of this user was removed at the host")
			}
		}
	}
	if l.baseline {
		log.Info().Int("users", len(users)).Str("file", l.path).
			Msg("no record of the users last seen: the users file as it stands is the baseline")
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
