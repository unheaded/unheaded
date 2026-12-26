// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package bff

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"unheaded/pkg/auth"
)

// A login front that is not the application itself (cmd/zhen-ui-front, in
// front of the Zhen web UI's app on a Unix socket) logs the person in with
// this package and tells the app behind it who that is, on every request it
// proxies, with these headers. The app keeps no session and holds no key:
//
//   - HeaderForwardedUser: the session's subject, percent-encoded
//     (url.PathEscape). Absent: nobody is logged in.
//   - HeaderForwardedRoles: the session's roles, comma-joined.
//   - HeaderForwardedAMR: the session's factors, comma-joined (pwd, hwk);
//     absent when the front has none on record.
//   - HeaderForwardedAct: a service token of the front's for the one
//     service the app calls, with the person as its signed "act" claim
//     (roles, amr and login time with it). The app presents it as its bearer; the
//     service that receives it decides whether this front may speak for a
//     person (zhen-agentd: ZHEN_UI_FRONTS).
//
// The app may believe them only because of how they arrive: the front
// deletes every client header under these names before it sets its own, and
// the app asks the kernel who is at the other end of its socket and believes
// them only of the front's account (raft/zhen_socket.py). A front that
// proxies over a network must not use this.
const (
	HeaderForwardedUser  = "X-Unheaded-User"
	HeaderForwardedRoles = "X-Unheaded-Roles"
	HeaderForwardedAMR   = "X-Unheaded-Amr"
	HeaderForwardedAct   = "X-Unheaded-Act-Token"
)

// ForwardedHeaders are the headers ForwardIdentity owns.
func ForwardedHeaders() []string {
	return []string{HeaderForwardedUser, HeaderForwardedRoles, HeaderForwardedAMR, HeaderForwardedAct}
}

// ForwardIdentity names id on out, a request a login front is about to
// proxy to the app behind it, and gives it a fresh token of the front's for
// target with id as the actor. A nil id is nobody: the headers are removed
// and nothing is set. Whatever out carried under these names is removed
// first in every case, and on an error none is left: a person is forwarded
// whole or not at all.
func ForwardIdentity(out *http.Request, id *auth.Identity, m *auth.ServiceTokenMinter, target string) error {
	for _, h := range ForwardedHeaders() {
		out.Header.Del(h)
	}
	if id == nil {
		return nil
	}
	if id.Subject == "" {
		return errors.New("bff: forward: a session without a subject")
	}
	if m == nil {
		return errors.New("bff: forward: no service key to vouch for the person with")
	}
	amr := splitAMR(id.Extra["amr"])
	tok, err := m.Mint(target, auth.WithActor(id.Subject), auth.WithActorFactors(id.Roles, amr), auth.WithActorAuthTime(authTimeOf(id)), auth.Fresh())
	if err != nil {
		return err
	}
	out.Header.Set(HeaderForwardedUser, url.PathEscape(id.Subject))
	out.Header.Set(HeaderForwardedRoles, strings.Join(id.Roles, ","))
	if len(amr) > 0 {
		out.Header.Set(HeaderForwardedAMR, strings.Join(amr, ","))
	}
	out.Header.Set(HeaderForwardedAct, tok)
	return nil
}
