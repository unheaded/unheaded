// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tls

import (
	"crypto/tls"

	"github.com/rs/zerolog"

	"unheaded/pkg/cryptopolicy"
)

// What observe_test.go reaches: pqtest imports this package, so the test
// cannot be inside it.

const (
	MaxRefusalAddrs = maxRefusalAddrs
	ReasonGroup     = reasonGroup
)

var (
	VersionLabel      = versionLabel
	GroupLabel        = groupLabel
	SuiteLabel        = suiteLabel
	CertLabel         = certLabel
	LabelValues       = labelValues
	Verdict           = verdict
	Fresh             = fresh
	Refused           = refused
	ObserveHellos     = observeHellos
	ObserveProcess    = observeProcess
	OwnCertAlg        = ownCertAlg
	ResetCerts        = resetCerts
	ResetRefusalLimit = resetRefusalLimit
)

// CountHandshake is the live counter.
func CountHandshake(role, profile string, cs tls.ConnectionState, alg string) {
	countHandshake(role, profile, cs, alg)
}

// SwapCountHandshake replaces the counter until restore is called.
func SwapCountHandshake(fn func(role, profile string, cs tls.ConnectionState, alg string)) (restore func()) {
	old := countHandshake
	countHandshake = fn
	return func() { countHandshake = old }
}

// SwapRefusalLog sends refusal lines to l until restore is called.
func SwapRefusalLog(l zerolog.Logger) (restore func()) {
	old := refusalLog
	refusalLog = &l
	return func() { refusalLog = old }
}

// SwapPolicy runs under p until restore is called.
func SwapPolicy(p *cryptopolicy.Policy) (restore func()) {
	old := policyPtr.Load()
	policyPtr.Store(p)
	return func() { policyPtr.Store(old) }
}
