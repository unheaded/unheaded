// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package wellstore

import (
	"context"
	"database/sql"
	"fmt"

	"unheaded/cmd/tyrin/internal/verdict"
)

// Open is OpenSeeded with the embedded seed events from package verdict.
func Open(ctx context.Context, db *sql.DB, cat *verdict.Catalog) (*Store, error) {
	seed, err := verdict.SeedEvents()
	if err != nil {
		return nil, fmt.Errorf("wellstore: seed events: %w", err)
	}
	return OpenSeeded(ctx, db, cat, seed)
}
