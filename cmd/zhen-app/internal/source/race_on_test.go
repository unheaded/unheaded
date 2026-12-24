//go:build race

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package source

// slow scales time bounds: the race detector runs this code about twenty
// times slower.
const slow = 20
