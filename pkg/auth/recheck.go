// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package auth

import (
	"context"
	"net/http"
)

type recheckKey struct{}

// IsRecheck reports whether r is not a request of its own but asks again
// whether one that is still being answered may go on (StillAllowed). It is no
// use of a session: an authenticator that notes uses does not note it.
func IsRecheck(r *http.Request) bool { return isRecheck(r.Context()) }

func isRecheck(ctx context.Context) bool { return ctx.Value(recheckKey{}) != nil }

// StillAllowed returns guard's answer, now, to a request it let through before,
// for a stream that outlives the login, session or certificate it was opened
// with. guard is the service's auth, put around StopRecheck.
func StillAllowed(guard http.Handler, r *http.Request) bool {
	passed := new(bool)
	guard.ServeHTTP(unread{http.Header{}}, r.Clone(context.WithValue(r.Context(), recheckKey{}, passed)))
	return *passed
}

// StopRecheck is the inside of a guard for StillAllowed: a recheck that gets
// here has passed, and goes no further.
func StopRecheck(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if passed, ok := r.Context().Value(recheckKey{}).(*bool); ok {
			*passed = true
			return
		}
		h.ServeHTTP(w, r)
	})
}

// unread takes an answer nobody reads.
type unread struct{ h http.Header }

func (u unread) Header() http.Header       { return u.h }
func (unread) Write(p []byte) (int, error) { return len(p), nil }
func (unread) WriteHeader(int)             {}
