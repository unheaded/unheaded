// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"fmt"
	"net/http"
	"os"

	"github.com/rs/zerolog"

	"unheaded/cmd/zhen-app/internal/highlight"
	"unheaded/cmd/zhen-app/internal/outbound"
	"unheaded/cmd/zhen-app/internal/source"
)

// newSource is the source viewer's API, its code blocks coloured by the same
// lexer as the chat's. It asks vor as the chat does: no proxy, no redirect,
// and over https the deployment's CA.
func newSource(cfg config) (http.Handler, error) {
	toVor, err := transport(cfg.VorURL)
	if err != nil {
		return nil, fmt.Errorf("VOR_URL: %w", err)
	}
	return source.New(source.Config{
		VorURL:    cfg.VorURL,
		Timeout:   cfg.SourceTimeout,
		HTTP:      &http.Client{Transport: toVor, CheckRedirect: outbound.NoRedirect},
		Highlight: highlight.One,
		Log:       zerolog.New(os.Stderr).With().Timestamp().Str("service", serviceName).Logger(),
	})
}
