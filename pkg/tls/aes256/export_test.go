// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package aes256

// For the tests, which live outside the package (pkg/tls imports this
// package, and the tests use pkg/tls's handshake helper).

func Reorder(l []uint16) bool { return reorder(l) }
func ListAES() []uint16       { return defaultCipherSuitesTLS13 }
func ListNoAES() []uint16     { return defaultCipherSuitesTLS13NoAES }
func Measure() bool           { return measure() }
