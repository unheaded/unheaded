// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package main

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Login throttling. A (username, source address) pair that failed
// limits.PerPair times within limits.Window gets 429 until the oldest
// of those failures leaves the window; so does a source address with
// limits.PerSource failures across any usernames (spraying). There is
// no per-username lock across addresses: anyone could then lock any user
// out. Locked attempts never reach argon2id, so they cost nothing.
//
// Behind a backend-for-frontend the source is that backend, so these locks
// fall on all its clients together. Each login front holds a client address
// to budgets that, summed over the fronts sharing a source, stay under these
// limits, so one client address cannot reach them. Several together can. The
// issuer takes no forwarded address.
const (
	defaultLockoutWindow = 10 * time.Minute
	// Above the summed budgets of every login front on a host, which share
	// one source address: the dashboard, the board, the wiki, Tyrin and the
	// Zhen UI at 2+2+2+2+3 = 11 and 6+6+6+6+5 = 29. 10 and 25 until
	// 2026-12-07, when Tyrin made a fifth front (Stevie, ask 42: raise them
	// and let the host set them, lockout.conf below).
	// TestLoginFronts_BudgetsFitTheIssuerLockout counts the fronts from the
	// source and fails when a new one makes the sums reach these.
	defaultFailuresPerPair   = 12
	defaultFailuresPerSource = 30
	// maxTrackedKeys bounds memory under a flood of distinct addresses.
	maxTrackedKeys = 10000
	// evictBatch is the room made each time the table is full: under a flood
	// the table is gone through once in fifty attempts at most, not at each.
	evictBatch = 100

	// DefaultLockoutFile is where a host sets the limits (AUTH_LOCKOUT_FILE).
	DefaultLockoutFile = "/etc/unheaded/auth/lockout.conf"
	maxLockoutFile     = 4 << 10
)

// lockoutFileOwner is the uid the lockout file must belong to: root. Tests,
// which cannot make a root-owned file, set their own.
var lockoutFileOwner uint32

// lockoutLimits are the issuer's three numbers.
type lockoutLimits struct {
	PerPair, PerSource int
	Window             time.Duration
}

func lockoutOrDefault(l lockoutLimits) lockoutLimits {
	if l == (lockoutLimits{}) {
		return defaultLockoutLimits()
	}
	return l
}

func defaultLockoutLimits() lockoutLimits {
	return lockoutLimits{defaultFailuresPerPair, defaultFailuresPerSource, defaultLockoutWindow}
}

// loadLockoutLimits reads the host's lockout file: lines of key=value,
// "#" comments, keys pair_failures, source_failures and window. No file
// means the defaults. A file that is not root's and writable by root alone
// is refused, and so is any key or value out of bounds: the issuer does not
// start on limits someone else could have set.
func loadLockoutLimits(path string) (lockoutLimits, error) {
	l := defaultLockoutLimits()
	dir, err := os.OpenRoot(filepath.Dir(path))
	if errors.Is(err, fs.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return l, err
	}
	defer func() { _ = dir.Close() }()
	name := filepath.Base(path)
	if li, err := dir.Lstat(name); errors.Is(err, fs.ErrNotExist) {
		return l, nil
	} else if err != nil {
		return l, err
	} else if !li.Mode().IsRegular() {
		return l, fmt.Errorf("lockout file %s: not a regular file", path)
	}
	f, err := dir.Open(name)
	if err != nil {
		return l, err
	}
	defer func() { _ = f.Close() }()
	// Owner and mode of the file opened, not of the name: no window between
	// the check and the read.
	fi, err := f.Stat()
	if err != nil {
		return l, err
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return l, fmt.Errorf("lockout file %s: mode %v, writable by group or others; want root-only writes (0644 or 0600)", path, fi.Mode().Perm())
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || st.Uid != lockoutFileOwner {
		return l, fmt.Errorf("lockout file %s: not owned by root", path)
	}
	if fi.Size() > maxLockoutFile {
		return l, fmt.Errorf("lockout file %s: over %d bytes", path, maxLockoutFile)
	}
	seen := map[string]bool{}
	s := bufio.NewScanner(f)
	for n := 1; s.Scan(); n++ {
		line := strings.TrimSpace(s.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if !ok || seen[k] {
			return l, fmt.Errorf("lockout file %s line %d: want one key=value per key", path, n)
		}
		seen[k] = true
		switch k {
		case "pair_failures", "source_failures":
			i, err := strconv.Atoi(v)
			if err != nil || i < 3 || i > 1000 {
				return l, fmt.Errorf("lockout file %s line %d: %s %q: want a whole number from 3 to 1000", path, n, k, v)
			}
			if k == "pair_failures" {
				l.PerPair = i
			} else {
				l.PerSource = i
			}
		case "window":
			d, err := time.ParseDuration(v)
			if err != nil || d < time.Minute || d > 24*time.Hour {
				return l, fmt.Errorf("lockout file %s line %d: window %q: want a duration from 1m to 24h", path, n, v)
			}
			l.Window = d
		default:
			return l, fmt.Errorf("lockout file %s line %d: unknown key %q (pair_failures, source_failures, window)", path, n, k)
		}
	}
	if err := s.Err(); err != nil {
		return l, err
	}
	if l.PerSource < l.PerPair {
		return l, fmt.Errorf("lockout file %s: source_failures %d under pair_failures %d", path, l.PerSource, l.PerPair)
	}
	return l, nil
}

type lockout struct {
	mu     sync.Mutex
	now    func() time.Time
	limits lockoutLimits
	fail   map[string][]time.Time // key -> failure times within the window, oldest first
}

func newLockout(now func() time.Time, limits lockoutLimits) *lockout {
	return &lockout{now: now, limits: limits, fail: make(map[string][]time.Time)}
}

func pairKey(user, src string) string { return "p\x00" + user + "\x00" + src }
func sourceKey(src string) string     { return "s\x00" + src }

// recent drops failures older than the window and returns what is left.
// Caller holds mu.
func (l *lockout) recent(key string, now time.Time) []time.Time {
	ts := l.fail[key]
	i := 0
	for i < len(ts) && now.Sub(ts[i]) >= l.limits.Window {
		i++
	}
	ts = ts[i:]
	if len(ts) == 0 {
		delete(l.fail, key)
		return nil
	}
	l.fail[key] = ts
	return ts
}

// begin admits an attempt or reports the lockout and how long it lasts. An
// admitted attempt is charged as a failure now, before the slow hash, so
// attempts in flight count and a burst gets no more guesses than a sequence
// would. success or abandon takes the charge back.
func (l *lockout) begin(user, src string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	limits := []struct {
		key string
		max int
	}{{pairKey(user, src), l.limits.PerPair}, {sourceKey(src), l.limits.PerSource}}
	var wait time.Duration
	for _, k := range limits {
		ts := l.recent(k.key, now)
		if len(ts) >= k.max {
			// Unlocked once enough of the oldest failures have aged out.
			until := ts[len(ts)-k.max].Add(l.limits.Window).Sub(now)
			if until > wait {
				wait = until
			}
		}
	}
	if wait > 0 {
		return true, wait
	}
	for _, k := range limits {
		l.fail[k.key] = append(l.recent(k.key, now), now)
	}
	// After the charge, so that this attempt's own two counts are the newest.
	if len(l.fail) > maxTrackedKeys {
		l.evict(now)
	}
	return false, 0
}

// dropNewest takes back one charge. Caller holds mu.
func (l *lockout) dropNewest(key string) {
	switch ts := l.fail[key]; len(ts) {
	case 0:
	case 1:
		delete(l.fail, key)
	default:
		l.fail[key] = ts[:len(ts)-1]
	}
}

// success clears the pair and takes back this attempt's charge on the
// source, but no more: an attacker with one valid account must not reset its
// spraying count by logging in.
func (l *lockout) success(user, src string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.fail, pairKey(user, src))
	l.dropNewest(sourceKey(src))
}

// abandon takes back the charge of an attempt that checked no password.
func (l *lockout) abandon(user, src string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.dropNewest(pairKey(user, src))
	l.dropNewest(sourceKey(src))
}

// limitOf is the failures that lock key.
func (l *lockout) limitOf(key string) int {
	if strings.HasPrefix(key, sourceKey("")) {
		return l.limits.PerSource
	}
	return l.limits.PerPair
}

// evict drops expired entries, then, if the table is still over its bound,
// makes room for evictBatch more: counts under their limit first, the ones
// whose last failure is longest ago before the others, and only when there
// are none left the lockouts, the ones that end first before the others.
// Caller holds mu.
func (l *lockout) evict(now time.Time) {
	type entry struct {
		key    string
		locked bool
		at     time.Time
	}
	all := make([]entry, 0, len(l.fail))
	for k := range l.fail {
		ts := l.recent(k, now)
		if len(ts) == 0 {
			continue
		}
		e := entry{key: k, at: ts[len(ts)-1]}
		if limit := l.limitOf(k); len(ts) >= limit {
			e.locked, e.at = true, ts[len(ts)-limit]
		}
		all = append(all, e)
	}
	if len(all) <= maxTrackedKeys {
		return
	}
	slices.SortFunc(all, func(a, b entry) int {
		if a.locked != b.locked {
			if a.locked {
				return 1
			}
			return -1
		}
		return a.at.Compare(b.at)
	})
	for _, e := range all[:len(all)-maxTrackedKeys+evictBatch] {
		delete(l.fail, e.key)
	}
}
