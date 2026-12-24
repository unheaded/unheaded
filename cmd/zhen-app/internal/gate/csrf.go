// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package gate

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"strings"

	"unheaded/cmd/zhen-app/internal/listen"
)

// What a cross-site page can ride is the person's browser and its login
// cookie. GET / gives the browser a random token in a SameSite=Strict
// cookie, and the page's script echoes it in a header on every request that
// changes something: the sender could read this host's cookies. A cookie
// belongs to a host and not to an origin, so another service on another port
// of this host can read and set it too. What tells the ports apart is the
// Origin check (Origin, Sec-Fetch-Site): a token never excuses another
// origin.
//
// The front asks for a header of its own on such a request
// (X-Requested-With, pkg/bff). This check does not rest on that one, nor on
// who does the login. Neither says who a caller is: that is the guard's job.
const (
	CSRFCookie = "zhen_csrf"
	CSRFHeader = "X-Zhen-CSRF"

	csrfRefusal = "CSRF check failed: send the " + CSRFCookie + " cookie value in " + CSRFHeader +
		" from this origin (reload the page for a fresh one)"
)

// fromThisPage reports whether a request that changes something was sent by
// this origin's page.
func fromThisPage(r *http.Request) bool {
	site, given := r.Header["Sec-Fetch-Site"]
	if given && (len(site) != 1 || site[0] != "same-origin") {
		return false
	}
	origin, sent := r.Header.Values("Origin"), r.Header.Values(CSRFHeader)
	if len(origin) != 1 || len(sent) != 1 || sent[0] == "" || !sameOrigin(r, origin[0]) {
		return false
	}
	cookie, err := r.Cookie(CSRFCookie)
	return err == nil && subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(sent[0])) == 1
}

// sameOrigin compares an Origin header with what the browser asked: the
// listener's scheme, which no header sets, and the Host.
func sameOrigin(r *http.Request, origin string) bool {
	scheme := listen.From(r.Context()).Scheme
	return scheme != "" && strings.EqualFold(origin, scheme+"://"+r.Host)
}

// noBrowser reports whether a request carries no browser header at all. It
// then has no browser state to ride.
func noBrowser(r *http.Request) bool {
	_, origin := r.Header["Origin"]
	_, site := r.Header["Sec-Fetch-Site"]
	return !origin && !site
}

// givesToken is the page's handler with a token for a browser that has none.
func givesToken(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie(CSRFCookie); err != nil || c.Value == "" {
			var b [32]byte
			_, _ = rand.Read(b[:]) // it never fails: the runtime stops the program instead
			// #nosec G124 -- Secure and SameSite=Strict always; not HttpOnly because the page's script reads it, and it is no session: it shows that the sender reads this host's cookies and nothing else, and the Origin check does the rest
			http.SetCookie(w, &http.Cookie{
				Name: CSRFCookie, Value: base64.RawURLEncoding.EncodeToString(b[:]), Path: "/",
				Secure: true, SameSite: http.SameSiteStrictMode,
			})
		}
		next.ServeHTTP(w, r)
	})
}
