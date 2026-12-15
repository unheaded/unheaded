// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build go1.27

package mlsig

import (
	"slices"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"unheaded/pkg/cryptopolicy"
	"unheaded/pkg/metrics/auto"
	"unheaded/pkg/metrics/prom"
)

// Purpose is what a signature is for, as the metrics name it. It is not part
// of what is signed: contexts and purpose strings inside the messages keep
// signatures apart.
type Purpose string

// The purposes. Anything else is counted as PurposeOther.
const (
	PurposeSeal      Purpose = "seal"      // a config seal (Heimdall's manifest)
	PurposeEvidence  Purpose = "evidence"  // an evidence pack and its custody entries
	PurposeTopic     Purpose = "topic"     // a signed Wotan message
	PurposeDelta     Purpose = "delta"     // a Sophia dictionary delta
	PurposeCask      Purpose = "cask"      // a Sealed Cask's binding rune
	PurposeCartridge Purpose = "cartridge" // an MBC cartridge or its weights
	PurposeRunbook   Purpose = "runbook"   // the runbook manifest
	PurposeApproval  Purpose = "approval"  // an approved Zhen call
	PurposeSnapshot  Purpose = "snapshot"  // a compliance snapshot
	PurposeOther     Purpose = "other"
)

var purposes = []Purpose{PurposeSeal, PurposeEvidence, PurposeTopic, PurposeDelta, PurposeCask, PurposeCartridge, PurposeRunbook, PurposeApproval, PurposeSnapshot, PurposeOther}

func (p Purpose) label() string {
	if slices.Contains(purposes, p) {
		return string(p)
	}
	return string(PurposeOther)
}

const (
	opSign   = "sign"
	opVerify = "verify"

	resultOK      = "ok"
	resultError   = "error"         // signing failed
	resultBad     = "bad_signature" // the arithmetic says no
	resultPolicy  = "policy"        // the crypto policy does not accept the key's parameter set
	resultRefused = "refused"       // refused before the arithmetic: algorithm, key, digest, expiry

	algNone = "none"
)

// The series are on the default registry (ADR-160 layer A); every label
// value is from a list above.
var (
	operations = auto.NewCounterVec(prom.CounterOpts{
		Name: "unheaded_sig_operations_total",
		Help: "ML-DSA signatures made and checked, by purpose, algorithm, op (sign, verify) and result (ok, error, bad_signature, policy, refused)",
	}, []string{"purpose", "alg", "op", "result"})
	keyCreated = auto.NewGaugeVec(prom.GaugeOpts{
		Name: "unheaded_key_created_seconds",
		Help: "When the file of a signing key in use was written, as Unix time",
	}, []string{"purpose", "alg"})
)

func count(p Purpose, alg, op, result string) {
	operations.WithLabelValues(p.label(), alg, op, result).Inc()
}

// CountRefused counts a signed object that was refused before its signature
// was looked at (another algorithm, key or digest, or expired), so that the
// verify series shows every refusal. A package that checks such things
// itself calls it.
func CountRefused(p Purpose) { count(p, algNone, opVerify, resultRefused) }

// SetCreated records when the key's file was written; the zero time is
// unknown.
func (k *PrivateKey) SetCreated(t time.Time) { k.created = t }

var warned65 sync.Map // purpose: the warning is logged once for each

// NoteKey publishes the age of a key loaded from a file, for what it is about
// to sign, and warns of an ML-DSA-65 one, whose time ends. A signer calls it
// when it takes the key.
func NoteKey(k *PrivateKey, p Purpose) {
	if k == nil {
		return
	}
	if k.set == MLDSA65 {
		if _, said := warned65.LoadOrStore(p.label(), true); !said {
			log.Warn().Str("purpose", p.label()).Str("accepted_until", cryptopolicy.Process().Signatures.AcceptMLDSA65Until.String()).
				Msg("signing with an ML-DSA-65 key: verifiers refuse it after that day; make an ML-DSA-87 one (wiki/Crypto-Policy.md, Rolling a signing key)")
		}
	}
	if k.created.IsZero() {
		return
	}
	keyCreated.WithLabelValues(p.label(), k.set.Name()).Set(float64(k.created.Unix()))
}
