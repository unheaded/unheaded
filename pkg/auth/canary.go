// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package auth

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"unheaded/pkg/httputil"
	"unheaded/pkg/metrics/auto"
	"unheaded/pkg/metrics/prom"
)

// Canary keys (ADR-154): uhk_ keys that a decoy plants and nobody is ever
// given. Every service refuses one exactly as it refuses a key nobody has,
// so whoever holds it learns nothing, and reports its use at once: who it
// was presented to, where, from which address; never the key. The file
// (AUTH_CANARY_FILE) holds one hex SHA-256 a line, as `honeypot` writes them
// beside each planted key; it is checked before any authenticator, so it
// works with every key store and with none.

// DefaultCanaryFile is where a host keeps the canaries' hashes.
const DefaultCanaryFile = "/etc/unheaded/auth/canary.sha256"

// AuditCanaryUsed is the audit event of a canary presented.
const AuditCanaryUsed = "auth.canary_used"

const (
	canaryRecheck  = 10 * time.Second
	maxCanaryBytes = 64 << 10
	canaryKeyLen   = len(APIKeyPrefix) + apiKeyBodyLen
)

var canaryUsed = auto.NewCounterVec(prom.CounterOpts{
	Name: "unheaded_auth_canary_used_total",
	Help: "Requests that presented a canary key (ADR-154). Each is refused like an unknown key.",
}, []string{"service"})

type canarySet struct {
	path string

	mu      sync.Mutex
	reads   int // times the file was read or looked at, for the tests
	hashes  map[[sha256.Size]byte]struct{}
	seen    os.FileInfo // the file the hashes were read from, as it was then
	checked time.Time
}

// canarySets is the process's canary files: one set and one recheck for a
// file, for every road that guards with it.
var canarySets = newShared[*canarySet]("canary file")

// loadCanaries gives the process's set for path, reading the file. A missing
// file is no canaries (logged once); a malformed one is an error the service
// refuses to start on, for the first caller and for every later one: each
// call reads the file as it is, as it did when each road had its own set.
// With no path there is nothing to share and nothing to read.
func loadCanaries(path string) (*canarySet, error) {
	if path == "" {
		return &canarySet{hashes: map[[sha256.Size]byte]struct{}{}}, nil
	}
	s, built, err := canarySets.get(writtenPath(path), "", "", func() (*canarySet, error) {
		s := &canarySet{path: path, hashes: map[[sha256.Size]byte]struct{}{}}
		if err := s.read(true); err != nil {
			return nil, err
		}
		return s, nil
	})
	if err != nil || built {
		return s, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s, s.read(false)
}

// read loads the file into the set. s.mu is held, or s is not shared yet.
func (s *canarySet) read(first bool) error {
	s.reads++
	h, seen, err := readCanaryFile(s.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if first {
			log.Info().Str("file", s.path).Msg("auth: no canary file; no canary keys are watched for")
		}
	case err != nil:
		return fmt.Errorf("auth: AUTH_CANARY_FILE: %w", err)
	default:
		s.hashes, s.seen = h, seen
	}
	s.checked = time.Now()
	return nil
}

func readCanaryFile(path string) (map[[sha256.Size]byte]struct{}, os.FileInfo, error) {
	f, err := os.Open(path) // #nosec G304 -- the operator names the file
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	data, err := io.ReadAll(io.LimitReader(f, maxCanaryBytes+1))
	if err != nil {
		return nil, nil, err
	}
	if len(data) > maxCanaryBytes {
		return nil, nil, fmt.Errorf("%s is over %d bytes", path, maxCanaryBytes)
	}
	out := map[[sha256.Size]byte]struct{}{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		b, err := hex.DecodeString(line)
		if err != nil || len(b) != sha256.Size || line != strings.ToLower(line) {
			return nil, nil, fmt.Errorf("%s:%d: not a lower-case hex SHA-256", path, n)
		}
		out[[sha256.Size]byte(b)] = struct{}{}
	}
	if err := sc.Err(); err != nil {
		return nil, nil, err
	}
	return out, st, nil
}

// refresh rereads the file when it changed, at most every canaryRecheck. A
// file that went bad keeps the last good set: a typo must not blind every
// service, nor stop one.
func (s *canarySet) refresh() {
	if s.path == "" || time.Since(s.checked) < canaryRecheck {
		return
	}
	s.checked = time.Now()
	s.reads++
	st, err := os.Stat(s.path)
	if err != nil || s.unchanged(st) {
		return
	}
	h, seen, err := readCanaryFile(s.path)
	if err != nil {
		log.Error().Err(err).Msg("auth: canary file unreadable; keeping the last good set")
		return
	}
	s.hashes, s.seen = h, seen
}

// unchanged reports whether the file at the path is the one the hashes were
// read from, untouched: the same file, of the same size and time. The time
// alone is not enough: a path that leads to another file now (a link that
// was moved, a file renamed into place) can hold one written in the same
// tick of the clock.
func (s *canarySet) unchanged(now os.FileInfo) bool {
	return s.seen != nil && os.SameFile(now, s.seen) && now.Size() == s.seen.Size() && now.ModTime().Equal(s.seen.ModTime())
}

// match says whether r presents a canary anywhere a key can be: any header,
// or the query.
func (s *canarySet) match(r *http.Request) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	if len(s.hashes) == 0 {
		return false
	}
	for _, vs := range r.Header {
		for _, v := range vs {
			if s.in(v) {
				return true
			}
		}
	}
	return r.URL != nil && s.in(r.URL.RawQuery)
}

// in looks at every uhk_-shaped run in v.
func (s *canarySet) in(v string) bool {
	for {
		i := strings.Index(v, APIKeyPrefix)
		if i < 0 {
			return false
		}
		v = v[i:]
		if len(v) >= canaryKeyLen {
			if _, ok := s.hashes[sha256.Sum256([]byte(v[:canaryKeyLen]))]; ok {
				return true
			}
		}
		v = v[len(APIKeyPrefix):]
	}
}

// canaryGuard refuses a canary before the authenticators it guards see it.
type canaryGuard struct {
	Authenticator
	set     *canarySet
	service string
	proxies httputil.Proxies
	audit   func(AuditEvent)
}

// newCanaryGuard makes the guard, and its counter at 0: a counter that first
// exists when a canary is used looks, after a restart, like the one from
// before it, and CanaryKeyUsed could miss the second use.
func newCanaryGuard(a Authenticator, set *canarySet, service string, proxies httputil.Proxies, audit func(AuditEvent)) canaryGuard {
	canaryUsed.WithLabelValues(service)
	return canaryGuard{Authenticator: a, set: set, service: service, proxies: proxies, audit: audit}
}

// canaryRecordedKey marks a request whose canary NewServiceChain has already
// counted and audited, so the guard further in refuses it without counting
// it twice.
type canaryRecordedKey struct{}

// recordCanary counts and audits one request that presented a canary key.
func recordCanary(r *http.Request, service string, proxies httputil.Proxies, audit func(AuditEvent)) {
	canaryUsed.WithLabelValues(service).Inc()
	e := requestEvent(r, proxies)
	e.EventType, e.Result, e.Reason = AuditCanaryUsed, "denied", "canary key presented"
	if r.Method != auditMethodGRPC {
		e.Status = http.StatusUnauthorized
	}
	audit(e)
}

// Authenticate implements Authenticator.
func (g canaryGuard) Authenticate(ctx context.Context, r *http.Request) (*Identity, error) {
	if g.set.match(r) {
		if recorded, _ := r.Context().Value(canaryRecordedKey{}).(bool); !recorded {
			recordCanary(r, g.service, g.proxies, g.audit)
		}
		return nil, fmt.Errorf("%w: invalid API key", ErrUnauthenticated)
	}
	return g.Authenticator.Authenticate(ctx, r)
}
