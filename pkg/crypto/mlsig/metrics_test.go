// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package mlsig_test

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"unheaded/pkg/crypto/mlsig"
	"unheaded/pkg/crypto/mlsig/mlsigtest"
	"unheaded/pkg/cryptopolicy"
	"unheaded/pkg/metrics"
)

// S-CNSA-NOW Step 116 (ADR-160 layer A): each signature made or checked is
// counted with what it was for and how it went.

func scrape(t *testing.T, name string) map[string]string {
	t.Helper()
	var b bytes.Buffer
	if err := metrics.DefaultRegistry.Gather(&b); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, line := range strings.Split(b.String(), "\n") {
		if strings.HasPrefix(line, name+"{") {
			i := strings.LastIndexByte(line, ' ')
			out[line[:i]] = line[i+1:]
		}
	}
	return out
}

func changed(t *testing.T, name string, do func()) (keys []string) {
	t.Helper()
	before := scrape(t, name)
	do()
	for k, v := range scrape(t, name) {
		if before[k] != v {
			keys = append(keys, k)
		}
	}
	return keys
}

func TestOperationsAreCounted(t *testing.T) {
	const ops = "unheaded_sig_operations_total"
	policy := cryptopolicy.Default()
	k87 := mlsigtest.NewKey(t)
	k65, err := mlsig.GenerateKey(mlsig.MLDSA65)
	if err != nil {
		t.Fatal(err)
	}
	msg := []byte("m")
	var sig, sig65 []byte
	for _, tc := range []struct {
		name string
		do   func()
		want []string
	}{
		{"sign", func() { sig, _ = mlsig.Sign(k87, mlsig.PurposeTopic, msg, "") }, []string{`purpose="topic"`, `alg="ml-dsa-87"`, `op="sign"`, `result="ok"`}},
		{"sign 65", func() { sig65, _ = mlsig.Sign(k65, mlsig.PurposeSeal, msg, "") }, []string{`purpose="seal"`, `alg="ml-dsa-65"`, `op="sign"`, `result="ok"`}},
		{"sign with no key", func() { _, _ = mlsig.Sign(nil, mlsig.PurposeSeal, msg, "") }, []string{`purpose="seal"`, `alg="none"`, `op="sign"`, `result="error"`}},
		{"verify", func() { _ = mlsig.Verify(k87.Public(), mlsig.PurposeCask, msg, "", sig, policy, before) }, []string{`purpose="cask"`, `op="verify"`, `result="ok"`}},
		{"bad signature", func() { _ = mlsig.Verify(k87.Public(), mlsig.PurposeCask, []byte("n"), "", sig, policy, before) }, []string{`purpose="cask"`, `op="verify"`, `result="bad_signature"`}},
		{"after the date", func() { _ = mlsig.Verify(k65.Public(), mlsig.PurposeEvidence, msg, "", sig65, policy, after) }, []string{`purpose="evidence"`, `alg="ml-dsa-65"`, `result="policy"`}},
		{"not the key's algorithm", func() {
			_ = mlsig.VerifyPacked("ml-dsa-65", k87.Public().Bytes(), mlsig.PurposeTopic, msg, "", sig, policy, before)
		}, []string{`purpose="topic"`, `alg="none"`, `op="verify"`, `result="refused"`}},
		{"refused before the arithmetic", func() { mlsig.CountRefused(mlsig.PurposeApproval) }, []string{`purpose="approval"`, `alg="none"`, `op="verify"`, `result="refused"`}},
		{"a purpose outside the list", func() { mlsig.CountRefused(mlsig.Purpose("evil")) }, []string{`purpose="other"`}},
	} {
		keys := changed(t, ops, tc.do)
		if len(keys) != 1 {
			t.Errorf("%s: series changed: %v", tc.name, keys)
			continue
		}
		for _, w := range tc.want {
			if !strings.Contains(keys[0], w) {
				t.Errorf("%s: %s lacks %s", tc.name, keys[0], w)
			}
		}
	}
}

// A key file's age is known from the moment a signer holds the key, for what
// that signer signs; a key made in memory has none.
func TestKeyAge(t *testing.T) {
	const name = "unheaded_key_created_seconds"
	if keys := changed(t, name, func() { mlsig.NoteKey(mlsigtest.NewKey(t), mlsig.PurposeDelta) }); len(keys) != 0 {
		t.Errorf("a key without a file: %v", keys)
	}
	k := mlsigtest.NewKey(t)
	k.SetCreated(time.Unix(1700000000, 0))
	keys := changed(t, name, func() { mlsig.NoteKey(k, mlsig.PurposeSnapshot) })
	if len(keys) != 1 || !strings.Contains(keys[0], `purpose="snapshot"`) || !strings.Contains(keys[0], `alg="ml-dsa-87"`) || scrape(t, name)[keys[0]] != "1.7e+09" && scrape(t, name)[keys[0]] != "1700000000" {
		t.Fatalf("%v = %v", keys, scrape(t, name))
	}
	mlsig.NoteKey(nil, mlsig.PurposeSnapshot) // no panic
}

// A signer that takes an ML-DSA-65 key says once when its time ends; one with
// an ML-DSA-87 key says nothing.
func TestAnOldKeyIsWarnedAbout(t *testing.T) {
	var b bytes.Buffer
	old := log.Logger
	log.Logger = zerolog.New(&b)
	defer func() { log.Logger = old }()
	k65, err := mlsig.GenerateKey(mlsig.MLDSA65)
	if err != nil {
		t.Fatal(err)
	}
	mlsig.NoteKey(mlsigtest.NewKey(t), mlsig.PurposeRunbook)
	if b.Len() != 0 {
		t.Errorf("an ML-DSA-87 key: %s", b.String())
	}
	mlsig.NoteKey(k65, mlsig.PurposeRunbook)
	mlsig.NoteKey(k65, mlsig.PurposeRunbook)
	if n := strings.Count(b.String(), "\n"); n != 1 || !strings.Contains(b.String(), "2027-06-30") || !strings.Contains(b.String(), `"purpose":"runbook"`) {
		t.Errorf("%d lines: %s", n, b.String())
	}
}
