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
	maxCertsPerClass = 64
	maxKeysPerClass  = 1024
	maxEntries       = 4096 // looked at in one directory
	maxDepth         = 2    // a class's directory and the ones in it (tls/<service>/)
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
	// symlinks and the like; overLimit are files past a limit, not looked at.
	unparsed, skipped, overLimit int
}

// scanClass looks at the certificate and key files of c. A file named as a
// private key is only stat'ed: nothing here opens one. Other .pem and .crt
// files are read for their certificates; one that turns out to hold a private
// key as well counts as a key too.
//
// The directories may belong to a service's account, and this runs as root:
// everything goes through an os.Root on the class's directory, which no
// symlink leads out of, also one put there during the walk; symlinks inside it
// are not followed either.
func scanClass(c class) classFacts {
	f := classFacts{class: c}
	root, err := os.OpenRoot(c.dir)
	if err != nil {
		return f
	}
	defer func() { _ = root.Close() }()
	keys, certs := 0, 0
	var walk func(dir string, depth int) bool
	walk = func(dir string, depth int) bool {
		entries, more, err := readDir(root, dir)
		if err != nil {
			return false
		}
		if more {
			f.overLimit++ // how many is not worth reading a huge directory for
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
			info, err := root.Lstat(path)
			if err != nil {
				continue // gone since ReadDir
			}
			if !info.Mode().IsRegular() {
				f.skipped++
				continue
			}
			shown := filepath.Join(c.dir, path)
			if isKey {
				// Each limit is its own, so that certificates cannot crowd a
				// key out of view, and past it files are counted and alerted on.
				if keys++; keys > maxKeysPerClass {
					f.overLimit++
					continue
				}
				f.keys = append(f.keys, keyFact{path: shown, kind: keyKind(root, path, info), written: info.ModTime(), exposed: exposed(info)})
				continue
			}
			if certs++; certs > maxCertsPerClass {
				f.overLimit++
				continue
			}
			found, hasKey := readCerts(root, path, shown, info)
			if len(found) == 0 && !hasKey {
				f.unparsed++
			}
			f.certs = append(f.certs, found...)
			if hasKey {
				f.keys = append(f.keys, keyFact{path: shown, kind: keyTLS, written: info.ModTime(), exposed: exposed(info)})
			}
		}
		return true
	}
	f.readable = walk(".", 1)
	return f
}

// readDir lists a directory inside root, at most maxEntries of it; more says
// there were others.
func readDir(root *os.Root, dir string) (entries []fs.DirEntry, more bool, err error) {
	if dir != "." {
		// Not through a link, even to another place inside root.
		if info, err := root.Lstat(dir); err != nil || !info.IsDir() {
			return nil, false, errors.New("not a directory")
		}
	}
	d, err := openDir(root, dir)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = d.Close() }() // read-only
	entries, err = d.ReadDir(maxEntries)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, false, err
	}
	if len(entries) == maxEntries {
		rest, _ := d.ReadDir(1)
		more = len(rest) > 0
	}
	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return entries, more, nil
}

// openDir opens a directory. O_NONBLOCK and O_DIRECTORY: a FIFO put in its
// place since it was listed cannot hold this up.
func openDir(root *os.Root, dir string) (*os.File, error) {
	return root.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NONBLOCK, 0)
}

// keyName says whether a file's name is a private key's here: what
// unheaded-keygen, cert-gen, make-tls.sh and WireGuard call theirs.
func keyName(name string) bool {
	if name == "key.pem" || name == "privkey.pem" { // openssl's and certbot's habits
		return true
	}
	for _, s := range []string{".psk", ".seed"} {
		if strings.HasSuffix(name, s) {
			return true
		}
	}
	for _, s := range []string{"-key.pem", "_key.pem", ".key.pem", ".key"} {
		if stem, ok := strings.CutSuffix(name, s); ok {
			// wg pubkey's output and openssl's public halves say so in their
			// last word; "public" elsewhere in a name says nothing.
			words := strings.FieldsFunc(strings.ToLower(stem), func(r rune) bool { return r == '-' || r == '_' || r == '.' })
			return len(words) == 0 || !slices.Contains([]string{"public", "pubkey", "publickey"}, words[len(words)-1])
		}
	}
	return false
}

func certName(name string) bool {
	return !keyName(name) && (strings.HasSuffix(name, ".pem") || strings.HasSuffix(name, ".crt"))
}

// keyKind tells a key's kind without opening it: from its name, and from the
// public half unheaded-keygen writes beside it.
func keyKind(root *os.Root, path string, info fs.FileInfo) string {
	name := filepath.Base(path)
	switch {
	case strings.HasSuffix(name, ".psk"):
		return keyWireGuardPSK
	case strings.HasSuffix(name, "_private.key"), name == "private.key":
		return keyWireGuard
	case strings.HasSuffix(name, "key.pem"):
		return keyTLS
	}
	base := strings.TrimSuffix(strings.TrimSuffix(path, ".key"), ".seed")
	if b, err := readSmall(root, base+".pub", nil); err == nil {
		if len(b) == mlsig.MLDSA65.PublicKeySize() || len(b) == mlsig.MLDSA87.PublicKeySize() {
			return keySigning
		}
		if block, _ := pem.Decode(b); block != nil && block.Type == "PUBLIC KEY" {
			return keyServiceToken
		}
	}
	if _, err := root.Lstat(base + ".crt"); err == nil {
		return keyTLS
	}
	// Its public half may be enrolled elsewhere. Nothing else here is exactly
	// a bare ML-DSA-65 seed's 32 bytes.
	if info.Size() == mlsig.SeedSize {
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

// readSmall reads a small regular file inside root: the one Lstat saw (want,
// or now), so that a link put in its place since is refused.
func readSmall(root *os.Root, path string, want fs.FileInfo) ([]byte, error) {
	if want == nil {
		var err error
		if want, err = root.Lstat(path); err != nil {
			return nil, err
		}
	}
	if !want.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	f, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }() // read-only
	if got, err := f.Stat(); err != nil || !got.Mode().IsRegular() || !os.SameFile(got, want) {
		return nil, errors.New("another file than the one listed")
	}
	return io.ReadAll(io.LimitReader(f, maxReadBytes))
}

// readCerts returns the certificates of a PEM file, and whether it holds a
// private key besides.
func readCerts(root *os.Root, path, shown string, info fs.FileInfo) (out []certFact, hasKey bool) {
	b, err := readSmall(root, path, info)
	if err != nil {
		return nil, false
	}
	defer clear(b) // it may hold a key after all
	for block, rest := pem.Decode(b); block != nil; block, rest = pem.Decode(rest) {
		if strings.HasSuffix(block.Type, "PRIVATE KEY") {
			hasKey = true
			clear(block.Bytes)
			continue
		}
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
		out = append(out, certFact{path: shown, alg: certAlg(c), kind: kind, notAfter: c.NotAfter})
	}
	return out, hasKey
}

var certAlgs = []string{"ML-DSA-87", "ML-DSA-65", "ML-DSA-44", "ECDSA-P256", "ECDSA-P384", "ECDSA-P521", "Ed25519", "RSA"}

func certAlg(c *x509.Certificate) string {
	if a := pqtls.CertAlg(c); slices.Contains(certAlgs, a) {
		return a
	}
	return "other"
}
