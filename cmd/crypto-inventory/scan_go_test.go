// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import (
	"crypto/tls"
	"strings"
	"testing"

	pqtls "unheaded/pkg/tls"
)

// fixtureTree loads a testdata subtree as if it were the repository root.
func fixtureTree(t *testing.T, dir string) *Tree {
	t.Helper()
	tr, err := dirTree("testdata/" + dir)
	if err != nil {
		t.Fatalf("dirTree(%s): %v", dir, err)
	}
	return tr
}

// at returns the assets at path (and line, when line > 0) of the given kind.
func at(assets []Asset, path string, line int, kind string) []Asset {
	var out []Asset
	for _, a := range assets {
		if a.Path == path && a.Kind == kind && (line == 0 || a.Line == line) {
			out = append(out, a)
		}
	}
	return out
}

// one asserts exactly one asset matches and returns it.
func one(t *testing.T, assets []Asset, path string, line int, kind string) Asset {
	t.Helper()
	got := at(assets, path, line, kind)
	if len(got) != 1 {
		var refs []string
		for _, a := range assets {
			if a.Path == path {
				refs = append(refs, a.Ref()+"="+a.PQStatus)
			}
		}
		t.Fatalf("want 1 %s asset at %s:%d, got %d (assets in file: %v)", kind, path, line, len(got), refs)
	}
	return got[0]
}

func scanGoFixtures(t *testing.T) []Asset {
	t.Helper()
	assets, err := scanGo(fixtureTree(t, "go"))
	if err != nil {
		t.Fatalf("scanGo: %v", err)
	}
	return assets
}

func TestScanGo_Classification(t *testing.T) {
	assets := scanGoFixtures(t)
	tests := []struct {
		name   string
		path   string
		line   int
		kind   string
		status string
	}{
		{"(a) classical curve pin", "pkg/fx/a_classical.go", 8, kindTLSConfig, pqClassical},
		{"(b) nil curves + TLS 1.3", "pkg/fx/b_hybrid.go", 8, kindTLSConfig, pqHybrid},
		{"(c) server with a 1.2 floor", "pkg/fx/c_floor12.go", 9, kindTLSConfig, pqHybridOpp},
		{"(d) aliased import", "pkg/fx/d_alias.go", 8, kindTLSConfig, pqClassical},
		{"(e) literal before the assignment", "pkg/fx/e_assign.go", 9, kindTLSConfig, pqHybrid},
		{"(e) curve pin by assignment", "pkg/fx/e_assign.go", 10, kindTLSGroups, pqClassical},
		{"MaxVersion 1.2 by assignment", "pkg/fx/e_assign.go", 16, kindTLSCap, pqClassical},
		{"(f) grpc server creds from files", "pkg/fx/f_grpc.go", 12, kindGRPCCreds, pqHybridOpp},
		{"(g) hybrid-only list", "pkg/fx/g_strict.go", 8, kindTLSConfig, pqHybridStrict},
		{"pure ML-KEM group", "pkg/fx/g_pqonly.go", 11, kindTLSConfig, pqOnly},
		{"hybrid first, classical fallback", "pkg/fx/g_strict.go", 14, kindTLSConfig, pqHybrid},
		{"(i) ML-DSA-65 import", "pkg/fx/i_mldsa.go", 5, kindSigImport, pqSignature},
		{"(n) the in-tree signing package", "pkg/fx/n_mlsig.go", 5, kindSigImport, pqSignature},
		{"(j) Ed25519 import", "pkg/fx/j_ed25519.go", 5, kindSigImport, pqClassicalSig},
		{"in-tree PQC wrapper, ML-DSA-65", "pkg/fx/l_pqc.go", 5, kindSigImport, pqSignature},
		{"floor via another struct's MinVersion", "pkg/fx/k_floorfield.go", 15, kindTLSFloor, pqHybridOpp},
		{"//go:debug kill switch", "cmd/godebugfx/main.go", 3, kindGodebug, pqClassical},
		{"GODEBUG kill switch in a string", "pkg/fx/k_floorfield.go", 20, kindGodebug, pqClassical},
		{"third-party SMTP relay", "cmd/alert-mailer/smtp.go", 8, kindTLSConfig, pqHybridOpp},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := one(t, assets, tt.path, tt.line, tt.kind)
			if a.PQStatus != tt.status {
				t.Errorf("%s: pq-status = %q, want %q (detail %q)", a.Ref(), a.PQStatus, tt.status, a.Detail)
			}
			if a.Scanner != "go" {
				t.Errorf("%s: scanner = %q, want go", a.Ref(), a.Scanner)
			}
		})
	}
}

// TestScanGo_ProfileCalls: a literal handed to pkg/tls ApplyStrict or
// ApplyPreferred (directly, or through the variable or field it was stored
// in) is classified by the profile, which overrides its own floor and groups.
func TestScanGo_ProfileCalls(t *testing.T) {
	assets := scanGoFixtures(t)
	tests := []struct {
		name, path   string
		line         int
		status       string
		floor, group string
	}{
		{"(m) ApplyStrict on a literal argument", "pkg/fx/m_apply.go", 13, pqHybridStrict, "1.3", "SecP384r1MLKEM1024,MLKEM1024"},
		{"(m) ApplyPreferred through a variable", "pkg/fx/m_apply.go", 20, pqHybridStrict, "1.3", "SecP384r1MLKEM1024,MLKEM1024,X25519MLKEM768"},
		{"(m) unrelated literal in the same function", "pkg/fx/m_apply.go", 23, pqHybridOpp, "1.2", ""},
		{"(m) ApplyStrict on a field, run-time floor", "pkg/fx/m_apply.go", 36, pqHybridStrict, "1.3", "SecP384r1MLKEM1024,MLKEM1024"},
		{"(n) bare call inside pkg/tls", "pkg/tls/n_bare.go", 11, pqHybridStrict, "1.3", "SecP384r1MLKEM1024,MLKEM1024"},
		{"(m) ApplyBrowser on a literal argument", "pkg/fx/m_apply.go", 44, pqHybridStrict, "1.3", "SecP384r1MLKEM1024,MLKEM1024,X25519MLKEM768"},
		{"(m) ApplyOutbound keeps a 1.3 floor and Go's groups", "pkg/fx/m_apply.go", 49, pqHybrid, "1.3", ""},
		{"(m) ApplyOutbound raises no floor to 1.2", "pkg/fx/m_apply.go", 54, pqHybridOpp, "1.2", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := one(t, assets, tt.path, tt.line, kindTLSConfig)
			if a.PQStatus != tt.status || a.Floor != tt.floor || strings.Join(a.Groups, ",") != tt.group {
				t.Errorf("%s: status=%q floor=%q groups=%v, want %q %q %q (detail %q)",
					a.Ref(), a.PQStatus, a.Floor, a.Groups, tt.status, tt.floor, tt.group, a.Detail)
			}
			if len(rulesFor(a)) != 0 && tt.status != pqHybridOpp {
				t.Errorf("%s: lint rules %v on a profiled config", a.Ref(), rulesFor(a))
			}
		})
	}
}

// TestStrictGroupsMatchPkgTLS keeps the scanner's copies of the profiles'
// lists in step with pkg/tls StrictKEX() and BrowserKEX().
func TestStrictGroupsMatchPkgTLS(t *testing.T) {
	for name, pair := range map[string][2][]string{
		"strict":  {names(pqtls.StrictKEX()), strictGroups},
		"browser": {names(pqtls.BrowserKEX()), browserGroups},
	} {
		if strings.Join(pair[0], ",") != strings.Join(pair[1], ",") {
			t.Fatalf("%s: pkg/tls has %v, the scanner %v", name, pair[0], pair[1])
		}
	}
	for groups, want := range map[string]string{
		"SecP384r1MLKEM1024,MLKEM1024":                       "yes",
		"MLKEM1024":                                          "yes",
		"SecP384r1MLKEM1024,MLKEM1024,X25519MLKEM768":        "partial",
		"SecP384r1MLKEM1024,MLKEM1024,X25519MLKEM768,X25519": "",
		"X25519MLKEM768":                                     "",
		"":                                                   "",
	} {
		var g []string
		if groups != "" {
			g = strings.Split(groups, ",")
		}
		if got := cnsaTLS(g); got != want {
			t.Errorf("cnsaTLS(%v) = %q, want %q", g, got, want)
		}
	}
}

func TestScanGo_IgnoresTestFiles(t *testing.T) {
	for _, a := range scanGoFixtures(t) {
		if strings.HasSuffix(a.Path, "_test.go") {
			t.Errorf("(h) %s inventoried; _test.go files must be ignored", a.Ref())
		}
	}
}

func TestScanGo_Owner(t *testing.T) {
	assets := scanGoFixtures(t)
	if a := one(t, assets, "cmd/alert-mailer/smtp.go", 8, kindTLSConfig); a.Owner != ownerThirdParty {
		t.Errorf("SMTP relay owner = %q, want %q", a.Owner, ownerThirdParty)
	}
	if a := one(t, assets, "pkg/fx/c_floor12.go", 9, kindTLSConfig); a.Owner != ownerFirstParty {
		t.Errorf("first-party server owner = %q, want %q", a.Owner, ownerFirstParty)
	}
}

func TestScanGo_AlgorithmDetails(t *testing.T) {
	assets := scanGoFixtures(t)
	ml := one(t, assets, "pkg/fx/i_mldsa.go", 5, kindSigImport)
	if ml.ParamSet != "ML-DSA-65" || ml.NISTLevel != 3 || ml.Primitive != primSignature || ml.CNSA2 {
		t.Errorf("ML-DSA-65 asset = %+v", ml)
	}
	if site := one(t, assets, "pkg/fx/n_mlsig.go", 5, kindSigImport); site.ParamSet != "ML-DSA-87" || site.NISTLevel != 5 || !site.CNSA2 {
		t.Errorf("pkg/crypto/mlsig site = %+v", site)
	}
	ed := one(t, assets, "pkg/fx/j_ed25519.go", 5, kindSigImport)
	if ed.ParamSet != "Ed25519" || ed.NISTLevel != 0 {
		t.Errorf("Ed25519 asset = %+v", ed)
	}
}

func TestScanGo_RecordsGroups(t *testing.T) {
	a := one(t, scanGoFixtures(t), "pkg/fx/a_classical.go", 8, kindTLSConfig)
	if got := strings.Join(a.Groups, ","); got != "X25519,CurveP256" {
		t.Errorf("groups = %q, want X25519,CurveP256", got)
	}
}

func TestClassifyTLS(t *testing.T) {
	tests := []struct {
		name     string
		min, max string
		groups   []string
		dynamic  bool
		want     string
	}{
		{"default everything", "", "", nil, false, pqHybridOpp},
		{"1.3 floor", "1.3", "", nil, false, pqHybrid},
		{"1.2 floor", "1.2", "", nil, false, pqHybridOpp},
		{"1.0 floor", "1.0", "", nil, false, pqHybridOpp},
		{"max 1.2", "1.3", "1.2", nil, false, pqClassical},
		{"max 1.3", "1.2", "1.3", nil, false, pqHybridOpp},
		{"classical list", "1.3", "", []string{"X25519"}, false, pqClassical},
		{"strict list", "1.2", "", []string{"X25519MLKEM768", "SecP256r1MLKEM768"}, false, pqHybridStrict},
		{"mixed list 1.3", "1.3", "", []string{"X25519MLKEM768", "X25519"}, false, pqHybrid},
		{"mixed list 1.2", "1.2", "", []string{"X25519MLKEM768", "X25519"}, false, pqHybridOpp},
		{"pure ML-KEM", "1.3", "", []string{"MLKEM1024"}, false, pqOnly},
		{"dynamic groups", "1.3", "", nil, true, pqUnknown},
		{"empty list literal = default", "1.3", "", []string{}, false, pqHybrid},
		{"floor set at run time", dynamic, "", nil, false, pqUnknown},
		{"floor at run time, strict list", dynamic, "", []string{"X25519MLKEM768"}, false, pqHybridStrict},
		{"the CNSA strict list", "1.3", "", []string{"SecP384r1MLKEM1024", "MLKEM1024"}, false, pqHybridStrict},
		{"the browser list", "1.3", "", []string{"SecP384r1MLKEM1024", "MLKEM1024", "X25519MLKEM768"}, false, pqHybridStrict},
		{"the browser list with an excepted classical group", "1.3", "", []string{"SecP384r1MLKEM1024", "MLKEM1024", "X25519MLKEM768", "X25519"}, false, pqHybrid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := classifyTLS(tt.min, tt.max, tt.groups, tt.dynamic); got != tt.want {
				t.Errorf("classifyTLS(%q,%q,%v,%v) = %q, want %q", tt.min, tt.max, tt.groups, tt.dynamic, got, tt.want)
			}
		})
	}
}

func TestIsHybridGroup(t *testing.T) {
	for _, g := range []string{"X25519MLKEM768", "SecP256r1MLKEM768", "SecP384r1MLKEM1024"} {
		if !isHybridGroup(g) {
			t.Errorf("%s should be hybrid", g)
		}
	}
	for _, g := range []string{"X25519", "CurveP256", "CurveP384", "CurveP521", "MLKEM1024", "", "x25519mlkem768"} {
		if isHybridGroup(g) {
			t.Errorf("%q should not be hybrid", g)
		}
	}
}

func TestScanGo_ParseErrorIsLoud(t *testing.T) {
	tr := &Tree{Root: t.TempDir(), Files: []string{"bad.go"}}
	writeFile(t, tr.Root, "bad.go", "package x\nfunc {")
	if _, err := scanGo(tr); err == nil {
		t.Fatal("a file that does not parse must fail the scan, not vanish from it")
	}
}

// TestScanGo_SymmetricKDFHash: AEAD, KDF and SHA-3 imports are inventoried
// with the CycloneDX primitive of their class (D-34).
func TestScanGo_SymmetricKDFHash(t *testing.T) {
	assets := scanGoFixtures(t)
	tests := []struct {
		name, path string
		line       int
		kind, prim string
		param      string
	}{
		{"(o) x/crypto chacha20poly1305", "pkg/fx/o_aead.go", 5, kindAEADImport, primAE, "ChaCha20-Poly1305"},
		{"(p) crypto/hkdf", "pkg/fx/p_kdf.go", 6, kindKDFImport, primKDF, "HKDF"},
		{"(p) x/crypto argon2", "pkg/fx/p_kdf.go", 8, kindKDFImport, primKDF, "Argon2"},
		{"(p) x/crypto hkdf, aliased", "pkg/fx/p_kdf.go", 9, kindKDFImport, primKDF, "HKDF"},
		{"(q) crypto/aes with cipher.NewGCM", "pkg/fx/q_aesgcm.go", 6, kindAEADImport, primAE, "AES-GCM"},
		{"(s) crypto/sha3", "pkg/fx/s_sha3.go", 6, kindHashImport, primHash, "SHA-3"},
		{"(s) x/crypto sha3, aliased", "pkg/fx/s_sha3.go", 8, kindHashImport, primHash, "SHA-3"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := one(t, assets, tt.path, tt.line, tt.kind)
			if a.AssetType != assetAlgorithm || a.Primitive != tt.prim || a.ParamSet != tt.param {
				t.Errorf("%s: type=%q primitive=%q param=%q, want %q %q %q", a.Ref(), a.AssetType, a.Primitive, a.ParamSet, assetAlgorithm, tt.prim, tt.param)
			}
			if a.PQStatus != pqNA || a.Owner != ownerFirstParty || a.NISTLevel != -1 {
				t.Errorf("%s: pq-status=%q owner=%q level=%d, want %q %q -1", a.Ref(), a.PQStatus, a.Owner, a.NISTLevel, pqNA, ownerFirstParty)
			}
			if len(rulesFor(a)) != 0 {
				t.Errorf("%s: lint rules %v on a symmetric, KDF or hash import", a.Ref(), rulesFor(a))
			}
		})
	}
}

// TestScanGo_AESWithoutGCMIsABlockCipher: crypto/aes with no GCM in the
// file is still listed, as a block cipher whose mode the file does not show.
func TestScanGo_AESWithoutGCMIsABlockCipher(t *testing.T) {
	assets := scanGoFixtures(t)
	a := one(t, assets, "pkg/fx/r_aesraw.go", 5, kindCipherImport)
	if a.Primitive != primBlockCipher || a.ParamSet != "AES" || !strings.Contains(a.Detail, "mode") {
		t.Errorf("raw AES asset = %+v", a)
	}
	if got := at(assets, "pkg/fx/r_aesraw.go", 0, kindAEADImport); len(got) != 0 {
		t.Errorf("crypto/aes without GCM was called an AEAD: %v", got)
	}
	if got := at(assets, "pkg/fx/q_aesgcm.go", 0, kindCipherImport); len(got) != 0 {
		t.Errorf("crypto/aes with GCM was listed twice: %v", got)
	}
}

// TestScanGo_SHA256AloneIsNotInventoried: crypto/sha256 and crypto/sha512
// are digests everywhere in this tree (content ids, cache keys, signature
// pre-hashes). A row per import would bury the constructions, so SHA-2
// from the standard library gives no row. The choice is deliberate.
func TestScanGo_SHA256AloneIsNotInventoried(t *testing.T) {
	for _, a := range scanGoFixtures(t) {
		if a.Path == "pkg/fx/t_sha256.go" {
			t.Errorf("a stdlib SHA-2 import was inventoried: %s (%s)", a.Ref(), a.Name)
		}
	}
}

// TestGoCryptoImports_TableIsConsistent: every symmetric, KDF and hash entry
// carries the CycloneDX primitive of its kind, a name, and no security level
// (the level belongs to the key size, which the import does not show).
func TestGoCryptoImports_TableIsConsistent(t *testing.T) {
	want := map[string]string{kindAEADImport: primAE, kindKDFImport: primKDF, kindHashImport: primHash}
	seen := map[string]int{}
	for pkg, spec := range goCryptoImports {
		prim, ok := want[spec.kind]
		if !ok {
			continue
		}
		seen[spec.kind]++
		if spec.primitive != prim || spec.name == "" || spec.param == "" || spec.level != -1 || spec.cnsa2 {
			t.Errorf("%s: %+v, want primitive %q, a name, a parameter set, level -1", pkg, spec, prim)
		}
	}
	for kind := range want {
		if seen[kind] == 0 {
			t.Errorf("no %s entry in the import table", kind)
		}
	}
	for pkg := range goCryptoImports {
		if pkg == "crypto/sha256" || pkg == "crypto/sha512" {
			t.Errorf("%s is in the import table; stdlib SHA-2 is left out on purpose", pkg)
		}
	}
}

func names(ids []tls.CurveID) []string {
	var out []string
	for _, id := range ids {
		out = append(out, id.String())
	}
	return out
}

// TestScanGo_OutboundFloorIsThirdParty: the TLS 1.2 floor inside pkg/tls's
// ApplyOutbound belongs to a client of somebody else's server; the same
// assignment in another function of the package is first-party and linted.
func TestScanGo_OutboundFloorIsThirdParty(t *testing.T) {
	assets := scanGoFixtures(t)
	in := one(t, assets, "pkg/tls/n_bare.go", 19, kindTLSFloor)
	if in.Owner != ownerThirdParty || len(rulesFor(in)) != 0 {
		t.Errorf("inside ApplyOutbound: owner %q rules %v", in.Owner, rulesFor(in))
	}
	out := one(t, assets, "pkg/tls/n_bare.go", 25, kindTLSFloor)
	if out.Owner != ownerFirstParty || len(rulesFor(out)) == 0 {
		t.Errorf("outside ApplyOutbound: owner %q rules %v", out.Owner, rulesFor(out))
	}
}
