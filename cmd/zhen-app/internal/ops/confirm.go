// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package ops is the operator's surface. What a person changes is a call into
// zhen-agentd in their name, and the daemon's gate decides it: a check here
// comes before that one and stands in for none of it. The rest are views: of
// the runbooks, the models and what is up.
package ops

import (
	"net/http"
	"strings"

	"github.com/rs/zerolog"

	"unheaded/cmd/zhen-app/internal/agentd"
	"unheaded/cmd/zhen-app/internal/gate"
	"unheaded/pkg/httputil"
)

// maxConfirmBody is zhen-agentd's own cap on the same body.
const maxConfirmBody = 16 << 10

// Confirm redeems a held call as the person logged in. The daemon bound the
// pending token to the person whose call it held, so this passes the token
// on with who is asking and decides nothing: its status and body, a refusal
// too, are the answer.
func Confirm(daemon *agentd.Client, log zerolog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Token string `json:"token"`
		}
		err := httputil.DecodeJSONBody(r, maxConfirmBody, &body)
		if bad, ok := httputil.IsRequestError(err); ok && bad.Status == http.StatusRequestEntityTooLarge {
			fail(w, bad.Status, "request body too large")
			return
		}
		token := strings.TrimSpace(body.Token)
		if err != nil || token == "" {
			fail(w, http.StatusBadRequest, "missing required field: token")
			return
		}
		who := gate.PersonFrom(r.Context())
		reply, err := daemon.Confirm(r.Context(), who, token)
		if err != nil {
			status, sentence := agentd.Refusal(err)
			line := log.Warn().Err(err)
			if who != nil {
				line = line.Str("subject", who.Subject())
			}
			line.Msg("a held call was not redeemed")
			fail(w, status, sentence)
			return
		}
		httputil.WriteJSON(w, reply.Status, reply.Body)
	})
}

func fail(w http.ResponseWriter, status int, word string) {
	httputil.WriteJSON(w, status, map[string]string{"status": "error", "error": word})
}
