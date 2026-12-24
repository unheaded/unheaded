// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"unheaded/pkg/auth"
	"unheaded/pkg/bff"
)

// The front's own login (ADR-114 N5, note of 2026-12-24).
//
// With AUTH_ISSUER_URL in its environment the front logs people in itself,
// with pkg/bff as the dashboard, the board, the wiki and Tyrin do: the same
// routes under /auth/, the same cookie rules, the same session keys
// (AUTH_SESSION_STORE=well keeps the session in the Well, where it outlives
// a restart and can be listed and revoked). Without the key the front is
// what it was, and the app behind it does the login.
//
// The app then keeps no session. On every request the front proxies it says
// who is logged in (bff.ForwardIdentity): the subject, the roles, and a
// token of the front's own for zhen-agentd with the person as its act
// claim, which the app presents on the calls it makes for that person.
// zhen-agentd takes such a token only from a front it names
// (ZHEN_UI_FRONTS), and the front logs nobody in until the daemon has said
// so (proof.go). Nothing under /auth/ reaches the app, so there is one
// login on this origin and not two.
//
// What the front decides is who; what that person may do stays with the
// app (its routes, its CSRF check) and with zhen-agentd (its roles).
const (
	// actTarget is the one service the app behind this front calls for a
	// person: the audience of the token the front forwards.
	actTarget = "zhen-agentd"

	// The failure budgets of the Zhen login, as raft/zhen_login.py had them
	// (3 per client address and username, 5 per client address) and not
	// pkg/bff's 2 and 6: the sum over a host's fronts must stay under the
	// issuer's lockout, and it was sized with these (decision pack
	// 2026-11-18, row 28; wiki/Service-Auth.md, "Login budgets"). The two
	// keys every front reads change them on a host. cmd/unheaded-auth's
	// TestLoginFronts_BudgetsFitTheIssuerLockout reads these two lines.
	defaultUserLoginFailures   = 3
	defaultClientLoginFailures = 5
)

// login is the front's own login: pkg/bff and the key the front vouches
// for a person with.
type login struct {
	b      *bff.BFF
	authn  auth.Authenticator
	minter *auth.ServiceTokenMinter
	routes http.Handler
	// proof is zhen-agentd's word that it takes this front's word.
	proof *daemonProof
	// unconfirmed is why the daemon had not confirmed at start, when the
	// front started all the same (it did not answer); nil once it had.
	unconfirmed error
	// warn is told each time a request found the daemon unconfirmed.
	warn func(error)
}

// loginFromEnv is nil when no issuer is configured: a login is then the app's.
// A configuration it cannot use is an error, and the front does not start.
func loginFromEnv() (*login, error) {
	cfg := bff.ConfigFromEnv(serviceName)
	if !cfg.Enabled() {
		return nil, nil
	}
	return newLogin(cfg, keyFileFromEnv(), os.Getenv(envAgentdURL))
}

// keyFileFromEnv is the front's service key: AUTH_KEY_FILE, or where
// unheaded-keygen puts it. The key is the one setting of a service's auth
// this front reads: it verifies nobody's token and keeps no auth audit log.
func keyFileFromEnv() string {
	if f := strings.TrimSpace(os.Getenv("AUTH_KEY_FILE")); f != "" {
		return f
	}
	return filepath.Join(auth.DefaultKeyDir, serviceName+".key")
}

func newLogin(cfg bff.Config, keyFile, agentdURL string) (*login, error) {
	// The front serves TLS and nothing else, so its cookie is always
	// Secure. The switch that drops Secure has no meaning here.
	if cfg.DevPlaintext {
		return nil, errors.New("AUTH_BFF_DEV_PLAINTEXT is set: this front has no plaintext mode and its session cookie is always Secure; remove it")
	}
	// The issuer's own page needs the page to follow a redirect; the chat
	// page posts a password to /auth/login and knows nothing else.
	if cfg.Flow != "" && cfg.Flow != bff.FlowPassword {
		return nil, fmt.Errorf("%s=%s: the Zhen page logs in with a password through this front; unset it", bff.EnvFlow, cfg.Flow)
	}
	if cfg.ClientUserLoginFailures == 0 {
		cfg.ClientUserLoginFailures = defaultUserLoginFailures
	}
	if cfg.ClientLoginFailures == 0 {
		cfg.ClientLoginFailures = defaultClientLoginFailures
	}
	// Before the issuer and the Well are asked anything: without its key
	// the front could log a person in and tell zhen-agentd nothing.
	m, err := auth.LoadServiceTokenMinter(serviceName, keyFile)
	if err != nil {
		return nil, fmt.Errorf("the front's service key (AUTH_KEY_FILE, %s): %w; make one with `unheaded-keygen -owner unheaded-zhen-ui-front %s` and put its .pub in zhen-agentd's trust.d", keyFile, err, serviceName)
	}
	proof, err := newDaemonProof(agentdURL, m, cfg.Now)
	if err != nil {
		return nil, err
	}
	// Asked before the issuer or the Well: a daemon that answers and does
	// not take this front's word stops the front here. One that does not
	// answer yet is asked again later, and nobody is logged in meanwhile.
	asked := proof.confirmed(context.Background())
	var wrong errNotThePerson
	if errors.As(asked, &wrong) {
		return nil, fmt.Errorf("%w (%s): %s. Until then the front logs nobody in", asked, proof.whoami, howToFix)
	}
	b, err := bff.New(cfg)
	if err != nil {
		return nil, err
	}
	return &login{b: b, authn: b.Authenticator(), minter: m, routes: b.Handler(), proof: proof, unconfirmed: asked, warn: func(error) {}}, nil
}

func (l *login) close() {
	if l != nil {
		l.b.Close()
	}
}

// ownsPath reports whether a request path is the login's, however it is
// spelled: /auth and everything under it once dot segments and doubled
// slashes are gone. The path is the decoded one, as the app would read it.
// Such a request is answered here and never proxied.
func ownsPath(p string) bool {
	c := path.Clean("/" + p)
	return c == "/auth" || strings.HasPrefix(c, "/auth/")
}

// serveAuth answers a request under /auth/. These are the front's own
// answers (JSON, and two scripts): each says what it is and carries the
// closed policy, as the menu script does.
func (l *login) serveAuth(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", navPolicy)
	if path.Clean("/"+r.URL.Path) != r.URL.Path {
		// Not a spelling pkg/bff's routes are asked to make sense of.
		http.NotFound(w, r)
		return
	}
	// Nobody logs in, and nobody counts as logged in, while zhen-agentd
	// has not confirmed that it takes this front's word for a person. A
	// logout is always taken, and the scripts are only scripts.
	switch r.URL.Path {
	case "/auth/logout", "/auth/auth.js", "/auth/nav.js":
	default:
		if err := l.proof.confirmed(r.Context()); err != nil {
			l.warn(err)
			if r.URL.Path == "/auth/me" {
				refuse(w, http.StatusUnauthorized, "no_session")
				return
			}
			refuse(w, http.StatusServiceUnavailable, "login_unavailable")
			return
		}
	}
	l.routes.ServeHTTP(w, r)
}

// errNeedsRequestedWith is a state-changing request that rides on the
// session cookie without the header a cross-site page cannot set.
var errNeedsRequestedWith = errors.New("a state-changing request on a session needs " + bff.HeaderRequestedWith + ": " + bff.RequestedWithValue)

// forwarded is what a proxied request tells the app about the person: the
// identity headers, ready to copy. Empty for nobody.
type forwarded http.Header

type forwardedKey struct{}

// identify resolves a request's session to the headers that name its
// person to the app. Nobody logged in (no cookie, an ended or revoked
// session, a Well that cannot be asked, a zhen-agentd that has not
// confirmed it takes this front's word) is an empty set and no error: the
// app's own guard answers such a request. errNeedsRequestedWith and a
// person the front cannot vouch for whole are errors, and the request is
// not proxied.
func (l *login) identify(r *http.Request) (forwarded, error) {
	id, err := l.authn.Authenticate(r.Context(), r)
	switch {
	case errors.Is(err, auth.ErrForbidden):
		return nil, errNeedsRequestedWith
	case err != nil:
		id = nil
	}
	if id != nil {
		// The token about to be forwarded is worth what the daemon makes
		// of it: unless it has said "the person", name nobody.
		if err := l.proof.confirmed(r.Context()); err != nil {
			l.warn(err)
			id = nil
		}
	}
	scratch := &http.Request{Header: http.Header{}}
	if err := bff.ForwardIdentity(scratch, id, l.minter, actTarget); err != nil {
		return nil, err
	}
	return forwarded(scratch.Header), nil
}

// withForwarded carries the headers to the proxy's rewrite.
func withForwarded(ctx context.Context, f forwarded) context.Context {
	return context.WithValue(ctx, forwardedKey{}, f)
}

// setForwarded puts the person on the outgoing request. The rewrite has
// already deleted every X-Unheaded- header the client sent.
func setForwarded(out *http.Request, ctx context.Context) {
	f, _ := ctx.Value(forwardedKey{}).(forwarded)
	for name, values := range f {
		out.Header[name] = values
	}
}

// dropCookie removes the front's own cookies from a request's Cookie
// headers and leaves every other pair as the client sent it: the session
// cookie called name and any cookie whose name starts with it (the pending
// security-key step's, name+"-mfa"). They are the front's; the app has no
// use for them and never sees them.
func dropCookie(h http.Header, name string) {
	lines := h.Values("Cookie")
	if len(lines) == 0 {
		return
	}
	h.Del("Cookie")
	for _, line := range lines {
		var kept []string
		for _, pair := range strings.Split(line, ";") {
			pair = strings.TrimSpace(pair)
			if pair == "" {
				continue
			}
			n, _, _ := strings.Cut(pair, "=")
			if strings.HasPrefix(strings.TrimSpace(n), name) {
				continue
			}
			kept = append(kept, pair)
		}
		if len(kept) > 0 {
			h.Add("Cookie", strings.Join(kept, "; "))
		}
	}
}
