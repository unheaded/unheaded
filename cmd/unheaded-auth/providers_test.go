// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// S-FEDERATE Step 84: the providers file is read strictly, and the policy
// blocks of later phases are checked now.

const testIssuerURL = "https://auth.example.org"

type provFiles struct {
	dir, secret, key string
}

func newProvFiles(t *testing.T) provFiles {
	t.Helper()
	d := t.TempDir()
	pf := provFiles{dir: d, secret: filepath.Join(d, "acme.secret"), key: filepath.Join(d, "acme.key")}
	if err := os.WriteFile(pf.secret, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	if err := os.WriteFile(pf.key, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return pf
}

func (pf provFiles) write(t *testing.T, body string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(pf.dir, "providers.yaml")
	body = strings.ReplaceAll(body, "SECRET", pf.secret)
	body = strings.ReplaceAll(body, "KEY", pf.key)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

const goodProviders = `providers:
  - id: acme
    label: Acme
    issuer: https://acme.example.com
    client_id: kingdom
    client_secret_file: SECRET
    scopes: [profile, email, groups]
  - id: corp
    issuer: https://login.microsoftonline.com/11111111-2222-3333-4444-555555555555/v2.0
    client_id: kingdom
    private_key_file: KEY
    jit: true
    admit:
      tenants: [11111111-2222-3333-4444-555555555555]
      groups: [g-ops]
    roles:
      g-ops: operator
      g-read: viewer
    default_role: observer
    max_new_per_hour: 5
    max_users: 50
    scim:
      enabled: true
      allow_from: [192.0.2.0/24]
`

func TestProvidersLoad(t *testing.T) {
	pf := newProvFiles(t)
	ps, err := loadProviders(pf.write(t, goodProviders, 0o600), testIssuerURL)
	if err != nil {
		t.Fatal(err)
	}
	if len(ps.list) != 2 {
		t.Fatalf("providers %d", len(ps.list))
	}
	a := ps.byID["acme"]
	if a.rp.ClientSecret != "s3cret" || a.rp.RedirectURI != testIssuerURL+"/federation/acme/callback" || a.Label != "Acme" || a.JIT {
		t.Fatalf("acme %+v", a)
	}
	c := ps.byID["corp"]
	if c.rp.ClientKey == nil || !c.JIT || c.MaxNewPerHour != 5 || c.MaxUsers != 50 || c.Roles["g-ops"] != "operator" || c.DefaultRole != "observer" || !c.SCIM.Enabled {
		t.Fatalf("corp %+v", c)
	}
	if a.MaxNewPerHour != defaultMaxNewPerHour || a.MaxUsers != defaultMaxUsers || a.Label != "Acme" || ps.byID["corp"].Label != "corp" {
		t.Fatalf("defaults: %d %d %q", a.MaxNewPerHour, a.MaxUsers, ps.byID["corp"].Label)
	}
}

func TestProvidersAbsentFileMeansNone(t *testing.T) {
	ps, err := loadProviders(filepath.Join(t.TempDir(), "none.yaml"), testIssuerURL)
	if err != nil || len(ps.list) != 0 {
		t.Fatalf("%v %d", err, len(ps.list))
	}
}

func TestProvidersRefused(t *testing.T) {
	pf := newProvFiles(t)
	one := func(extra string) string {
		return "providers:\n  - id: acme\n    issuer: https://acme.example.com\n    client_id: kingdom\n    client_secret_file: SECRET\n" + extra
	}
	google := "providers:\n  - id: g\n    issuer: https://accounts.google.com\n    client_id: kingdom\n    client_secret_file: SECRET\n"
	entra := func(tenant, extra string) string {
		return "providers:\n  - id: ms\n    issuer: https://login.microsoftonline.com/" + tenant + "/v2.0\n    client_id: kingdom\n    client_secret_file: SECRET\n" + extra
	}
	var seventeen strings.Builder
	for i := range maxProviders + 1 {
		fmt.Fprintf(&seventeen, "  - id: p%d\n    issuer: https://p%d.example.com\n    client_id: k\n    client_secret_file: SECRET\n", i, i)
	}
	cases := map[string]string{
		"an inline secret":               one("    client_secret: s3cret\n"),
		"an unknown key":                 one("    colour: blue\n"),
		"both client auths":              one("    private_key_file: KEY\n"),
		"no client auth":                 "providers:\n  - id: acme\n    issuer: https://acme.example.com\n    client_id: kingdom\n",
		"a duplicate id":                 one("  - id: acme\n    issuer: https://b.example.com\n    client_id: k\n    client_secret_file: SECRET\n"),
		"the reserved id local":          strings.Replace(one(""), "id: acme", "id: local", 1),
		"an id with a colon":             strings.Replace(one(""), "id: acme", "id: \"a:b\"", 1),
		"an uppercase id":                strings.Replace(one(""), "id: acme", "id: Acme", 1),
		"an http issuer":                 strings.Replace(one(""), "https://acme", "http://acme", 1),
		"no client id":                   strings.Replace(one(""), "    client_id: kingdom\n", "", 1),
		"default_role admin":             one("    default_role: admin\n"),
		"default_role service":           one("    default_role: service\n"),
		"a mapping to service":           one("    roles:\n      g1: service\n"),
		"a mapping from an empty id":     one("    roles:\n      \"\": operator\n"),
		"a foreign redirect URI":         one("    redirect_uri: https://evil.example/cb\n"),
		"a missing secret file":          strings.Replace(one(""), "SECRET", "/nonexistent/secret", 1),
		"a missing pinned CA":            one("    pinned_ca: /nonexistent/ca.pem\n"),
		"Google, jit, no tenants":        google + "    jit: true\n",
		"Entra, jit, no tenants":         entra("11111111-2222-3333-4444-555555555555", "    jit: true\n"),
		"Entra on common":                entra("common", ""),
		"Entra on organizations":         entra("organizations", ""),
		"Entra on consumers":             entra("consumers", ""),
		"an e-mail rule alone":           one("    jit: true\n    admit:\n      email_domains: [example.org]\n"),
		"a bad CIDR for SCIM":            one("    scim:\n      enabled: true\n      allow_from: [not-a-cidr]\n"),
		"a negative cap":                 one("    max_new_per_hour: -1\n"),
		"a cap past its bound":           one("    max_users: 1000000\n"),
		"public mode without the top":    one("    admit:\n      public: true\n    public:\n      role: observer\n"),
		"a public role past observer":    "public_signin: true\n" + one("    admit:\n      public: true\n    public:\n      role: operator\n"),
		"a public provider with SCIM":    "public_signin: true\n" + one("    admit:\n      public: true\n    scim:\n      enabled: true\n"),
		"a public provider's mappings":   "public_signin: true\n" + one("    admit:\n      public: true\n    roles:\n      g1: operator\n"),
		"a public provider's scopes":     "public_signin: true\n" + one("    scopes: [profile, email, groups]\n    admit:\n      public: true\n"),
		"two documents":                  one("") + "---\nproviders: []\n",
		"jit with no admit block":        one("    jit: true\n    default_role: operator\n"),
		"jit, nobody named":              one("    jit: true\n"),
		"an empty tenant":                one("    jit: true\n    admit:\n      tenants: [\"\"]\n"),
		"anyone, operator by default":    one("    jit: true\n    admit:\n      anyone: true\n    default_role: operator\n"),
		"Google, jit for anyone":         google + "    jit: true\n    admit:\n      anyone: true\n",
		"an e-mail rule and anyone":      one("    jit: true\n    admit:\n      anyone: true\n      email_domains: [example.org]\n"),
		"a label too long":               one("    label: " + strings.Repeat("l", 65) + "\n"),
		"a pinned CA that is none":       one("    pinned_ca: SECRET\n"),
		"more SCIM disables than can be": one("    scim:\n      enabled: true\n      max_disables_per_hour: 1001\n"),
		"seventeen providers":            "providers:\n" + seventeen.String(),
		"no room for the public":         "public_signin: true\npublic:\n  max_users_total: -1\n" + one(""),
		"another id_path":                "public_signin: true\nproviders:\n  - id: gh\n    kind: github\n    client_id: k\n    client_secret_file: SECRET\n    id_path: login\n    admit:\n      public: true\n",
		"anyone with a mapping":          one("    jit: true\n    admit:\n      anyone: true\n    roles:\n      g: viewer\n"),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := loadProviders(pf.write(t, body, 0o600), testIssuerURL); err == nil {
				t.Fatalf("%s accepted", name)
			}
		})
	}
	// Entra on common is refused in public mode too: its tokens name the
	// person's own tenant as iss, which never equals ".../common/v2.0" byte
	// for byte, so such an entry could not log anyone in.
	pub := "public_signin: true\n" + entra("common", "    admit:\n      public: true\n    public:\n      role: observer\n")
	if _, err := loadProviders(pf.write(t, pub, 0o600), testIssuerURL); err == nil {
		t.Fatal("Entra on common in public mode accepted")
	}
	// Google with jit and a tenant list: accepted.
	if _, err := loadProviders(pf.write(t, google+"    jit: true\n    admit:\n      tenants: [example.org]\n", 0o600), testIssuerURL); err != nil {
		t.Fatalf("Google with tenants: %v", err)
	}
	// admit.anyone with observer: accepted.
	if _, err := loadProviders(pf.write(t, one("    jit: true\n    admit:\n      anyone: true\n    default_role: observer\n"), 0o600), testIssuerURL); err != nil {
		t.Fatalf("admit.anyone, observer: %v", err)
	}
	// An e-mail rule beside a tenant rule: accepted.
	if _, err := loadProviders(pf.write(t, one("    jit: true\n    admit:\n      groups: [g1]\n      email_domains: [example.org]\n"), 0o600), testIssuerURL); err != nil {
		t.Fatalf("an e-mail rule beside groups: %v", err)
	}
}

func TestProvidersFileModeWiderThan0600Refused(t *testing.T) {
	pf := newProvFiles(t)
	for _, m := range []os.FileMode{0o640, 0o644, 0o604} {
		if _, err := loadProviders(pf.write(t, goodProviders, m), testIssuerURL); err == nil {
			t.Fatalf("mode %04o accepted", m)
		}
	}
}
