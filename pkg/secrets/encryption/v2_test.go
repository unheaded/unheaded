// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package encryption

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
)

// S-CNSA-NOW Step 98 (ADR-159): what version 1 sealed still opens; what is
// sealed now is version 2 (AES-256-GCM under a key of its own, derived with
// HKDF-SHA-384 and a random salt); an unknown version is refused.

var goldenKey = bytes.Repeat([]byte{0x42}, 32)

// goldenV1 holds values sealed by develop dbd1e4565, before version 2. Do not
// regenerate it with newer code.
func goldenV1(t testing.TB) map[string][]byte {
	t.Helper()
	b, err := os.ReadFile("testdata/v1.json")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func encryptors(t testing.TB) map[string]Encryptor {
	t.Helper()
	simple, err := NewSimpleEncryptor(goldenKey)
	if err != nil {
		t.Fatal(err)
	}
	pw, err := NewSimpleEncryptorFromPassword("golden password", nil)
	if err != nil {
		t.Fatal(err)
	}
	pws, err := NewSimpleEncryptorFromPassword("golden password", []byte("golden salt"))
	if err != nil {
		t.Fatal(err)
	}
	local, err := NewLocalKEKProviderWithKey("golden-kek", goldenKey)
	if err != nil {
		t.Fatal(err)
	}
	derived, err := NewDerivedKEKProvider(goldenKey)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]Encryptor{"simple": simple, "password": pw, "password-salt": pws}
	for name, p := range map[string]KEKProvider{"envelope-local": local, "envelope-derived": derived} {
		e, err := NewEnvelopeEncryptor(EnvelopeConfig{KEKProvider: p})
		if err != nil {
			t.Fatal(err)
		}
		out[name] = e
	}
	return out
}

func TestVersion1StillOpens(t *testing.T) {
	old := goldenV1(t)
	for name, e := range encryptors(t) {
		got, err := e.Decrypt(old[name])
		if err != nil || string(got) != "golden secret value" {
			t.Errorf("%s: a version 1 value: %q, %v", name, got, err)
		}
		bad := bytes.Clone(old[name])
		if strings.HasPrefix(name, "envelope") {
			bad = bytes.Replace(bad, []byte(`"version":1`), []byte(`"version":2`), 1)
		} else {
			bad[len(bad)-1] ^= 1
		}
		if _, err := e.Decrypt(bad); err == nil {
			t.Errorf("%s: a changed version 1 value opened", name)
		}
	}
}

func TestNewValuesAreVersion2(t *testing.T) {
	for name, e := range encryptors(t) {
		a, err := e.Encrypt([]byte("the same value"))
		if err != nil {
			t.Fatal(err)
		}
		b, err := e.Encrypt([]byte("the same value"))
		if err != nil {
			t.Fatal(err)
		}
		if got, err := e.Decrypt(a); err != nil || string(got) != "the same value" {
			t.Errorf("%s: round trip: %q, %v", name, got, err)
		}
		if strings.HasPrefix(name, "envelope") {
			var ea, eb Envelope
			if err := errors.Join(json.Unmarshal(a, &ea), json.Unmarshal(b, &eb)); err != nil {
				t.Fatal(err)
			}
			if ea.Version != 2 || len(unb64(t, ea.KEKSalt)) != saltSize || len(unb64(t, ea.DataNonce)) != gcmNonceSize {
				t.Errorf("%s: %+v", name, ea)
			}
			if ea.KEKSalt == eb.KEKSalt || ea.EncryptedDEK == eb.EncryptedDEK {
				t.Errorf("%s: two values share a wrapping salt or a data key", name)
			}
			continue
		}
		if !bytes.HasPrefix(a, []byte(magic+"\x02")) || len(a) != len(magic)+1+saltSize+gcmNonceSize+len("the same value")+16 {
			t.Errorf("%s: %d bytes, header %q", name, len(a), a[:9])
		}
		salt := func(v []byte) []byte { return v[len(magic)+1 : len(magic)+1+saltSize] }
		if bytes.Equal(salt(a), salt(b)) {
			t.Errorf("%s: two values share a salt, so a key", name)
		}
	}
}

func unb64(t testing.TB, s string) []byte {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The key of a value is not the master key, nor the key of another value.
func TestEveryValueHasItsOwnKey(t *testing.T) {
	a, err := valueKey(goldenKey, bytes.Repeat([]byte{1}, saltSize), infoValue)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := valueKey(goldenKey, bytes.Repeat([]byte{2}, saltSize), infoValue)
	c, _ := valueKey(goldenKey, bytes.Repeat([]byte{1}, saltSize), infoDEK)
	if len(a) != 32 || bytes.Equal(a, goldenKey) || bytes.Equal(a, b) || bytes.Equal(a, c) {
		t.Fatal("value keys repeat")
	}
}

func TestVersion2TamperingFails(t *testing.T) {
	for name, e := range encryptors(t) {
		sealed, err := e.Encrypt([]byte("secret"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(name, "envelope") {
			for i := range sealed {
				bad := bytes.Clone(sealed)
				bad[i] ^= 1
				if _, err := e.Decrypt(bad); err == nil {
					t.Errorf("%s: byte %d changed and it opened", name, i)
				}
			}
			for _, n := range []int{0, 1, len(magic), len(magic) + 1, len(sealed) - 1} {
				if _, err := e.Decrypt(sealed[:n]); err == nil {
					t.Errorf("%s: the first %d bytes opened", name, n)
				}
			}
			continue
		}
		// Opened once, so the data key is cached: a changed wrapping must
		// fail all the same.
		if _, err := e.Decrypt(sealed); err != nil {
			t.Fatal(err)
		}
		for field, at := range map[string]func(*Envelope) *string{
			"kek_salt":      func(v *Envelope) *string { return &v.KEKSalt },
			"encrypted_dek": func(v *Envelope) *string { return &v.EncryptedDEK },
			"data_nonce":    func(v *Envelope) *string { return &v.DataNonce },
			"ciphertext":    func(v *Envelope) *string { return &v.Ciphertext },
		} {
			var env Envelope
			if err := json.Unmarshal(sealed, &env); err != nil {
				t.Fatal(err)
			}
			raw := unb64(t, *at(&env))
			for i := range raw {
				changed := bytes.Clone(raw)
				changed[i] ^= 1
				v := env
				*at(&v) = base64.StdEncoding.EncodeToString(changed)
				b, _ := json.Marshal(v)
				if _, err := e.Decrypt(b); err == nil {
					t.Errorf("%s: %s byte %d changed and it opened", name, field, i)
				}
			}
		}
	}
}

// The KEK's name is authenticated: an envelope cannot be pointed at another
// key that happens to hold the same bytes.
func TestEnvelopeBindsTheKEKsName(t *testing.T) {
	p, err := NewLocalKEKProviderWithKey("one", goldenKey)
	if err != nil {
		t.Fatal(err)
	}
	p.keys["two"] = goldenKey
	e, err := NewEnvelopeEncryptor(EnvelopeConfig{KEKProvider: p})
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := e.Encrypt([]byte("secret"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Decrypt(bytes.Replace(sealed, []byte(`"kek_id":"one"`), []byte(`"kek_id":"two"`), 1)); err == nil {
		t.Fatal("an envelope renamed to another KEK opened")
	}
}

func TestUnknownVersionIsRefused(t *testing.T) {
	for name, e := range encryptors(t) {
		for _, v := range []byte{0, 1, 3, 255} {
			sealed, err := e.Encrypt([]byte("secret"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(name, "envelope") {
				var env Envelope
				if err := json.Unmarshal(sealed, &env); err != nil {
					t.Fatal(err)
				}
				env.Version = int(v)
				sealed, _ = json.Marshal(env)
				if _, err := e.Decrypt(sealed); err == nil || (v != 1 && !errors.Is(err, ErrVersion)) {
					t.Errorf("%s: version %d: %v", name, v, err)
				}
				continue
			}
			sealed[len(magic)] = v
			if _, err := e.Decrypt(sealed); !errors.Is(err, ErrVersion) {
				t.Errorf("%s: version %d: %v, want ErrVersion", name, v, err)
			}
		}
	}
}

// A KEK id says how it is derived: ids made before version 2 keep their
// derivation, new ones use SHA-384.
func TestDerivedKEKIDsTellTheirDerivation(t *testing.T) {
	p, err := NewDerivedKEKProvider(goldenKey)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(p.CurrentKEKID(), "v2-") {
		t.Errorf("a new KEK id %q", p.CurrentKEKID())
	}
	if id, err := p.RotateKEK(context.Background()); err != nil || !strings.HasPrefix(id, "v2-") {
		t.Errorf("a rotated KEK id %q, %v", id, err)
	}
	old, err := p.GetKEK(context.Background(), "v1-7")
	if err != nil {
		t.Fatal(err)
	}
	now, _ := p.GetKEK(context.Background(), "v2-7")
	if len(old) != 32 || len(now) != 32 || bytes.Equal(old, now) {
		t.Error("v1 and v2 derivations do not differ")
	}
}

// FuzzOpen: nothing that was not sealed here opens, and nothing panics.
func FuzzOpen(f *testing.F) {
	old := goldenV1(f)
	good := map[string]bool{}
	encs := encryptors(f)
	for name, e := range encs {
		f.Add(old[name])
		good[string(old[name])] = true
		v, err := e.Encrypt([]byte("x"))
		if err != nil {
			f.Fatal(err)
		}
		f.Add(v)
		f.Add(v[:len(v)/2])
	}
	f.Add([]byte(magic + "\x02"))
	f.Add([]byte(`{"version":2}`))
	simple := encs["simple"]
	env := encs["envelope-local"]
	f.Fuzz(func(t *testing.T, in []byte) {
		if pt, err := simple.Decrypt(in); err == nil && string(pt) != "golden secret value" && string(pt) != "x" {
			t.Fatalf("opened to %q", pt)
		}
		if pt, err := env.Decrypt(in); err == nil && string(pt) != "golden secret value" && string(pt) != "x" {
			t.Fatalf("opened to %q", pt)
		}
	})
}

// A key of another length is refused: an empty one would derive a key all the
// same, and everybody has it.
func TestValueKeyNeeds32Bytes(t *testing.T) {
	for _, n := range []int{0, 16, 31, 33} {
		if _, err := valueKey(make([]byte, n), make([]byte, saltSize), infoValue); err == nil {
			t.Errorf("a %d-byte key was taken", n)
		}
	}
}
