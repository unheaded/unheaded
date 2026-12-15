// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/crypto/mlsig"
	"unheaded/pkg/crypto/mlsig/mlsigtest"
	pqtls "unheaded/pkg/tls"
)

var now = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

const peerA, peerB = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB="

func put(t *testing.T, path string, b []byte, mode os.FileMode, age time.Duration) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, now.Add(-age), now.Add(-age)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func has(t *testing.T, text string, lines ...string) {
	t.Helper()
	for _, l := range lines {
		if !strings.Contains(text, l+"\n") {
			t.Errorf("no line %q in\n%s", l, text)
		}
	}
}

func fakeHost(t *testing.T) runner {
	t.Helper()
	sshd, err := os.ReadFile("testdata/sshd-T.west.txt")
	if err != nil {
		t.Fatal(err)
	}
	return func(path string, args ...string) ([]byte, error) {
		switch strings.Join(append([]string{path}, args...), " ") {
		case "/usr/sbin/sshd -T":
			return sshd, nil
		case "/usr/bin/wg show wg0 latest-handshakes":
			return []byte(peerA + "\t1797310134\n" + peerB + "\t1797300000\n"), nil
		}
		return nil, fmt.Errorf("a command outside the list: %s %v", path, args)
	}
}

const day = 24 * time.Hour

func testDirs(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, kind := range map[string]pqtls.Kind{"browser": pqtls.KindBrowser, "mesh": pqtls.KindMesh} {
		ca, err := pqtls.NewCAOf(kind)
		if err != nil {
			t.Fatal(err)
		}
		sc, err := ca.IssueCert(pqtls.CertRequest{ServiceName: "svc", TTL: 48 * time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		put(t, filepath.Join(dir, "tls", name, "svc.pem"), sc.CertPEM, 0o644, 0)
		put(t, filepath.Join(dir, "tls", name, "svc-key.pem"), sc.KeyPEM, 0o600, 10*day)
		put(t, filepath.Join(dir, "tls", "ca-"+name+".pem"), ca.CertPEM(), 0o644, 0)
	}
	keys := filepath.Join(dir, "keys")
	put(t, filepath.Join(keys, "wotan.key"), []byte("unread"), 0o400, 34*day)
	put(t, filepath.Join(keys, "wotan.pub"), pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: []byte("x")}), 0o444, 0)
	put(t, filepath.Join(keys, "older.key"), []byte("unread"), 0o400, 400*day)
	put(t, filepath.Join(keys, "older.pub"), pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: []byte("x")}), 0o444, 0)
	put(t, filepath.Join(keys, "drift.key"), []byte("unread"), 0o400, 20*day)
	put(t, filepath.Join(keys, "drift.pub"), mlsigtest.NewKey(t).Public().Bytes(), 0o444, 0)
	put(t, filepath.Join(keys, "age.key"), []byte("unread"), 0o600, 290*day)
	put(t, filepath.Join(dir, "wg", "wg0.psk"), []byte("unread"), 0o600, 48*day)
	return dir
}

func TestCollect(t *testing.T) {
	dir := testDirs(t)
	classes, err := parseClasses("tls=" + dir + "/tls,keys=" + dir + "/keys,gone=" + dir + "/nowhere")
	if err != nil {
		t.Fatal(err)
	}
	text := collect(options{classes: classes, ifaces: []string{"wg0"}, wgDir: filepath.Join(dir, "wg"), sshd: true}, fakeHost(t), now)
	at := func(age time.Duration) string { return fmt.Sprint(now.Add(-age).Unix()) }
	has(t, text,
		`unheaded_crypto_facts_last_run_seconds `+fmt.Sprint(now.Unix()),
		`unheaded_crypto_facts_collect_error{source="sshd"} 0`,
		`unheaded_crypto_facts_collect_error{source="wireguard-wg0"} 0`,
		`unheaded_crypto_dir_readable{path_class="tls"} 1`,
		`unheaded_crypto_dir_readable{path_class="gone"} 0`,
		`unheaded_crypto_certs{path_class="tls",cert_alg="ECDSA-P384",kind="leaf"} 1`,
		`unheaded_crypto_certs{path_class="tls",cert_alg="ML-DSA-87",kind="leaf"} 1`,
		`unheaded_crypto_certs{path_class="tls",cert_alg="ECDSA-P384",kind="ca"} 1`,
		`unheaded_crypto_certs{path_class="tls",cert_alg="ML-DSA-87",kind="ca"} 1`,
		`unheaded_crypto_keys{path_class="keys",kind="service_token_key"} 2`,
		// The oldest of the two, not the last one seen.
		`unheaded_crypto_key_oldest_seconds{path_class="keys",kind="service_token_key"} `+at(400*day),
		`unheaded_crypto_key_oldest_seconds{path_class="keys",kind="signing_key"} `+at(20*day),
		`unheaded_crypto_key_oldest_seconds{path_class="keys",kind="other"} `+at(290*day),
		`unheaded_crypto_key_oldest_seconds{path_class="tls",kind="tls_key"} `+at(10*day),
		`unheaded_crypto_key_files_exposed{path_class="keys"} 0`,
		`unheaded_sshd_kex_info{algorithm="mlkem768x25519-sha256",position="1"} 1`,
		`unheaded_sshd_cipher_info{algorithm="aes128-gcm@openssh.com",position="2"} 1`,
		`unheaded_sshd_kex_classical_offered 1`,
		`unheaded_wireguard_peers{interface="wg0"} 2`,
		// The silent peer's, so one peer gone quiet shows.
		`unheaded_wireguard_latest_handshake_seconds{interface="wg0"} 1797300000`,
		`unheaded_wireguard_psk_written_seconds{interface="wg0"} `+at(48*day),
	)
	for _, secret := range []string{dir, "wotan", "unread", peerA, "svc"} {
		if strings.Contains(text, secret) {
			t.Errorf("the metrics hold %q", secret)
		}
	}
	// Each series once, each family declared once.
	seen := map[string]bool{}
	for _, l := range strings.Split(strings.TrimSpace(text), "\n") {
		k := l
		if !strings.HasPrefix(l, "#") {
			k = l[:strings.LastIndexByte(l, ' ')]
		}
		if seen[k] {
			t.Errorf("twice: %s", k)
		}
		seen[k] = true
	}
}

// One source failing is a fact of its own; the rest still appears.
func TestAFailingSourceDoesNotHideTheOthers(t *testing.T) {
	dir := testDirs(t)
	classes, _ := parseClasses("keys=" + dir + "/keys")
	text := collect(options{classes: classes, ifaces: []string{"wg0"}, wgDir: dir, sshd: true},
		func(string, ...string) ([]byte, error) { return nil, errors.New("not here") }, now)
	has(t, text,
		`unheaded_crypto_facts_collect_error{source="sshd"} 1`,
		`unheaded_crypto_facts_collect_error{source="wireguard-wg0"} 1`,
		`unheaded_crypto_keys{path_class="keys",kind="signing_key"} 1`)
	for _, absent := range []string{"unheaded_sshd_", "unheaded_wireguard_"} {
		if strings.Contains(text, absent) {
			t.Errorf("%s reported although its command failed", absent)
		}
	}
}

// A private key is never opened: one nobody can read still has an age, and a
// symlink is not followed.
func TestKeysAreOnlyStated(t *testing.T) {
	dir := t.TempDir()
	put(t, filepath.Join(dir, "locked.key"), []byte("x"), 0o000, 5*day)
	put(t, filepath.Join(t.TempDir(), "elsewhere.key"), []byte("x"), 0o644, 900*day)
	if err := os.Symlink("/etc/passwd", filepath.Join(dir, "link.key")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/ssl/certs/ca-certificates.crt", filepath.Join(dir, "link.pem")); err != nil {
		t.Fatal(err)
	}
	f := scanClass(class{"k", dir})
	if len(f.keys) != 1 || !f.keys[0].written.Equal(now.Add(-5*day)) || len(f.certs) != 0 || f.skipped != 2 {
		t.Fatalf("%+v", f)
	}
}

func TestExposedKeyFiles(t *testing.T) {
	dir := t.TempDir()
	root := os.Geteuid() == 0
	for mode, want := range map[os.FileMode]bool{0o400: false, 0o600: false, 0o644: true, 0o604: true, 0o620: true, 0o601: true, 0o640: !root} {
		p := filepath.Join(dir, fmt.Sprintf("m%o.key", mode))
		put(t, p, []byte("x"), mode, 0)
		info, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		if got := exposed(info); got != want {
			t.Errorf("mode %o: exposed %v, want %v", mode, got, want)
		}
	}
}

func TestKeyKinds(t *testing.T) {
	dir := t.TempDir()
	put(t, filepath.Join(dir, "alerts.key"), make([]byte, mlsig.SeedSize), 0o400, 0)
	put(t, filepath.Join(dir, "server.key"), []byte("xx"), 0o400, 0)
	put(t, filepath.Join(dir, "server.crt"), []byte("xx"), 0o444, 0)
	for name, want := range map[string]string{"alerts.key": keySigning, "server.key": keyTLS, "a-key.pem": keyTLS, "wg0.psk": keyWireGuardPSK, "west_private.key": keyWireGuard, "nobody.key": keyOther} {
		if got := keyKind(filepath.Join(dir, name)); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
	if keyName("west_public.key") || keyName("wotan.pub") || certName("svc-key.pem") || !certName("ca.crt") {
		t.Error("a public file taken for a private key, or a key for a certificate")
	}
}

func TestFilesPerClassAreBounded(t *testing.T) {
	dir := t.TempDir()
	for i := range maxFilesPerClass + 30 {
		put(t, filepath.Join(dir, fmt.Sprintf("k%03d.key", i)), []byte("x"), 0o400, 0)
	}
	put(t, filepath.Join(dir, "a", "b", "deep.key"), []byte("x"), 0o400, 0) // below maxDepth
	f := scanClass(class{"k", dir})
	if len(f.keys) != maxFilesPerClass || f.skipped != 30 {
		t.Fatalf("%d keys, %d skipped", len(f.keys), f.skipped)
	}
}

func TestParseSSHD(t *testing.T) {
	for host, classical := range map[string]bool{"west": true, "east": false} {
		b, err := os.ReadFile("testdata/sshd-T." + host + ".txt")
		if err != nil {
			t.Fatal(err)
		}
		lists, err := parseSSHD(b)
		if err != nil {
			t.Fatalf("%s: %v", host, err)
		}
		e := &exposition{}
		e.sshd(lists)
		has(t, e.String(), fmt.Sprintf("unheaded_sshd_kex_classical_offered %d", boolean(classical)))
	}
	for name, in := range map[string]string{
		"nothing":       "",
		"three of four": "kexalgorithms a\nciphers b\nmacs c\n",
		"a label break": "kexalgorithms a\"}\nciphers b\nmacs c\nhostkeyalgorithms d\n",
		"an empty one":  "kexalgorithms a,,b\nciphers b\nmacs c\nhostkeyalgorithms d\n",
	} {
		if l, err := parseSSHD([]byte(in)); err == nil {
			t.Errorf("%s: %v", name, l)
		}
	}
	// A classical one past the reported part still counts.
	long := "kexalgorithms " + strings.Repeat("mlkem768x25519-sha256,", maxAlgorithms+2) + "curve25519-sha256\nciphers b\nmacs c\nhostkeyalgorithms d\n"
	lists, err := parseSSHD([]byte(long))
	if err != nil {
		t.Fatal(err)
	}
	e := &exposition{}
	e.sshd(lists)
	has(t, e.String(), "unheaded_sshd_kex_classical_offered 1")
	if n := strings.Count(e.String(), "unheaded_sshd_kex_info{"); n != maxAlgorithms {
		t.Errorf("%d key exchanges reported", n)
	}
}

func TestParseHandshakes(t *testing.T) {
	for name, tc := range map[string]struct {
		in     string
		peers  int
		oldest int64
		bad    bool
	}{
		"none":            {"", 0, 0, false},
		"never":           {peerA + "\t0\n" + peerB + "\t5\n", 2, 0, false},
		"two":             {peerA + "\t9\n" + peerB + "\t5\n", 2, 5, false},
		"not a peer":      {"hello 5\n", 0, 0, true},
		"not a time":      {peerA + "\tsoon\n", 0, 0, true},
		"a negative time": {peerA + "\t-5\n", 0, 0, true},
	} {
		peers, oldest, err := parseHandshakes([]byte(tc.in))
		if peers != tc.peers || oldest != tc.oldest || (err != nil) != tc.bad {
			t.Errorf("%s: %d %d %v", name, peers, oldest, err)
		}
		if err != nil && strings.Contains(err.Error(), peerA[:8]) {
			t.Errorf("%s: the error holds a key", name)
		}
	}
}

func TestParseClassesRefusals(t *testing.T) {
	for _, in := range []string{"", "tls", "tls=relative", "T!=/x", "a=/x,a=/y", "=/x"} {
		if _, err := parseClasses(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
	if c, err := parseClasses(defaultDirs); err != nil || len(c) != 6 {
		t.Errorf("the default: %v %v", c, err)
	}
}

func TestWriteAtomicAndList(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "crypto_facts.prom")
	for _, text := range []string{"a 1\n", "b 2\n"} {
		if err := writeAtomic(p, text); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(p); string(b) != text {
			t.Fatalf("%q", b)
		}
	}
	if info, err := os.Stat(p); err != nil || info.Mode().Perm() != 0o644 {
		t.Errorf("mode %v, %v", info.Mode(), err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".crypto-facts-*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	if err := writeAtomic(filepath.Join(dir, "no", "such", "dir"), "x"); err == nil {
		t.Error("written into a directory that is not there")
	}
	host := testDirs(t)
	classes, _ := parseClasses("keys=" + host + "/keys,gone=/nowhere-at-all")
	var b bytes.Buffer
	listFiles(&b, options{classes: classes}, now)
	for _, want := range []string{"older.key", "400 days old", "signing_key", "not there"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("--list lacks %q:\n%s", want, b.String())
		}
	}
}

// testdata/west.prom is what this program says of west's sshd;
// cmd/crypto-inventory's collect-host reads the same file in its own test, so
// the two cannot drift apart. UPDATE_GOLDEN=1 rewrites it.
func TestGoldenForCollectHost(t *testing.T) {
	text := collect(options{sshd: true}, fakeHost(t), now)
	const golden = "testdata/west.prom"
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.WriteFile(golden, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != text {
		t.Errorf("the output changed; cmd/crypto-inventory reads it (sshdFromFacts). Check that, then UPDATE_GOLDEN=1\n%s", text)
	}
}
