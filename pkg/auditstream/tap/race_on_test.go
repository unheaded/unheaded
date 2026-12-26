//go:build race

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tap

// raceDetector: under it TestPlaces_Random reads a sample.
const raceDetector = true
