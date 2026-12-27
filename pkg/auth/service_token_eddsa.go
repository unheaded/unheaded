// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package auth

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"unheaded/pkg/auth/internal/once"
)

const (
	// EdDSAServiceTokenTTL is the lifetime of a minted service token.
	EdDSAServiceTokenTTL = 5 * time.Minute
	// serviceTokenRefresh is how long before exp a cached token is replaced.
	serviceTokenRefresh = 30 * time.Second
	// maxMinterTargets bounds the per-target cache.
	maxMinterTargets = 256
)

// ServiceTokenMinter mints this service's own EdDSA tokens for the services
// it calls (ADR-103 §2): sub = this service, aud = the target, iss =
// EdDSAServiceIssuer, 5-minute lifetime. Tokens are cached per target and
// replaced 30 s before they expire. No token service sits in the request
// path. Safe for concurrent use.
type ServiceTokenMinter struct {
	name  string
	priv  ed25519.PrivateKey
	kid   string
	clock func() time.Time

	mu     sync.Mutex
	cache  map[string]mintedToken
	signed int // tokens signed, for the tests: one for each target while its token is good
}

// mintedToken is a token with its two times by the wall clock, which is what
// a receiver reads them by: a clock that was set, or a machine that slept,
// makes a token too old or too new while hardly any time passed here.
type mintedToken struct {
	token    string
	iat, exp time.Time
}

// good reports whether the token has more than serviceTokenRefresh left and
// was not minted in what is now the future.
func (c mintedToken) good(now time.Time) bool {
	return !now.Before(c.iat) && now.Before(c.exp.Add(-serviceTokenRefresh))
}

// NewServiceTokenMinter returns a minter for service name with its private
// key and that key's kid. A nil clock means time.Now.
func NewServiceTokenMinter(name string, priv ed25519.PrivateKey, kid string, clock func() time.Time) (*ServiceTokenMinter, error) {
	if !ValidKeyName(name) {
		return nil, fmt.Errorf("%w: %q", ErrBadKeyName, name)
	}
	if len(priv) != ed25519.PrivateKeySize {
		return nil, errors.New("auth: service token minter needs an Ed25519 private key")
	}
	pub, ok := priv.Public().(ed25519.PublicKey)
	if !ok || KeyID(pub) != kid {
		return nil, errors.New("auth: service token minter: kid does not name this key")
	}
	if clock == nil {
		clock = time.Now
	}
	return &ServiceTokenMinter{name: name, priv: priv, kid: kid, clock: clock, cache: make(map[string]mintedToken)}, nil
}

// LoadServiceTokenMinter gives the process's minter for the service's key
// file (checked as LoadPrivateKey checks it, so a group/other-readable file
// is refused).
//
// One process has one minter for a key file as its path is written
// (writtenPath): every caller gets the same one,
// so the private key is read once and there is one cache of tokens for each
// target. A service used to hold one for each client it built (the BFF, the
// Wotan client, a proxy), each with the key in memory and a token of its own
// for the same target.
//
// A key replaced on disk is seen as it was before: by a call made after the
// replacement, and never by a minter a caller already holds. Each call opens
// the file and looks at what it opened (size, time of change, inode); when
// that is not what the held minter was read from, the key is read again and
// a new minter takes its place for later callers. A caller that loads its
// minter once at start keeps the old key until it restarts; one that loads
// at each use has the new key at its next use.
//
// name is the identity the key mints as. A second name on one key file is
// refused: it is a fault in the program, not in a setting.
func LoadServiceTokenMinter(name, keyFile string) (*ServiceTokenMinter, error) {
	f, st, err := openPrivateKey(keyFile)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }() // read-only
	stamp := fileStamp{size: st.Size(), mtime: st.ModTime(), ino: inodeOf(st)}
	destination := writtenPath(keyFile)
	keyMinters.mu.Lock()
	defer keyMinters.mu.Unlock()
	held := keyMinters.held[destination]
	if held != nil {
		if held.minter.name != name {
			return nil, fmt.Errorf("auth: service key %s mints as %q in this process and is asked for as %q: one key is one identity; this is a fault in the program, which loads its key under two names", keyFile, held.minter.name, name)
		}
		if held.stamp == stamp {
			return held.minter, nil
		}
	}
	priv, kid, err := readPrivateKey(f, keyFile)
	if err != nil {
		return nil, err
	}
	m, err := NewServiceTokenMinter(name, priv, kid, nil)
	if err != nil {
		return nil, err
	}
	keyMinters.held[destination] = &heldMinter{minter: m, stamp: stamp}
	return m, nil
}

// heldMinter is a minter and the state of the key file it was read from.
type heldMinter struct {
	minter *ServiceTokenMinter
	stamp  fileStamp
}

// minterTable is the process's minters by key file.
type minterTable struct {
	mu   sync.Mutex
	held map[string]*heldMinter
}

func (t *minterTable) forget() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.held = map[string]*heldMinter{}
}

var keyMinters = func() *minterTable {
	t := &minterTable{held: map[string]*heldMinter{}}
	once.Register(t.forget)
	return t
}()

// Name returns the service name tokens are minted for (their sub).
func (m *ServiceTokenMinter) Name() string { return m.name }

// MintOption adds to a minted token.
type MintOption func(*mintOptions)

type mintOptions struct {
	actor      string
	actorRoles []string
	actorAMR   []string
	actorAuth  int64
	fresh      bool
}

// maxActorList bounds the act claim's roles and amr lists.
const maxActorList = 16

// maxActorLen bounds the act claim's sub.
const maxActorLen = 128

// WithActor signs sub into the token as the RFC 8693 "act" claim: the user
// this service calls for (a BFF on behalf of its logged-in user, ADR-103
// §4). The receiver sees it as Identity.Extra["act"]; the token's own
// subject and roles stay the calling service's.
func WithActor(sub string) MintOption {
	return func(o *mintOptions) { o.actor = sub }
}

// WithActorFactors adds the user's roles and amr to the act claim (with
// WithActor; alone it does nothing). The receiver sees them as
// Identity.Extra["act_roles"] and ["act_amr"], comma-joined. They grant
// nothing by themselves: a receiver acts on them only for callers it names
// (S-KEY-GATE Step 137).
func WithActorFactors(roles, amr []string) MintOption {
	return func(o *mintOptions) {
		o.actorRoles = append([]string(nil), roles...)
		o.actorAMR = append([]string(nil), amr...)
	}
}

// WithActorAuthTime adds when the user logged in (Unix seconds) to the act
// claim, as Identity.Extra["act_auth_time"]. 0 is unknown: nothing is said.
func WithActorAuthTime(at int64) MintOption {
	return func(o *mintOptions) { o.actorAuth = max(at, 0) }
}

// Fresh mints a new token with its whole lifetime ahead of it, instead of
// the cached one, which may be within serviceTokenRefresh of its end. For a
// token this service does not spend itself: a login front hands one to the
// app behind it, which presents it later in the same request. The cache is
// neither read nor written.
func Fresh() MintOption {
	return func(o *mintOptions) { o.fresh = true }
}

// validActorList: at most maxActorList names, each a valid actor string
// without a comma (the receiver joins them with commas).
func validActorList(l []string) bool {
	if len(l) > maxActorList {
		return false
	}
	for _, s := range l {
		if !validActor(s) || strings.ContainsRune(s, ',') {
			return false
		}
	}
	return true
}

func validActor(s string) bool {
	if s == "" || len(s) > maxActorLen {
		return false
	}
	for _, r := range s {
		if r < 0x21 || r == 0x7f {
			return false
		}
	}
	return true
}

// Mint returns a token for target, from the cache while it has more than
// 30 s left. Tokens with an actor are cached per (target, actor).
func (m *ServiceTokenMinter) Mint(target string, opts ...MintOption) (string, error) {
	if target == "" {
		return "", errors.New("auth: Mint: empty target")
	}
	var o mintOptions
	for _, f := range opts {
		f(&o)
	}
	key := target
	var act *Actor
	if o.actor != "" {
		if !validActor(o.actor) {
			return "", fmt.Errorf("auth: Mint: actor must be 1-%d printable characters without spaces", maxActorLen)
		}
		if !validActorList(o.actorRoles) || !validActorList(o.actorAMR) {
			return "", fmt.Errorf("auth: Mint: actor roles and amr: at most %d names, printable, no spaces or commas", maxActorList)
		}
		key = target + "\x00" + o.actor + "\x00" + strings.Join(o.actorRoles, ",") + "\x00" + strings.Join(o.actorAMR, ",") + "\x00" + strconv.FormatInt(o.actorAuth, 10)
		act = &Actor{Sub: o.actor, Roles: o.actorRoles, Amr: o.actorAMR, AuthTime: o.actorAuth}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	// The wall clock alone, and read here: read before the wait for the lock,
	// it could be older than the token another caller made meanwhile.
	now := m.clock().Round(0)
	if c, ok := m.cache[key]; ok && !o.fresh && c.good(now) {
		return c.token, nil
	}
	exp := now.Add(EdDSAServiceTokenTTL)
	m.signed++
	tok, err := SignEdDSA(m.priv, m.kid, &JWTClaims{
		Sub:   m.name,
		Iss:   EdDSAServiceIssuer,
		Aud:   target,
		Iat:   now.Unix(),
		Exp:   exp.Unix(),
		Roles: []string{RoleService},
		Act:   act,
	})
	if err != nil {
		return "", err
	}
	if o.fresh {
		return tok, nil
	}
	if len(m.cache) >= maxMinterTargets {
		for k, c := range m.cache {
			if !now.Before(c.exp) {
				delete(m.cache, k)
			}
		}
		if len(m.cache) >= maxMinterTargets {
			m.cache = make(map[string]mintedToken)
		}
	}
	m.cache[key] = mintedToken{token: tok, iat: now, exp: exp}
	return tok, nil
}

// AuthorizationHeader returns "Bearer <token>" for target.
func (m *ServiceTokenMinter) AuthorizationHeader(target string, opts ...MintOption) (string, error) {
	tok, err := m.Mint(target, opts...)
	if err != nil {
		return "", err
	}
	return "Bearer " + tok, nil
}
