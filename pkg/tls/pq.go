// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package tls

import (
	"crypto/tls"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"unheaded/pkg/cryptopolicy"
	_ "unheaded/pkg/tls/aes256" // AES-256 first on TLS 1.3, for every process that uses these profiles
)

// Key-exchange profiles (ADR-105 decision 1, moved to CNSA 2.0 by ADR-159
// rulings 1 and 2). ML-KEM exists only in TLS 1.3, so every profile floors
// at 1.3. The groups come from the crypto policy (pkg/cryptopolicy), whose
// floor is in code; a host's file can only remove one.
//
//   - Strict: a link whose two ends are the Kingdom's own Go binaries.
//     SecP384r1MLKEM1024 (the hybrid, preferred) or pure MLKEM1024, nothing
//     else, and TLS_AES_256_GCM_SHA384. A peer without one of the groups
//     fails the handshake; so does any other suite.
//   - Browser: a listener a browser or a third-party tool reaches. The 1024
//     groups, and X25519MLKEM768 because browsers offer no 1024 group yet.
//     A classical-only client fails the handshake. A client that offers a
//     1024 group gets one even when it would rather use 768: that choice is
//     made where the listener is built (NewListener), because Go ignores
//     the order of CurvePreferences.
//
// Both raise a weaker version floor. Put over each other, the last one
// decides the groups. A dated
// exception in the policy (wiki/Crypto-Policy.md) adds its one group to a
// profile until its date.

// MLKEM1024 is crypto/tls's MLKEM1024 (IANA 0x0202). The standard library's
// name needs go1.27 under vet while go.mod says 1.26; pq_go127_test.go holds
// the two together.
const MLKEM1024 = tls.CurveID(0x0202)

const (
	// ProfileStrict and ProfileBrowser are the values of
	// UNHEADED_TLS_PROFILE and the names in refusals and metrics.
	ProfileStrict  = "strict"
	ProfileBrowser = "browser"
)

// groupIDs maps the names a policy uses (what Go prints) to group ids: the
// floor's groups and the ones an exception may name.
var groupIDs = map[string]tls.CurveID{
	"SecP384r1MLKEM1024": tls.SecP384r1MLKEM1024,
	"MLKEM1024":          MLKEM1024,
	"X25519MLKEM768":     tls.X25519MLKEM768,
	"SecP256r1MLKEM768":  tls.SecP256r1MLKEM768,
	"X25519":             tls.X25519,
	"CurveP256":          tls.CurveP256,
	"CurveP384":          tls.CurveP384,
	"CurveP521":          tls.CurveP521,
}

var policyPtr atomic.Pointer[cryptopolicy.Policy]

// policy is the process's crypto policy: the one UsePolicy gave, else
// cryptopolicy.Process (the file the environment names, else the shipped
// one; a file that does not load stops the process, S-CNSA-NOW Step 23).
func policy() *cryptopolicy.Policy {
	if p := policyPtr.Load(); p != nil {
		return p
	}
	return cryptopolicy.Process()
}

// UsePolicy makes p the policy the profiles read from now on. It is for a
// binary that loads its own and for tests; configs made earlier keep the
// groups they were given.
func UsePolicy(p *cryptopolicy.Policy) {
	if p != nil {
		policyPtr.Store(p)
	}
}

// groups returns link's allowed groups, then the groups of its running
// exceptions, preferred first. The slice is fresh.
func groups(link string, now time.Time) []tls.CurveID {
	p := policy()
	var out []tls.CurveID
	for _, name := range p.Links[link].Groups {
		if id, ok := groupIDs[name]; ok {
			out = append(out, id)
		}
	}
	// Exceptions wait for a third party's client. A Strict link has none:
	// both ends are the Kingdom's own, so there is nobody to wait for.
	if link != cryptopolicy.LinkBrowser {
		return out
	}
	for _, id := range exceptedGroups(p, link, now) {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// exceptedGroups are the groups link's running exceptions name.
func exceptedGroups(p *cryptopolicy.Policy, link string, now time.Time) []tls.CurveID {
	var out []tls.CurveID
	for _, e := range p.Exceptions {
		if id, ok := groupIDs[e.What]; ok && e.Link == link && !e.Until.Over(now) {
			out = append(out, id)
		}
	}
	return out
}

// StrictKEX returns the Strict profile's groups, preferred first. The slice
// is fresh on every call.
func StrictKEX() []tls.CurveID { return groups(cryptopolicy.LinkStrict, time.Now()) }

// BrowserKEX returns the Browser profile's groups, preferred first. The
// slice is fresh on every call.
func BrowserKEX() []tls.CurveID { return groups(cryptopolicy.LinkBrowser, time.Now()) }

// IsHybrid reports whether id is a hybrid (classical + ML-KEM) group. A pure
// ML-KEM group is post-quantum but not hybrid, and returns false.
func IsHybrid(id tls.CurveID) bool {
	switch id {
	case tls.X25519MLKEM768, tls.SecP256r1MLKEM768, tls.SecP384r1MLKEM1024:
		return true
	}
	return false
}

// IsCNSA reports whether id is one of CNSA 2.0's key-exchange groups: the
// ML-KEM-1024 hybrid or pure ML-KEM-1024.
func IsCNSA(id tls.CurveID) bool { return id == tls.SecP384r1MLKEM1024 || id == MLKEM1024 }

// ApplyStrict sets the Strict profile on cfg and returns it. A nil cfg gets
// a new Config. Set ClientAuth on cfg, before or after, and not on a clone of
// it: the counters tell a server's connection from a client's by it.
func ApplyStrict(cfg *tls.Config) *tls.Config {
	cfg = floor13(cfg)
	cfg.CurvePreferences = StrictKEX()
	requireStrictSuite(cfg)
	observe(cfg, cryptopolicy.LinkStrict)
	return cfg
}

// requireStrictSuite makes cfg refuse a connection whose cipher suite the
// policy does not allow on strict links (TLS_AES_256_GCM_SHA384), then
// asks the VerifyConnection the caller had. Go's TLS 1.3 offers no way to
// choose the suite, so AES-256 comes first only through pkg/tls/aes256's
// reorder of an internal list; this check is public API and does not
// depend on it, so a Go release that undoes the reorder fails handshakes
// here instead of quietly settling on AES-128 (ADR-159 ruling 3).
func requireStrictSuite(cfg *tls.Config) {
	prev := cfg.VerifyConnection
	cfg.VerifyConnection = func(cs tls.ConnectionState) error {
		if err := strictSuite(cs.CipherSuite, time.Now()); err != nil {
			report(Refusal{Profile: ProfileStrict, Reason: reasonSuite, Suite: cs.CipherSuite})
			return err
		}
		if prev != nil {
			return prev(cs)
		}
		return nil
	}
}

// strictSuite is nil when suite may be used on a strict link now: it is in
// the policy, or under a running exception (for the days of a rollout,
// when a new client still meets a server built before the reorder).
func strictSuite(suite uint16, now time.Time) error {
	p := policy()
	name := tls.CipherSuiteName(suite)
	allowed := p.Links[cryptopolicy.LinkStrict].Suites
	if slices.Contains(allowed, name) {
		return nil
	}
	if _, ok := p.Exception(name, cryptopolicy.LinkStrict, now); ok {
		return nil
	}
	return fmt.Errorf("tls: %s was negotiated on a strict link; the crypto policy allows %s (ADR-159)", name, strings.Join(allowed, ", "))
}

// ApplyBrowser sets the Browser profile on cfg and returns it: TLS 1.3 and
// the browser groups, so a classical-only peer fails the handshake. A nil
// cfg gets a new Config. On a listener, serve through this package (Serve,
// ListenAndServe or NewListener) so that a client able to use a 1024 group
// is given one.
func ApplyBrowser(cfg *tls.Config) *tls.Config {
	cfg = floor13(cfg)
	cfg.CurvePreferences = BrowserKEX()
	observe(cfg, cryptopolicy.LinkBrowser)
	return cfg
}

// ApplyPreferred is ApplyBrowser under its name from ADR-105. It no longer
// leaves Go's default list: a classical-only peer is refused (ADR-159
// ruling 2).
//
// Deprecated: new code says ApplyBrowser.
func ApplyPreferred(cfg *tls.Config) *tls.Config { return ApplyBrowser(cfg) }

// ApplyOutbound is for a client of somebody else's server, or of one that
// may be (LXD's API, an OIDC provider): cfg keeps its own version floor,
// raised to TLS 1.2 if it was lower (ADR-105 decision 2), and offers Go's
// default groups, hybrids first with a classical fallback, because their
// server chooses. What they choose is counted, below the policy or not, and
// never refused. A nil cfg gets a new Config.
func ApplyOutbound(cfg *tls.Config) *tls.Config {
	if cfg == nil {
		cfg = new(tls.Config)
	}
	if cfg.MinVersion < tls.VersionTLS12 {
		cfg.MinVersion = tls.VersionTLS12
	}
	if cfg.MaxVersion != 0 && cfg.MaxVersion < cfg.MinVersion {
		cfg.MaxVersion = cfg.MinVersion
	}
	cfg.CurvePreferences = nil
	observe(cfg, cryptopolicy.LinkOutbound)
	return cfg
}

// floor13 raises MinVersion to TLS 1.3 and lifts a MaxVersion cap below it
// (a cap below 1.3 would rule out ML-KEM, or every handshake).
func floor13(cfg *tls.Config) *tls.Config {
	if cfg == nil {
		cfg = &tls.Config{MinVersion: tls.VersionTLS13}
	}
	if cfg.MinVersion < tls.VersionTLS13 {
		cfg.MinVersion = tls.VersionTLS13
	}
	if cfg.MaxVersion != 0 && cfg.MaxVersion < tls.VersionTLS13 {
		cfg.MaxVersion = tls.VersionTLS13
	}
	return cfg
}
