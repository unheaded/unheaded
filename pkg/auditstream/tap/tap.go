// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package tap reads the sources of the audit stream (ADR-167): each one from a
// place it has kept, so that no event is missed while nobody reads.
package tap

import (
	"context"

	"unheaded/pkg/auditstream"
)

// Tap is one source.
type Tap interface {
	Name() string
	// Run reads on from place ("": from now, or from the beginning where the
	// source is small) until ctx ends or the source fails. put takes what was
	// read and the place after it, and returns once it is safe or ctx has ended;
	// it may wait for hours when there is no room. Run is called again with the
	// last place put took.
	Run(ctx context.Context, place string, put Put) error
}

// Put takes records and the place behind them. There may be a place and no
// records, where nothing of what was read is for the stream.
type Put func(ctx context.Context, recs []auditstream.Record, place string) error

// lost is the record of what a source no longer had.
func lost(source, from, to string, count int64, why string) auditstream.Own {
	return auditstream.Own{Kind: auditstream.KindLost, Source: source, From: from, To: to, Count: count, Why: why}
}
