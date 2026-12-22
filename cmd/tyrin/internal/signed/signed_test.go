// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package signed

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"unheaded/pkg/crypto/mlsig"
	"unheaded/pkg/gungnir"
)

// key is a throwaway ML-DSA-87 key: nothing here comes from a host.
func key(t *testing.T) (*gungnir.Signer, *mlsig.PrivateKey) {
	t.Helper()
	priv, err := mlsig.GenerateKey(mlsig.MLDSA87)
	if err != nil {
		t.Fatal(err)
	}
	s, err := gungnir.NewSignerWithID(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s, priv
}

const payload = `{"format":"tyrin-verdicts/v1","verdicts":[{"id":"Rust_hex","v":"cut"}]}`

func TestSignAndOpen(t *testing.T) {
	s, priv := key(t)
	env, err := Sign(s, PurposeVerdicts, []byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	got, info, err := Open(env, priv.Public(), PurposeVerdicts)
	if err != nil {
		t.Fatalf("a fresh envelope does not open: %v", err)
	}
	if string(got) != payload {
		t.Fatalf("payload = %q", got)
	}
	if info.Algorithm != "ml-dsa-87" || info.KeyID != gungnir.KeyID(priv.Public()) || info.Purpose != PurposeVerdicts || info.SignedAt.IsZero() {
		t.Fatalf("info = %+v", info)
	}
	// The envelope names what it is before any key is at hand.
	if p, err := Purpose(env); err != nil || p != PurposeVerdicts {
		t.Fatalf("Purpose = %q, %v", p, err)
	}
	// The secret is not in what is published.
	for _, enc := range []string{base64.StdEncoding.EncodeToString(priv.Seed()), hex.EncodeToString(priv.Seed())} {
		if bytes.Contains(env, []byte(enc)) {
			t.Fatal("the envelope holds the private seed")
		}
	}
}

// One changed byte, anywhere in the file, and it no longer opens: in the
// payload, the signature, the key id, the time, a field name or the white
// space between them.
func TestOpenFailsAfterOneByteChanges(t *testing.T) {
	s, priv := key(t)
	env, err := Sign(s, PurposeVerdicts, []byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	pub := priv.Public()
	// Every byte of the payload and of what stands before the signature,
	// then every 31st byte of the rest (the signature is 6 KiB of base64).
	sigAt := bytes.Index(env, []byte(`"sig"`))
	if sigAt < 0 {
		t.Fatal("no sig field in the envelope")
	}
	tried := 0
	for i := 0; i < len(env); i++ {
		if i > sigAt && i%31 != 0 && i < len(env)-40 {
			continue
		}
		for _, mask := range []byte{0x01, 0x20} { // a neighbouring character; the other case of a letter
			mut := bytes.Clone(env)
			mut[i] ^= mask
			if _, _, err := Open(mut, pub, PurposeVerdicts); err == nil {
				t.Fatalf("byte %d (%q -> %q) changed and the envelope still opens", i, env[i], mut[i])
			}
			tried++
		}
	}
	if tried < 2*len(payload) {
		t.Fatalf("only %d changes tried", tried)
	}
	// Bytes added or removed at the end.
	for _, mut := range [][]byte{append(bytes.Clone(env), '\n'), append(bytes.Clone(env), ' '), env[:len(env)-1], bytes.TrimRight(env, "\n")} {
		if _, _, err := Open(mut, pub, PurposeVerdicts); err == nil {
			t.Fatalf("an envelope of %d bytes (the signed one is %d) still opens", len(mut), len(env))
		}
	}
	if _, _, err := Open(env, pub, PurposeVerdicts); err != nil {
		t.Fatalf("the untouched envelope: %v", err)
	}
}

func TestOpenRefuses(t *testing.T) {
	s, priv := key(t)
	env, err := Sign(s, PurposeVerdicts, []byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	other, err := mlsig.GenerateKey(mlsig.MLDSA87)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Open(env, other.Public(), PurposeVerdicts); err == nil {
		t.Fatal("another key opens the envelope")
	}
	if _, _, err := Open(env, priv.Public(), PurposeVEX); err == nil {
		t.Fatal("a verdicts envelope opens as a VEX one")
	}
	if _, _, err := Open(env, nil, PurposeVerdicts); err == nil {
		t.Fatal("no key opens the envelope")
	}
	// The outer purpose is only a label: one that disagrees with the signed
	// purpose is refused, whichever is asked for.
	var e Envelope
	if err := json.Unmarshal(env, &e); err != nil {
		t.Fatal(err)
	}
	e.Purpose = PurposeVEX
	relabelled, err := encode(e)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{PurposeVerdicts, PurposeVEX} {
		if _, _, err := Open(relabelled, priv.Public(), p); err == nil {
			t.Fatalf("a relabelled envelope opens as %s", p)
		}
	}
	// A second payload smuggled in as a duplicate key.
	dup := bytes.Replace(env, []byte(`"payload":`), []byte(`"payload": "{}",`+"\n "+`"payload":`), 1)
	if _, _, err := Open(dup, priv.Public(), PurposeVerdicts); err == nil {
		t.Fatal("an envelope with two payloads opens")
	}
	for name, b := range map[string][]byte{
		"empty":     nil,
		"not json":  []byte("verdicts"),
		"array":     []byte("[]"),
		"no seal":   []byte(`{"format":"` + Format + `","purpose":"` + PurposeVerdicts + `","payload":"{}"}` + "\n"),
		"oversized": bytes.Repeat([]byte("x"), MaxEnvelope+1),
	} {
		if _, _, err := Open(b, priv.Public(), PurposeVerdicts); err == nil {
			t.Errorf("%s: opens", name)
		}
		if _, err := Purpose(b); err == nil {
			t.Errorf("%s: has a purpose", name)
		}
	}
	// An envelope over the bound is refused for its size, before anything
	// in it is looked at.
	big, err := encode(Envelope{Format: Format, Purpose: PurposeVerdicts, Payload: strings.Repeat("x", MaxEnvelope), Seal: &gungnir.EvidenceSeal{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Open(big, priv.Public(), PurposeVerdicts); !errors.Is(err, ErrFormat) || !strings.Contains(err.Error(), "over") {
		t.Fatalf("an oversized envelope: %v", err)
	}
	if _, err := Sign(s, "tyrin-other-v1", []byte(payload)); !errors.Is(err, ErrPurpose) {
		t.Fatalf("signing for an unknown purpose: %v", err)
	}
	if _, err := Sign(nil, PurposeVerdicts, []byte(payload)); err == nil {
		t.Fatal("no signer signs")
	}
	if _, err := Sign(s, PurposeVerdicts, []byte("\xff\xfe")); err == nil {
		t.Fatal("a payload that is not UTF-8 is signed: it would not survive the JSON string")
	}
	// A payload that alone fills the bound makes an envelope over it; one
	// past the bound is not even hashed.
	for _, n := range []int{MaxEnvelope, MaxEnvelope + 1} {
		if _, err := Sign(s, PurposeVerdicts, []byte(strings.Repeat("x", n))); err == nil {
			t.Fatalf("a payload of %d bytes is signed", n)
		}
	}
}
