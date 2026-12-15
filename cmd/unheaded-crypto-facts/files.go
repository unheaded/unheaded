// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"unheaded/pkg/crypto/mlsig"
	pqtls "unheaded/pkg/tls"
)

const (
	maxFilesPerClass = 64
	maxDepth         = 2 // a class's directory and the ones in it (tls/<service>/)
	maxReadBytes     = 64 << 10
)

// class is a directory and the name its files are reported under.
type class struct{ name, dir string }

// parseClasses reads "name=/dir,name=/dir".
func parseClasses(s string) ([]class, error) {
	var out []class
	seen := map[string]bool{}
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		name, dir, ok := strings.Cut(part, "=")
		if !ok || !labelRE.MatchString(name) || !filepath.IsAbs(dir) {
			return nil, fmt.Errorf("directory %q: want name=/absolute/path, the name of [a-z0-9-]", part)
		}
		if seen[name] {
			return nil, fmt.Errorf("directory name %q is given twice", name)
		}
		seen[name] = true
		out = append(out, class{name, filepath.Clean(dir)})
	}
	if len(out) == 0 {
		return nil, errors.New("no directory to look at")
	}
	return out, nil
}

// Key kinds, as the crypto policy's thresholds.key_max_age names them where
// it has a threshold.
const (
	keyServiceToken = "service_token_key"
	keySigning      = "signing_key"
	keyWireGuardPSK = "wireguard_psk"
	keyWireGuard    = "wireguard_key"
	keyTLS          = "tls_key"
	keyOther        = "other"
)

type certFact struct {
	path, alg, kind string // kind: leaf or ca
	notAfter        time.Time
}

type keyFact struct {
	path, kind string
	written    time.Time
	exposed    bool
}

type classFacts struct {
	class
	readable bool
	certs    []certFact
	keys     []keyFact
	// unparsed are certificate files that hold no certificate; skipped are
	// files past the limit, symlinks and the like.
	unparsed, skipped int
}

// scanClass looks at the certificate and key files of c. Certificates are
// read; private keys are only stat'ed: nothing here opens one. Symlinks are
// not followed.
func scanClass(c class) classFacts {
	f := classFacts{class: c}
	n := 0
	var walk func(dir string, depth int) bool
	walk = func(dir string, depth int) bool {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return false
		}
		for _, e := range entries {
			path := filepath.Join(dir, e.Name())
			if e.IsDir() {
				if depth < maxDepth {
					walk(path, depth+1)
				}
				continue
			}
			isKey, isCert := keyName(e.Name()), certName(e.Name())
			if !isKey && !isCert {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue // gone since ReadDir
			}
			if !info.Mode().IsRegular() || n >= maxFilesPerClass {
				f.skipped++
				continue
			}
			n++
			if isKey {
				f.keys = append(f.keys, keyFact{path: path, kind: keyKind(path), written: info.ModTime(), exposed: exposed(info)})
				continue
			}
			certs := readCerts(path)
			if len(certs) == 0 {
				f.unparsed++
			}
			f.certs = append(f.certs, certs...)
		}
		return true
	}
	f.readable = walk(c.dir, 1)
	return f
}

// keyName says whether a file's name is a private key's here: what
// unheaded-keygen, cert-gen, make-tls.sh and WireGuard call theirs.
func keyName(name string) bool {
	if strings.HasSuffix(name, "_public.key") { // wg pubkey's output
		return false
	}
	for _, s := range []string{".key", "-key.pem", ".psk", ".seed"} {
		if strings.HasSuffix(name, s) {
			return true
		}
	}
	return false
}

func certName(name string) bool {
	return !keyName(name) && (strings.HasSuffix(name, ".pem") || strings.HasSuffix(name, ".crt"))
}

// keyKind tells a key's kind without opening it: from its name, and from the
// public half unheaded-keygen writes beside it.
func keyKind(path string) string {
	name := filepath.Base(path)
	switch {
	case strings.HasSuffix(name, ".psk"):
		return keyWireGuardPSK
	case strings.HasSuffix(name, "_private.key"), name == "private.key":
		return keyWireGuard
	case strings.HasSuffix(name, "-key.pem"):
		return keyTLS
	}
	base := strings.TrimSuffix(strings.TrimSuffix(path, ".key"), ".seed")
	if b, err := readSmall(base + ".pub"); err == nil {
		if len(b) == mlsig.MLDSA65.PublicKeySize() || len(b) == mlsig.MLDSA87.PublicKeySize() {
			return keySigning
		}
		if block, _ := pem.Decode(b); block != nil && block.Type == "PUBLIC KEY" {
			return keyServiceToken
		}
	}
	if _, err := os.Lstat(base + ".crt"); err == nil {
		return keyTLS
	}
	// Its public half may be enrolled elsewhere. Nothing else here is exactly
	// a bare ML-DSA-65 seed's 32 bytes.
	if info, err := os.Lstat(path); err == nil && info.Size() == mlsig.SeedSize {
		return keySigning
	}
	return keyOther
}

// exposed reports a private key file someone it is not for could read or
// change: any permission for others, write for the group, or read for the
// group when the owner is not root (root may hand a key to a service's group).
func exposed(info fs.FileInfo) bool {
	m := info.Mode().Perm()
	if m&0o007 != 0 || m&0o020 != 0 {
		return true
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return m&0o040 != 0 && (!ok || st.Uid != 0)
}

// readSmall reads a small regular file, never through a symlink.
func readSmall(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) // #nosec G304 -- a name listed in a configured directory, regular files only, read as a public key or certificate
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }() // read-only
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	return io.ReadAll(io.LimitReader(f, maxReadBytes))
}

func readCerts(path string) []certFact {
	b, err := readSmall(path)
	if err != nil {
		return nil
	}
	var out []certFact
	for block, rest := pem.Decode(b); block != nil; block, rest = pem.Decode(rest) {
		if block.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			continue
		}
		kind := "leaf"
		if c.IsCA {
			kind = "ca"
		}
		out = append(out, certFact{path: path, alg: certAlg(c), kind: kind, notAfter: c.NotAfter})
	}
	return out
}

var certAlgs = []string{"ML-DSA-87", "ML-DSA-65", "ML-DSA-44", "ECDSA-P256", "ECDSA-P384", "ECDSA-P521", "Ed25519", "RSA"}

func certAlg(c *x509.Certificate) string {
	if a := pqtls.CertAlg(c); slices.Contains(certAlgs, a) {
		return a
	}
	return "other"
}
