// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package front reads who is logged in from cmd/zhen-ui-front, which does
// the login, keeps the session and names the person on every request it
// proxies (pkg/bff, ForwardIdentity). The app has no login, no session and
// no key of its own.
//
// The front's word is believed only on a connection the kernel says is the
// front's account (internal/listen), and only whole: a name with the token
// that names the same person to zhen-agentd.
package front

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"unheaded/cmd/zhen-app/internal/gate"
	"unheaded/cmd/zhen-app/internal/listen"
	pqtls "unheaded/pkg/tls"
)

// The headers of pkg/bff's ForwardIdentity that the app reads.
const (
	HeaderUser  = "X-Unheaded-User"  // the subject, percent-encoded
	HeaderRoles = "X-Unheaded-Roles" // comma-joined
	// HeaderAct (pkg/bff: HeaderForwardedAct) holds a service token of the front's for zhen-agentd, with
	// the person signed into it. The app presents it and reads nothing of it.
	HeaderAct = "X-Unheaded-Act-Token"
)

// writers are the roles that may change something.
var writers = []string{"admin", "operator"}

type person struct {
	subject string
	roles   []string
	token   string
	ended   <-chan struct{} // the request the front named them on is over
}

// Person is who the front says r is from, and whether it says so: the
// gate's Identify. A name without a token or a token without a name, either
// one holding white space or a control character, a name that is not UTF-8,
// and any of the three given twice are nobody.
func Person(r *http.Request) (gate.Person, bool) {
	if !listen.From(r.Context()).Front {
		return nil, false
	}
	user, userOK := one(r, HeaderUser)
	roles, rolesOK := one(r, HeaderRoles)
	token, tokenOK := one(r, HeaderAct)
	subject, err := url.PathUnescape(user)
	if !userOK || !rolesOK || !tokenOK || err != nil || !word(subject) || !word(token) {
		return nil, false
	}
	return person{
		subject: subject,
		roles:   slices.DeleteFunc(strings.Split(roles, ","), func(s string) bool { return s == "" }),
		token:   token,
		ended:   r.Context().Done(),
	}, true
}

// one is a header's value, "" when it is absent; false when it is repeated.
func one(r *http.Request, name string) (string, bool) {
	v := r.Header.Values(name)
	if len(v) == 0 {
		return "", true
	}
	return v[0], len(v) == 1
}

// word reports whether s is something, in UTF-8, with no white space and no
// control character.
func word(s string) bool {
	return s != "" && utf8.ValidString(s) &&
		!strings.ContainsFunc(s, func(c rune) bool { return unicode.IsSpace(c) || unicode.IsControl(c) })
}

func (p person) Subject() string { return p.subject }

func (p person) Roles() []string { return slices.Clone(p.roles) }

func (p person) CanWrite() bool {
	return slices.ContainsFunc(p.roles, func(r string) bool { return slices.Contains(writers, r) })
}

// Authorize makes req, a call into zhen-agentd, this person's. It refuses
// once the request the front named them on is over, and where the token
// would cross a network in the clear.
func (p person) Authorize(req *http.Request) error {
	select {
	case <-p.ended:
		return errors.New("front: the request this person was named on is over")
	default:
	}
	if req.URL.Scheme != "https" && (req.URL.Scheme != "http" || !pqtls.IsLoopbackHost(req.URL.Hostname())) {
		return errors.New("front: a person's token is sent over https, or over http to this host only")
	}
	req.Header.Set("Authorization", "Bearer "+p.token)
	return nil
}

// String and GoString keep the token out of a log.
func (p person) String() string   { return p.subject + " (" + strings.Join(p.roles, ",") + ")" }
func (p person) GoString() string { return p.String() }
