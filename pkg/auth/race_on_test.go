//go:build race

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package auth

// raceDetector: under it sync.Pool drops items on purpose, so a count of
// allocations per audit line says nothing.
const raceDetector = true
