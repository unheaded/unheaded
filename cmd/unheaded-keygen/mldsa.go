// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package main

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"unheaded/pkg/crypto/mlsig"
	"unheaded/pkg/cryptopolicy"
	"unheaded/pkg/gungnir"
)

// keygenNames are the parameter sets as -algo writes them.
var keygenNames = map[mlsig.ParamSet]string{mlsig.MLDSA87: algoMLDSA87, mlsig.MLDSA65: algoMLDSA65}

// newMLDSAKey makes a key and its file's bytes: PKCS #8 PEM for ML-DSA-87,
// the bare seed for ML-DSA-65, the only form older binaries read.
func newMLDSAKey(algo string) (*mlsig.PrivateKey, []byte, error) {
	if algo == algoMLDSA65 {
		priv, err := mlsig.GenerateKey(mlsig.MLDSA65)
		if err != nil {
			return nil, nil, err
		}
		return priv, priv.Seed(), nil
	}
	priv, err := mlsig.GenerateKey(mlsig.MLDSA87)
	if err != nil {
		return nil, nil, err
	}
	file, err := mlsig.MarshalPrivateKeyPEM(priv)
	return priv, file, err
}

// createMLDSA writes a new ML-DSA key: the private key gungnir.LoadSeedFile
// reads (0400, chowned like a service key) and the packed public key (0444).
// It prints the key id and the base64 public key Wotan's signed_prefixes
// takes; the private key is never printed.
func createMLDSA(o options, uid, gid int, stdout, stderr io.Writer) int {
	keyPath := filepath.Join(o.dir, o.name+".key")
	pubPath := filepath.Join(o.dir, o.name+".pub")
	if _, err := os.Lstat(keyPath); err == nil {
		return fail(stderr, refusal{fmt.Sprintf("key exists: %s (a signing key is never replaced; make one under a new name)", keyPath)})
	}
	if err := ensureDir(o.dir, keyDirMode); err != nil {
		return fail(stderr, err)
	}
	if o.algo == algoMLDSA65 {
		policy, err := cryptopolicy.FromEnv()
		if err != nil {
			return fail(stderr, err)
		}
		fmt.Fprintf(stderr, "unheaded-keygen: ML-DSA-65 signatures are accepted until %s (the crypto policy's accept_mldsa65_until); -algo mldsa87 makes a key without an end\n", policy.Signatures.AcceptMLDSA65Until)
	}
	priv, keyFile, err := newMLDSAKey(o.algo)
	if err != nil {
		return fail(stderr, err)
	}
	defer clear(keyFile)
	pub := priv.Public()
	// Public half first: a .pub without its .key is derived data the next
	// run replaces; a .key without its .pub is never left behind.
	if err := writeAtomic(pubPath, pub.Bytes(), pubMode); err != nil {
		return fail(stderr, err)
	}
	if err := writeAtomic(keyPath, keyFile, 0o400); err != nil {
		return fail(stderr, err)
	}
	if uid >= 0 {
		if err := os.Chown(keyPath, uid, gid); err != nil {
			return fail(stderr, fmt.Errorf("chown %s: %w", keyPath, err))
		}
	}
	fmt.Fprintf(stdout, "%s %s kid %s\n  key    %s (0400)\n  pub    %s\n  public %s\n",
		o.name, o.algo, gungnir.KeyID(pub), keyPath, pubPath, base64.StdEncoding.EncodeToString(pub.Bytes()))
	fmt.Fprintln(stdout, "  enrol: add the public line's base64 to the prefix's keys in Wotan's topics.signed_prefixes and restart Wotan")
	return exitOK
}

// printMLDSA prints an ML-DSA key's kind, id and base64 public key, from the
// .pub file or, failing that, from the private key. The kind is the key's
// own, whichever -algo was given.
func printMLDSA(o options, stdout, stderr io.Writer) int {
	pubPath := filepath.Join(o.dir, o.name+".pub")
	pub, err := gungnir.LoadPublicKeyFile(pubPath)
	if err != nil {
		var serr error
		if pub, serr = gungnir.PublicKeyFromSeed(filepath.Join(o.dir, o.name+".key")); serr != nil {
			return fail(stderr, errors.Join(err, serr))
		}
	}
	fmt.Fprintf(stdout, "%s %s kid %s\n  public %s\n", o.name, keygenNames[pub.Set()], gungnir.KeyID(pub), base64.StdEncoding.EncodeToString(pub.Bytes()))
	return exitOK
}
