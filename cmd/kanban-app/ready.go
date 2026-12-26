// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"net/http"

	"unheaded/pkg/httputil"
)

// The board is ready when the Well answers: it keeps no card anywhere else,
// and without the Well every save is lost or refused. Nothing takes the
// board away for a 503 here (the container's health check, Akira and Traefik
// read /health or nothing), so the page goes on showing what it can.
//
// Wotan is not asked: without the bus the board still reads and saves, and
// only the agents' cards wait. The answer says how the bus is, as before.

// askWellForReady sets up the question; an unusable setting is an error, and
// the server is not built.
func (s *Server) askWellForReady() error {
	if s.well == nil || s.wellAsk != nil {
		return nil
	}
	ask, err := httputil.NewReadyAsk("kanban-app", "the Well", s.well.Ping)
	if err != nil {
		return err
	}
	s.wellAsk = ask
	return nil
}

// handleReady answers 200 while a card can be read and saved.
func (s *Server) handleReady(w http.ResponseWriter, _ *http.Request) {
	out := map[string]any{"ready": true, "reason": "ready", "service": "kanban-app"}
	if s.taskManager == nil {
		out["reason"] = "standalone mode"
	}
	if s.healthSrv != nil {
		out["transport"] = string(s.healthSrv.Status())
	}
	code := http.StatusOK
	if s.wellAsk != nil && s.wellAsk.Err() != nil || s.well != nil && !s.well.ready() {
		code = http.StatusServiceUnavailable
		out["ready"], out["reason"] = false, errWellUnavailable.Error()
	}
	httputil.WriteJSON(w, code, out)
}
