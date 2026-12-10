//go:build race

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package markdown

// raceSlowdown scales time bounds: the race detector runs this code about
// twenty times slower.
const raceSlowdown = 20
