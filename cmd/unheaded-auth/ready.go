// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"net/http"
)

// notReady names what keeps the issuer from signing anybody in, or "".
//
// Its key is in memory from the start (without one it does not start), so
// what is left is whom it could sign in and whether a security key's touch
// can be written down: a touch that cannot is refused, and admins need one.
//
// The adopter's identity providers and the Well behind them are not asked. A
// provider that is away stops its own people and nobody else, and the local
// users, the operator among them, are who mends it. A users file refused by
// a reload is not here either: the users already loaded stay in force, and
// unheaded_auth_users_file_refused says it.
func (s *issuer) notReady() string {
	switch {
	case s.userCount.Load() == 0 && s.fed == nil:
		return "no user is loaded and no identity provider is set"
	case s.mfa.saveFailed.Load():
		return "a security key's touch could not be saved"
	}
	return ""
}

// ready is GET /ready. It reads two values and takes no lock, so logins in
// flight cannot hold it.
func (s *issuer) ready(w http.ResponseWriter, _ *http.Request) {
	n := s.userCount.Load()
	if why := s.notReady(); why != "" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "not ready", "reason": why, "users": n})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ready", "users": n})
}
