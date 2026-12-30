// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tls

import (
	"crypto/tls"
	"errors"
	stdlog "log"
	"net"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"unheaded/pkg/cryptopolicy"
)

// Where a listener is made (S-CNSA-NOW Phase 2, ADR-159 ruling 2).
//
// Go's TLS server ignores the order of CurvePreferences: among the groups
// both sides have it takes a post-quantum one the client sent a key share
// for. A Go client offers X25519MLKEM768 first, so on a Browser listener it
// would get 768 although it can do the ML-KEM-1024 hybrid. The only place
// to decide per client is GetConfigForClient, and the config that hook
// returns must be the listener's own: net/http and gRPC add ALPN protocols
// and certificates to a private copy of the config they are given, so a
// hook that copied the caller's config would answer without "h2". That is
// why the hook is installed here, on the copy this package hands to
// crypto/tls, and not by ApplyBrowser.

// Refusal is a handshake this end refused because of the crypto policy.
type Refusal struct {
	// Profile is ProfileStrict or ProfileBrowser.
	Profile string
	// Reason is "no_allowed_group" or "version" (a client hello nothing
	// allowed could serve), or "suite" (a strict link that settled on a
	// cipher suite the policy does not allow).
	Reason string
	// Remote is the client's address, if the connection has one.
	Remote net.Addr
	// Offered are the groups the client listed.
	Offered []tls.CurveID
	// Suite is the refused suite, for Reason "suite".
	Suite uint16
}

var refusalHook atomic.Pointer[func(Refusal)]

// OnRefusal makes fn see every refusal too, after it was counted and logged
// (observe.go), and returns a function that puts the previous one back. fn
// must not block: it runs inside the handshake.
func OnRefusal(fn func(Refusal)) (restore func()) {
	var prev *func(Refusal)
	if fn == nil {
		prev = refusalHook.Swap(nil)
	} else {
		prev = refusalHook.Swap(&fn)
	}
	return func() { refusalHook.Store(prev) }
}

func reportRefusal(profile, reason string, chi *tls.ClientHelloInfo) {
	r := Refusal{Profile: profile, Reason: reason, Offered: slices.Clone(chi.SupportedCurves)}
	if chi.Conn != nil {
		r.Remote = chi.Conn.RemoteAddr()
	}
	report(r)
}

// report counts, logs and hands on a refusal; none of it can change the
// handshake's outcome.
func report(r Refusal) {
	guarded(func() { refused(r, time.Now) })
	if fn := refusalHook.Load(); fn != nil {
		guarded(func() { (*fn)(r) })
	}
}

// profileOf names the profile a group list is: Strict when every group is
// an ML-KEM-1024 one, Browser otherwise, "" for a config with no list
// (not one of this package's).
func profileOf(list []tls.CurveID) string {
	if len(list) == 0 {
		return ""
	}
	for _, g := range list {
		if !IsCNSA(g) {
			return ProfileBrowser
		}
	}
	return ProfileStrict
}

// allowedNow is list without the groups the policy no longer allows on the
// profile's class of link: a Browser group stays while it is in the policy
// or under a running exception, so an exception ends on its date even in a
// process started before it.
func allowedNow(list []tls.CurveID, profile string, now time.Time) []tls.CurveID {
	if profile != ProfileBrowser {
		return list
	}
	ok := groups(cryptopolicy.LinkBrowser, now)
	// The ML-KEM-1024 groups are the floor of every profile.
	out := make([]tls.CurveID, 0, len(list))
	for _, g := range list {
		if IsCNSA(g) || slices.Contains(ok, g) {
			out = append(out, g)
		}
	}
	return out
}

func cnsaOnly(list []tls.CurveID) []tls.CurveID {
	var out []tls.CurveID
	for _, g := range list {
		if IsCNSA(g) {
			out = append(out, g)
		}
	}
	return out
}

func sameGroups(a, b []tls.CurveID) bool {
	if len(a) != len(b) {
		return false
	}
	for _, g := range a {
		if !slices.Contains(b, g) {
			return false
		}
	}
	return true
}

// NewListener is tls.NewListener for a config that has one of this
// package's profiles: it serves cfg's own copy, and decides per client
// hello which of the profile's groups are on offer. A client that lists an
// ML-KEM-1024 group is offered only those; a hello no allowed group can
// serve is reported (OnRefusal) and fails with the standard library's
// handshake_failure, or with internal_error when the config has no allowed
// group left at all. A GetConfigForClient cfg already has is asked first
// and what it returns is held to the same rule. cfg must be complete when
// this is called (certificates, NextProtos): later changes to it are not
// seen. A config without a profile is served as it is.
func NewListener(inner net.Listener, cfg *tls.Config) net.Listener {
	live := cfg.Clone()
	profile := profileOf(live.CurvePreferences)
	if profile == "" {
		return watch(tls.NewListener(inner, live), live)
	}
	noteServer(live, inner.Addr().String())
	caller := live.GetConfigForClient
	// One restricted copy serves every client that can do ML-KEM-1024.
	restricted := sync.OnceValue(func() *tls.Config {
		c := live.Clone()
		c.CurvePreferences = cnsaOnly(live.CurvePreferences)
		return c
	})
	live.GetConfigForClient = func(chi *tls.ClientHelloInfo) (*tls.Config, error) {
		base, own := live, true
		if caller != nil {
			c, err := caller(chi)
			if err != nil {
				return nil, err
			}
			if c != nil {
				if c, err = hold(c, live.CurvePreferences, profile); err != nil {
					reportRefusal(profile, reasonGroup, chi)
					return nil, err
				}
				base, own = c, false
			}
		}
		allowed := allowedNow(base.CurvePreferences, profile, time.Now())
		want := allowed
		cnsa := false
		for _, g := range chi.SupportedCurves {
			cnsa = cnsa || (IsCNSA(g) && slices.Contains(allowed, g))
		}
		if reason := helloRefusal(chi, allowed); reason != "" {
			reportRefusal(profile, reason, chi)
		} else if cnsa {
			want = cnsaOnly(allowed)
		}
		switch {
		case sameGroups(want, base.CurvePreferences) && own:
			return nil, nil // the listener's own config, as it is
		case sameGroups(want, base.CurvePreferences):
			return base, nil
		case own && cnsa && sameGroups(allowed, live.CurvePreferences):
			return restricted(), nil
		}
		c := base.Clone()
		if len(want) == 0 {
			// Nothing is allowed any more (an exception ended), and that was
			// reported. An empty list would be Go's default one.
			return nil, errNoGroup
		}
		c.CurvePreferences = want
		return c, nil
	}
	return watch(tls.NewListener(inner, live), live)
}

var errNoGroup = errors.New("tls: the config chosen for this client has no key-exchange group this listener allows")

// hold is a copy of a config a caller's GetConfigForClient returned, held to
// the listener's groups, versions and suite: one without groups gets the
// listener's, one with groups keeps those of them the listener has too, so in
// these it can be stricter than the listener and never looser. The rest is
// the caller's, as crypto/tls has it: ClientAuth among it, which a returned
// config must set for itself.
func hold(c *tls.Config, groups []tls.CurveID, profile string) (*tls.Config, error) {
	c = c.Clone()
	both := slices.Clone(groups)
	if len(c.CurvePreferences) > 0 {
		both = slices.DeleteFunc(slices.Clone(c.CurvePreferences), func(g tls.CurveID) bool { return !slices.Contains(groups, g) })
	}
	if len(both) == 0 {
		return nil, errNoGroup
	}
	// The profile is the one the groups left make it, or the listener's when
	// that is the stricter.
	if profile == ProfileStrict || profileOf(both) == ProfileStrict {
		ApplyStrict(c)
	} else {
		ApplyBrowser(c)
	}
	c.CurvePreferences = both
	return c, nil
}

// httpProtocols is what net/http would serve on srv: HTTP/1.1, and HTTP/2
// unless the server turned it off.
func httpProtocols(srv *http.Server) (h1, h2 bool) {
	if srv.Protocols != nil {
		return srv.Protocols.HTTP1(), srv.Protocols.HTTP2()
	}
	if srv.TLSNextProto != nil {
		// net/http's rule: a non-nil map without "h2" turns HTTP/2 off.
		_, h2 = srv.TLSNextProto["h2"]
		return true, h2
	}
	return true, true
}

// servingConfig is what srv is served with, decided at its first listener and
// the same for every one after: nil for plain HTTP, else the config its TLS
// listeners copy. srv.TLSConfig itself says so only until srv first serves:
// net/http then gives a plain server a config of its own (HTTP/2's), so a
// second listener that looked again was wrapped in TLS with no certificate.
// The copy is ours, whatever net/http does with the server's own.
//
// net/http adds the ALPN names to a private copy of the config when it makes
// the listener itself; this package makes the listener, so it adds them to
// srv.TLSConfig (which also tells net/http to set HTTP/2 up).
func servingConfig(srv *http.Server) *tls.Config {
	servingMu.Lock()
	defer servingMu.Unlock()
	if cfg, ok := serving[srv]; ok {
		return cfg
	}
	var cfg *tls.Config
	if srv.TLSConfig != nil {
		h1, h2 := httpProtocols(srv)
		np := slices.Clone(srv.TLSConfig.NextProtos)
		if h2 && !slices.Contains(np, "h2") {
			np = append([]string{"h2"}, np...)
		}
		if h1 && !slices.Contains(np, "http/1.1") {
			np = append(np, "http/1.1")
		}
		srv.TLSConfig.NextProtos = np
		cfg = srv.TLSConfig.Clone()
		if srv.ErrorLog == nil {
			srv.ErrorLog = stdlog.New(serverErrors{}, "", 0)
		}
	}
	serving[srv] = cfg
	return cfg
}

var (
	servingMu sync.Mutex
	// serving holds what each server is served with; a process has a handful
	// of servers.
	serving = map[*http.Server]*tls.Config{}
)
