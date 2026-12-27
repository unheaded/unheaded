// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// Package storage holds what the storage packages share. The write-ahead log
// is pkg/storage/wal.
package storage

import "errors"

// ErrClosed is returned when operating on a closed store.
var ErrClosed = errors.New("storage: store closed")
