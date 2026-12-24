// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"net/http"
	"os"

	"github.com/rs/zerolog"

	"unheaded/cmd/zhen-app/internal/highlight"
	"unheaded/cmd/zhen-app/internal/source"
)

// newSource is the source viewer's API, its code blocks coloured by the same
// lexer as the chat's.
func newSource(cfg config) (http.Handler, error) {
	return source.New(source.Config{
		VorURL:    cfg.VorURL,
		Timeout:   cfg.SourceTimeout,
		Highlight: highlight.One,
		Log:       zerolog.New(os.Stderr).With().Timestamp().Str("service", serviceName).Logger(),
	})
}
