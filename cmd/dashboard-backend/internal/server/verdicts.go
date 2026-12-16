// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package server

import (
	"context"
	"errors"
	"net/http"

	"unheaded/cmd/dashboard-backend/internal/tyrin"
	"unheaded/pkg/httputil"
)

// verdictsSource is the third-party register (internal/tyrin).
type verdictsSource interface {
	Table(ctx context.Context) (*tyrin.Table, error)
}

// handleVerdicts serves GET /api/v1/verdicts, the /verdicts page's table:
// Tyrin's register as it is now (ADR-163). Like every /api/ read it needs a
// login. When Tyrin does not answer there is no table, never an older one.
func (s *Server) handleVerdicts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		httputil.WriteJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	fail := func(code int, err error) { httputil.WriteJSON(w, code, map[string]string{"error": err.Error()}) }
	if s.verdicts == nil {
		fail(http.StatusServiceUnavailable, tyrin.ErrNotConfigured)
		return
	}
	t, err := s.verdicts.Table(r.Context())
	switch {
	case err == nil:
		httputil.WriteJSON(w, http.StatusOK, t)
	case errors.Is(err, context.Canceled): // nobody is listening
	case errors.Is(err, tyrin.ErrRefused):
		s.log.Warn().Err(err).Msg("verdicts")
		fail(http.StatusBadGateway, tyrin.ErrRefused)
	case errors.Is(err, tyrin.ErrTooLarge):
		s.log.Warn().Err(err).Msg("verdicts")
		fail(http.StatusBadGateway, tyrin.ErrTooLarge)
	default:
		s.log.Warn().Err(err).Msg("verdicts")
		fail(http.StatusServiceUnavailable, tyrin.ErrDown)
	}
}
