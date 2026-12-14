// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// Package tls provides mTLS configuration for Unheaded service mesh.
//
// It implements a lightweight internal CA for development and per-service
// certificate generation. Services use this package to establish zero-plaintext
// communication with TLS 1.3 and mutual certificate verification.
//
// TLS is OPTIONAL and controlled by the UNHEADED_TLS_ENABLED environment
// variable. When disabled, services operate over plain HTTP as before.
package tls

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"time"
)

// Kind is what a CA's certificates are for (ADR-159, S-CNSA-NOW Phase 4).
type Kind string

const (
	// KindBrowser is ECDSA P-384 with SHA-384: for anything a browser or a
	// third-party tool verifies. No browser verifies an ML-DSA chain yet.
	KindBrowser Kind = "browser"
	// KindMesh is ML-DSA-87: for links whose two ends are the Kingdom's own
	// Go binaries.
	KindMesh Kind = "mesh"
	// KindLegacy is a CA made before ADR-159 (ECDSA P-256). It still loads
	// and its certificates still verify until they are reissued; it issues
	// nothing new.
	KindLegacy Kind = "legacy"
)

// newKey makes a private key for a new certificate of kind.
func newKey(kind Kind) (crypto.Signer, error) {
	switch kind {
	case KindBrowser:
		return ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	case KindMesh:
		return newMLDSA87()
	}
	return nil, fmt.Errorf("tls: no new certificate is made of kind %q (browser or mesh)", kind)
}

// SubjectPublicKeyInfo lengths of the ML-DSA parameter sets (FIPS 204 key
// sizes 1312, 1952 and 2592, plus the 22-byte DER wrapper).
const (
	mldsa44SPKILen = 1312 + 22
	mldsa65SPKILen = 1952 + 22
	mldsa87SPKILen = 2592 + 22
)

// CertAlg names a certificate's key as the crypto policy does: ECDSA-P384,
// ML-DSA-87, ECDSA-P256, or what Go calls the key otherwise ("" for nil).
func CertAlg(c *x509.Certificate) string {
	if c == nil {
		return ""
	}
	if k, ok := c.PublicKey.(*ecdsa.PublicKey); ok {
		switch k.Curve {
		case elliptic.P256():
			return "ECDSA-P256"
		case elliptic.P384():
			return "ECDSA-P384"
		case elliptic.P521():
			return "ECDSA-P521"
		}
	}
	// An ML-DSA key's parameter set shows in its size.
	if c.PublicKeyAlgorithm.String() == "ML-DSA" {
		switch len(c.RawSubjectPublicKeyInfo) {
		case mldsa87SPKILen:
			return "ML-DSA-87"
		case mldsa65SPKILen:
			return "ML-DSA-65"
		case mldsa44SPKILen:
			return "ML-DSA-44"
		}
	}
	return c.PublicKeyAlgorithm.String()
}

// kindOf says which kind a CA certificate is, by its key.
func kindOf(c *x509.Certificate) (Kind, error) {
	switch CertAlg(c) {
	case "ECDSA-P384":
		return KindBrowser, nil
	case "ML-DSA-87":
		return KindMesh, nil
	case "ECDSA-P256":
		return KindLegacy, nil
	}
	return "", fmt.Errorf("tls: a CA key of %s is none of ECDSA P-384, ML-DSA-87 or (made before ADR-159) ECDSA P-256", CertAlg(c))
}

// NewKey makes a private key for a new certificate of kind (KindBrowser:
// ECDSA P-384; KindMesh: ML-DSA-87), for a package that builds its own
// certificates.
func NewKey(kind Kind) (crypto.Signer, error) { return newKey(kind) }

// MarshalKeyPEM is key as PKCS #8 PEM.
func MarshalKeyPEM(key crypto.Signer) ([]byte, error) { return marshalKey(key) }

// ParseKeyPEM reads a private key from PKCS #8 PEM, or from the SEC1 PEM
// keys were written in before ADR-159.
func ParseKeyPEM(keyPEM []byte) (crypto.Signer, error) { return parseKey(keyPEM) }

// marshalKey is key as PKCS #8 PEM, the one form every kind has.
func marshalKey(key crypto.Signer) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

// parseKey reads a private key from PKCS #8 PEM, or from the SEC1 PEM
// ("EC PRIVATE KEY") keys were written in before ADR-159.
func parseKey(keyPEM []byte) (crypto.Signer, error) {
	kb, _ := pem.Decode(keyPEM)
	if kb == nil {
		return nil, errors.New("no PEM block")
	}
	var key any
	var err error
	switch kb.Type {
	case "PRIVATE KEY":
		key, err = x509.ParsePKCS8PrivateKey(kb.Bytes)
	case "EC PRIVATE KEY":
		key, err = x509.ParseECPrivateKey(kb.Bytes)
	default:
		return nil, fmt.Errorf("a %q block is not a private key this package reads (PRIVATE KEY, EC PRIVATE KEY)", kb.Type)
	}
	if err != nil {
		return nil, err
	}
	signer, ok := key.(crypto.Signer)
	if !ok {
		return nil, fmt.Errorf("a %T cannot sign", key)
	}
	return signer, nil
}

var (
	// ErrCANotInitialized is returned when a CA operation is attempted before Init.
	ErrCANotInitialized = errors.New("tls: CA not initialized")
	// ErrInvalidCertRequest is returned when a certificate request has invalid parameters.
	ErrInvalidCertRequest = errors.New("tls: invalid certificate request")
	// ErrCertExpired is returned when a certificate has expired.
	ErrCertExpired = errors.New("tls: certificate expired")
)

// CA is a lightweight internal certificate authority for development.
// It generates a self-signed root and issues per-service certificates.
type CA struct {
	cert    *x509.Certificate
	key     crypto.Signer
	kind    Kind
	certPEM []byte
	keyPEM  []byte
}

// Kind is what this CA's certificates are for.
func (ca *CA) Kind() Kind { return ca.kind }

// CertRequest describes a service certificate to issue.
type CertRequest struct {
	// ServiceName is the CN and primary DNS SAN (e.g. "timeguru").
	ServiceName string
	// DNSNames are additional DNS SANs (localhost is always added).
	DNSNames []string
	// IPAddresses are SAN IP addresses (127.0.0.1 and ::1 are always added).
	IPAddresses []net.IP
	// TTL is the certificate validity duration (default 24h).
	TTL time.Duration
}

// ServiceCert holds the issued certificate, private key, and CA cert in PEM form.
type ServiceCert struct {
	CertPEM []byte
	KeyPEM  []byte
	CAPEM   []byte
}

// NewCA creates a new self-signed root CA of the browser kind (ECDSA P-384,
// valid ten years): the one whose certificates anything can verify.
func NewCA() (*CA, error) { return NewCAOf(KindBrowser) }

// NewCAOf creates a new self-signed root CA of kind (KindBrowser or
// KindMesh), valid ten years.
func NewCAOf(kind Kind) (*CA, error) {
	key, err := newKey(kind)
	if err != nil {
		return nil, err
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, err
	}
	cn := "Unheaded Internal CA"
	if kind == KindMesh {
		cn = "Unheaded Internal Mesh CA"
	}
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			Organization: []string{"Unheaded"},
			CommonName:   cn,
		},
		NotBefore:             time.Now().Add(-5 * time.Minute), // clock skew tolerance
		NotAfter:              time.Now().Add(10 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
	}
	certDER, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(certDER)
	if err != nil {
		return nil, err
	}
	keyPEM, err := marshalKey(key)
	if err != nil {
		return nil, err
	}
	return &CA{
		cert:    cert,
		key:     key,
		kind:    kind,
		certPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER}),
		keyPEM:  keyPEM,
	}, nil
}

// LoadCA rebuilds a CA from the PEM that CertPEM and KeyPEM returned, so a
// re-run of a dev certificate generator keeps the CA every service already
// trusts. The certificate must be a CA whose public key matches the key.
// A CA made before ADR-159 (ECDSA P-256, its key in SEC1 PEM) loads as
// KindLegacy: it verifies what it signed and issues nothing new.
func LoadCA(certPEM, keyPEM []byte) (*CA, error) {
	cb, _ := pem.Decode(certPEM)
	if cb == nil || cb.Type != "CERTIFICATE" {
		return nil, errors.New("tls: LoadCA: no CERTIFICATE block")
	}
	cert, err := x509.ParseCertificate(cb.Bytes)
	if err != nil {
		return nil, err
	}
	if !cert.IsCA {
		return nil, errors.New("tls: LoadCA: certificate is not a CA")
	}
	kind, err := kindOf(cert)
	if err != nil {
		return nil, err
	}
	key, err := parseKey(keyPEM)
	if err != nil {
		return nil, fmt.Errorf("tls: LoadCA: the key: %w", err)
	}
	spki, err := x509.MarshalPKIXPublicKey(key.Public())
	if err != nil || !bytes.Equal(spki, cert.RawSubjectPublicKeyInfo) {
		return nil, errors.New("tls: LoadCA: key does not match the certificate")
	}
	return &CA{cert: cert, key: key, kind: kind, certPEM: certPEM, keyPEM: keyPEM}, nil
}

// CertPEM returns the CA certificate in PEM format.
func (ca *CA) CertPEM() []byte {
	return ca.certPEM
}

// KeyPEM returns the CA private key in PEM format.
func (ca *CA) KeyPEM() []byte {
	return ca.keyPEM
}

// Certificate returns the parsed CA x509.Certificate.
func (ca *CA) Certificate() *x509.Certificate {
	return ca.cert
}

// CertPool returns a CertPool containing only this CA certificate.
func (ca *CA) CertPool() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(ca.cert)
	return pool
}

// IssueCert generates a signed certificate for a service.
// The certificate includes the service name as CN, DNS SANs for the service name,
// localhost, and the .unheaded.internal domain, plus IP SANs for 127.0.0.1 and ::1.
func (ca *CA) IssueCert(req CertRequest) (*ServiceCert, error) {
	if req.ServiceName == "" {
		return nil, ErrInvalidCertRequest
	}
	if ca.kind == KindLegacy {
		return nil, errors.New("tls: a P-256 CA from before ADR-159 issues nothing new: reissue under a browser (P-384) or mesh (ML-DSA-87) CA")
	}

	ttl := req.TTL
	if ttl == 0 {
		ttl = 24 * time.Hour
	}

	// Build DNS SANs: always include service name, localhost, and internal domain.
	dnsNames := []string{
		req.ServiceName,
		req.ServiceName + ".unheaded.internal",
		"localhost",
	}
	for _, name := range req.DNSNames {
		if !containsString(dnsNames, name) {
			dnsNames = append(dnsNames, name)
		}
	}

	// Build IP SANs: always include loopback.
	ips := []net.IP{
		net.IPv4(127, 0, 0, 1),
		net.IPv6loopback,
	}
	for _, ip := range req.IPAddresses {
		if !containsIP(ips, ip) {
			ips = append(ips, ip)
		}
	}

	serial, err := randomSerial()
	if err != nil {
		return nil, err
	}

	// The leaf's key is its CA's kind: P-384 under a browser CA, ML-DSA-87
	// under a mesh one. A new leaf is never P-256.
	key, err := newKey(ca.kind)
	if err != nil {
		return nil, err
	}

	template := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			Organization:       []string{"Unheaded"},
			OrganizationalUnit: []string{req.ServiceName},
			CommonName:         req.ServiceName + ".unheaded.internal",
		},
		DNSNames:    dnsNames,
		IPAddresses: ips,
		NotBefore:   time.Now().Add(-5 * time.Minute),
		NotAfter:    time.Now().Add(ttl),
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage: []x509.ExtKeyUsage{
			x509.ExtKeyUsageServerAuth,
			x509.ExtKeyUsageClientAuth,
		},
		BasicConstraintsValid: true,
	}

	certDER, err := x509.CreateCertificate(rand.Reader, template, ca.cert, key.Public(), ca.key)
	if err != nil {
		return nil, err
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})
	keyPEM, err := marshalKey(key)
	if err != nil {
		return nil, err
	}

	return &ServiceCert{
		CertPEM: certPEM,
		KeyPEM:  keyPEM,
		CAPEM:   ca.certPEM,
	}, nil
}

// VerifyCert checks that a PEM certificate was signed by this CA and is not expired.
func (ca *CA) VerifyCert(certPEM []byte) error {
	block, _ := pem.Decode(certPEM)
	if block == nil {
		return errors.New("tls: failed to decode PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return err
	}

	pool := ca.CertPool()
	opts := x509.VerifyOptions{
		Roots:     pool,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
	}
	if _, err := cert.Verify(opts); err != nil {
		return err
	}

	if time.Now().After(cert.NotAfter) {
		return ErrCertExpired
	}

	return nil
}

func randomSerial() (*big.Int, error) {
	return rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
}

func containsString(ss []string, s string) bool {
	for _, v := range ss {
		if v == s {
			return true
		}
	}
	return false
}

func containsIP(ips []net.IP, ip net.IP) bool {
	for _, v := range ips {
		if v.Equal(ip) {
			return true
		}
	}
	return false
}
