// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"net/http"
	"os"

	"github.com/rs/zerolog"

	"unheaded/cmd/zhen-app/internal/source"
)

// newSource is the source viewer's API. Its code blocks are plain until the
// highlighter is given to it here.
func newSource(cfg config) (http.Handler, error) {
	return source.New(source.Config{
		VorURL:  cfg.VorURL,
		Timeout: cfg.SourceTimeout,
		Log:     zerolog.New(os.Stderr).With().Timestamp().Str("service", serviceName).Logger(),
	})
}
