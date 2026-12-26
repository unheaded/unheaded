// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"

	"github.com/rs/zerolog/log"

	"unheaded/pkg/metrics/auto"
	"unheaded/pkg/metrics/prom"
)

// The users file is the operator's: `user add|passwd|del`, `user key del` and
// `user mfa reset` replace it on the host while the issuer runs. The issuer
// looks at the file before every read of its users (a password step, a key
// step, an enrolment, a key check for a service) and loads it again when it
// is not the file it last looked at, through the load SIGHUP uses. So a key
// removed at the host is gone at the next login, with no signal (S-KEY-GATE
// review F6). A watcher does the same every usersPollInterval, so a reset is
// counted, and its mail sent, when nobody logs in.
//
// A changed file that cannot be used (unreadable, open to group or others,
// malformed) is refused as at SIGHUP and at any reload before this: the
// users already loaded stay in force, the refusal is logged once for that
// file, and unheaded_auth_users_file_refused is 1 until a good load. A
// refused file is read again at every look, changed or not: the refusal
// may not have been the file's fault (no descriptor left), and a repair
// may be one the stamp would not show. Until it loads, a key removed in it
// still logs in: the gauge and the log line are how an operator sees that.

// usersPollInterval is how often the watcher looks at the users file.
const usersPollInterval = 10 * time.Second

// mfaResetsFile, under AUTH_STATE_DIR, holds the resets already counted.
const mfaResetsFile = "mfa-resets.json"

var usersFileRefused = auto.NewGauge(prom.GaugeOpts{
	Name: "unheaded_auth_users_file_refused",
	Help: "1 while the users file on disk is one the issuer refused (unreadable, open to others or malformed) and the users loaded before it stay in force",
})

// fileStamp is what the file system says of one version of a file: the
// inode (a file renamed into place, as the host commands write it, is
// another), the modification and change times, size, mode and owner. The
// zero value is a file that could not be examined. Two stamps are the same
// version when they are equal (==). A rewrite in place of the same size
// within the file system's timestamp step is not told apart; SIGHUP loads
// whatever the stamp says.
type fileStamp struct {
	seen         bool
	dev, ino     uint64
	mtime, ctime int64 // nanoseconds
	size         int64
	mode         os.FileMode
	uid, gid     uint32
}

func stampOf(path string) fileStamp {
	info, err := os.Stat(path) // #nosec G703 -- the operator-configured users file
	if err != nil {
		return fileStamp{}
	}
	st := fileStamp{seen: true, mtime: info.ModTime().UnixNano(), size: info.Size(), mode: info.Mode()}
	if sys, ok := info.Sys().(*syscall.Stat_t); ok {
		st.dev, st.ino = sys.Dev, sys.Ino
		st.ctime = sys.Ctim.Nano()
		st.uid, st.gid = sys.Uid, sys.Gid
	}
	return st
}

// written is when the file system says this version was put in place: the
// inode's change time, which nobody can set back. now is the answer for a
// file that could not be examined.
func (st fileStamp) written(now time.Time) time.Time {
	if st.ctime == 0 {
		return now
	}
	return time.Unix(0, st.ctime)
}

// syncUsers loads the users file again if it is not the file last looked
// at. It never fails the caller: a refused file keeps the users already
// loaded (the SIGHUP rule).
func (s *issuer) syncUsers() {
	s.reloadMu.Lock()
	defer s.reloadMu.Unlock()
	now := stampOf(s.cfg.UsersFile)
	if !s.usersRefused && now == s.usersStamp {
		return
	}
	if err := s.reloadLocked(now); err != nil {
		return // logged by reloadLocked, once for this version
	}
	log.Info().Str("file", s.cfg.UsersFile).Msg("users file changed: reloaded")
}

// watchUsers runs syncUsers every interval until ctx ends.
func (s *issuer) watchUsers(ctx context.Context, every time.Duration) {
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.syncUsers()
			}
		}
	}()
}

// resetLedger is each user's last mfa_reset_at the issuer has counted. It
// is kept in AUTH_STATE_DIR, beside the keys' counters, so a reset made
// while the issuer was down, or followed by a restart instead of a reload,
// is still counted at the next start (S-KEY-GATE review F6).
type resetLedger struct {
	path string
	seen map[string]time.Time
	// baseline: there was no file. The first load then takes the users
	// file as it stands and counts nothing: an issuer that never kept this
	// record must not report every old reset as a new one.
	baseline bool
}

// loadResetLedger reads the record; a missing one is the baseline, a
// corrupt one or one others can read refuses to start (as loadMFAState).
func loadResetLedger(path string) (*resetLedger, error) {
	l := &resetLedger{path: path, seen: map[string]time.Time{}}
	raw, err := readPrivateFile(path, 1<<20)
	if errors.Is(err, os.ErrNotExist) {
		l.baseline = true
		return l, nil
	}
	if err != nil {
		return nil, fmt.Errorf("mfa resets: %w", err)
	}
	if err := json.Unmarshal(raw, &l.seen); err != nil {
		return nil, fmt.Errorf("mfa resets %s: %w (remove the file to take the users file as the baseline again)", path, err)
	}
	if l.seen == nil {
		l.seen = map[string]time.Time{}
	}
	return l, nil
}

func (l *resetLedger) save() error {
	raw, err := json.Marshal(l.seen)
	if err != nil {
		return err
	}
	return writeFileAtomic(l.path, ".mfa-resets-*.json", raw)
}

// noticeResets counts each user whose keys were reset since the reset last
// counted for them, and records it. Called with the new users, before they
// replace the old. The event comes before the write: if the write fails,
// or the issuer dies between the two, the reset is counted again at the
// next start rather than never.
func (s *issuer) noticeResets(users map[string]user) {
	s.resetMu.Lock()
	defer s.resetMu.Unlock()
	l := s.resets
	changed := false
	if l.baseline {
		l.baseline = false
		changed = true // written even when empty: the file says the baseline is taken
		n := 0
		for name, u := range users {
			if !u.resetAt.IsZero() {
				l.seen[name] = u.resetAt
				n++
			}
		}
		log.Info().Int("resets_on_record", n).Str("file", l.path).
			Msg("no record of counted key resets: the users file as it stands is the baseline, and none of its resets is counted")
	} else {
		for name, u := range users {
			seen := l.seen[name]
			if u.resetAt.Equal(seen) {
				continue
			}
			if u.resetAt.After(seen) {
				mfaResets.Inc()
				log.Warn().Str("user", name).Time("reset_at", u.resetAt).Str("event", "auth.mfa_reset").
					Msg("every security key of this user was removed at the host (user mfa reset)")
			}
			if u.resetAt.IsZero() {
				delete(l.seen, name)
			} else {
				l.seen[name] = u.resetAt
			}
			changed = true
		}
	}
	if !changed {
		return
	}
	if err := l.save(); err != nil {
		log.Warn().Err(err).Str("file", l.path).
			Msg("cannot record the key resets counted (AUTH_STATE_DIR): a reset followed by a restart may go uncounted, or be counted twice")
	}
}
