// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package oidcrp

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The parsers' and loaders' refusals one by one (S-FEDERATE Step 69).

func e64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func TestParseJWKSRefusals(t *testing.T) {
	rk, _ := rsa.GenerateKey(rand.Reader, 2048)
	small, _ := rsa.GenerateKey(rand.Reader, 1024)
	ek, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	rsaKey := func(k *rsa.PublicKey, kid string, e []byte) map[string]string {
		return map[string]string{"kty": "RSA", "kid": kid, "n": e64(k.N.Bytes()), "e": e64(e)}
	}
	ex, ey := ek.PublicKey.X.FillBytes(make([]byte, 32)), ek.PublicKey.Y.FillBytes(make([]byte, 32))
	keys := []map[string]string{
		rsaKey(&rk.PublicKey, "good-rsa", big.NewInt(65537).Bytes()),
		{"kty": "EC", "kid": "good-ec", "crv": "P-256", "x": e64(ex), "y": e64(ey)},
		{"kty": "OKP", "kid": "good-ed", "crv": "Ed25519", "x": e64(pub)},
		rsaKey(&small.PublicKey, "short", big.NewInt(65537).Bytes()),
		{"kty": "RSA", "kid": "over-8192", "n": e64(bytes.Repeat([]byte{0xff}, 1025)), "e": "AQAB"},
		rsaKey(&rk.PublicKey, "even-e", big.NewInt(65536).Bytes()),
		rsaKey(&rk.PublicKey, "e-1", []byte{1}),
		rsaKey(&rk.PublicKey, "e-long", []byte{1, 0, 0, 0, 1}),
		{"kty": "EC", "kid": "p384", "crv": "P-384", "x": e64(ex), "y": e64(ey)},
		{"kty": "EC", "kid": "off-curve", "crv": "P-256", "x": e64(ex), "y": e64(make([]byte, 32))},
		{"kty": "EC", "kid": "short-x", "crv": "P-256", "x": e64(ex[:31]), "y": e64(ey)},
		{"kty": "OKP", "kid": "x25519", "crv": "X25519", "x": e64(pub)},
		{"kty": "OKP", "kid": "short-ed", "crv": "Ed25519", "x": e64(pub[:31])},
		{"kty": "oct", "kid": "hmac", "k": "c2VjcmV0"},
		{"kty": "OKP", "kid": "enc", "crv": "Ed25519", "x": e64(pub), "use": "enc"},
		{"kty": "OKP", "kid": "twice", "crv": "Ed25519", "x": e64(pub)},
		{"kty": "OKP", "kid": "twice", "crv": "Ed25519", "x": e64(pub)},
		{"kty": "RSA", "kid": "bad-b64", "n": "!!", "e": "AQAB"},
	}
	raw, _ := json.Marshal(map[string]any{"keys": keys})
	got, err := ParseJWKS(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got["good-rsa"] == nil || got["good-ec"] == nil || got["good-ed"] == nil {
		names := []string{}
		for k := range got {
			names = append(names, k)
		}
		t.Fatalf("kept %v, want the three good keys", names)
	}
	for _, bad := range [][]byte{[]byte(`[]`), []byte(`{"keys":`), []byte(`{"keys":[` + strings.Repeat(`{},`, 32) + `{}]}`), []byte(`{"keys":[]` + strings.Repeat(" ", 65<<10) + `}`)} {
		if _, err := ParseJWKS(bad); err == nil {
			t.Fatalf("JWKS %.30q accepted", bad)
		}
	}
}

func TestParseDiscoveryRefusals(t *testing.T) {
	const iss = "https://idp.example"
	base := map[string]any{"issuer": iss, "authorization_endpoint": iss + "/a", "token_endpoint": iss + "/t", "jwks_uri": iss + "/j"}
	enc := func(mod func(map[string]any)) []byte {
		m := map[string]any{}
		for k, v := range base {
			m[k] = v
		}
		mod(m)
		b, _ := json.Marshal(m)
		return b
	}
	if _, err := ParseDiscovery(enc(func(map[string]any) {}), iss); err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string][]byte{
		"no S256":        enc(func(m map[string]any) { m["code_challenge_methods_supported"] = []string{"plain"} }),
		"http userinfo":  enc(func(m map[string]any) { m["userinfo_endpoint"] = "http://idp.example/u" }),
		"http end":       enc(func(m map[string]any) { m["end_session_endpoint"] = "http://idp.example/e" }),
		"no jwks":        enc(func(m map[string]any) { delete(m, "jwks_uri") }),
		"issuer slash":   enc(func(m map[string]any) { m["issuer"] = iss + "/" }),
		"duplicate":      []byte(`{"issuer":"https://idp.example","issuer":"https://idp.example"}`),
		"in capitals":    enc(func(m map[string]any) { m["Token_Endpoint"] = "https://other.example/t" }),
		"too large":      append(enc(func(map[string]any) {}), strings.Repeat(" ", 65<<10)...),
		"not an object":  []byte(`[]`),
		"jwks with user": enc(func(m map[string]any) { m["jwks_uri"] = "https://u:p@idp.example/j" }),
	} {
		if _, err := ParseDiscovery(raw, iss); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestCheckAddr(t *testing.T) {
	for addr, private := range map[string]bool{
		"8.8.8.8:443": false, "[2606:4700::1111]:443": false,
		"127.0.0.1:443": true, "10.1.2.3:443": true, "192.168.1.1:443": true, "172.16.0.1:443": true,
		"169.254.169.254:80": true, "100.64.0.1:443": true, "[::1]:443": true, "[fe80::1]:443": true, "[fd00::1]:443": true,
		"[::ffff:127.0.0.1]:443": true,
		"0.1.2.3:443":            true, "198.18.0.1:443": true, "192.0.0.8:443": true, "240.0.0.1:443": true,
		"[64:ff9b::7f00:1]:443": true, "[64:ff9b::a00:1]:443": true, "[2002:7f00:1::1]:443": true, "[2002:c0a8:101::1]:443": true,
		"[fec0::1]:443": true, "[64:ff9b::808:808]:443": false, "[2002:808:808::1]:443": false,
	} {
		err := checkAddr(addr, false)
		if (err != nil) != private {
			t.Errorf("%s: %v", addr, err)
		}
		if private && checkAddr(addr, true) != nil {
			t.Errorf("%s refused with allow_private", addr)
		}
	}
	for _, addr := range []string{"0.0.0.0:443", "[::]:443", "224.0.0.1:443", "[ff02::1]:443", "nohost", "name.example:443"} {
		if checkAddr(addr, true) == nil {
			t.Errorf("%s accepted even with allow_private", addr)
		}
	}
}

func writeFile(t *testing.T, body []byte, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(p, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSecretAndKeyFiles(t *testing.T) {
	if s, err := ReadSecretFile(writeFile(t, []byte("  s3cret\n"), 0o600)); err != nil || s != "s3cret" {
		t.Fatalf("secret %q %v", s, err)
	}
	for name, p := range map[string]string{
		"group readable": writeFile(t, []byte("s"), 0o640),
		"empty":          writeFile(t, []byte(" \n"), 0o600),
		"too large":      writeFile(t, make([]byte, 5000), 0o600),
		"missing":        filepath.Join(t.TempDir(), "none"),
		"a directory":    t.TempDir(),
	} {
		if _, err := ReadSecretFile(p); err == nil {
			t.Errorf("secret file %s accepted", name)
		}
	}
	pk := func(k any) []byte {
		der, err := x509.MarshalPKCS8PrivateKey(k)
		if err != nil {
			t.Fatal(err)
		}
		return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	}
	ek, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	_, edk, _ := ed25519.GenerateKey(rand.Reader)
	for name, k := range map[string]any{"P-256": ek, "Ed25519": edk} {
		s, err := LoadClientKey(writeFile(t, pk(k), 0o600))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := SignJWS(s, map[string]string{"alg": "x"}, map[string]string{"a": "b"}); err != nil {
			t.Fatalf("%s sign: %v", name, err)
		}
	}
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	rk, _ := rsa.GenerateKey(rand.Reader, 2048)
	ecDER, _ := x509.MarshalECPrivateKey(ek)
	for name, body := range map[string][]byte{
		"P-384":       pk(p384),
		"RSA":         pk(rk),
		"SEC1 PEM":    pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: ecDER}),
		"not PEM":     []byte("junk"),
		"bad PKCS#8":  pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte{1, 2, 3}}),
		"public only": pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: []byte{1}}),
	} {
		if _, err := LoadClientKey(writeFile(t, body, 0o600)); err == nil {
			t.Errorf("client key %s accepted", name)
		}
	}
	if _, err := LoadClientKey(writeFile(t, pk(ek), 0o644)); err == nil {
		t.Error("a world-readable client key accepted")
	}
	if _, err := SignJWS(rk, map[string]string{}, nil); err == nil {
		t.Error("SignJWS took an RSA key")
	}
}
