// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package live builds Wotan, the issuer, timeguru and the board, starts them
// beside a throwaway PostgreSQL, and watches them work together: logins,
// refusals, a card's way to the database and over the bus, an outage of each
// of them, and a clean end. `make test-e2e-live` runs it; it needs docker.
// Its tests carry the build tag live_e2e, so a plain `go test ./...` runs
// none of them.
package live
