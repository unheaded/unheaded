// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package auditstream

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/sha512"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"slices"
	"time"

	"unheaded/pkg/auditstream/disk"
	_ "unheaded/pkg/tls/aes256" // AES-256 first on TLS 1.3 (ADR-159)
)

// serverName is the one name in every certificate. Which end it is follows from
// the certificate itself, never from a name.
const serverName = "audit-stream"

// Key is one end's private key and the certificate the other end holds.
type Key struct {
	signer crypto.Signer
	cert   *Cert
}

// Cert is an end's certificate: the whole of what the other end knows it by.
type Cert struct{ x *x509.Certificate }

// NewKey makes an ML-DSA-87 key and its own certificate over it, as PEM. The
// certificate has no end and no beginning worth the name: the other end trusts
// exactly this one, and a clock that is wrong must not break the stream.
func NewKey(name string) (keyPEM, certPEM []byte, err error) {
	signer, err := newSigner()
	if err != nil {
		return nil, nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return nil, nil, err
	}
	t := &x509.Certificate{
		SerialNumber: serial.Add(serial, big.NewInt(1)),
		Subject:      pkix.Name{CommonName: name},
		NotBefore:    time.Unix(0, 0),
		NotAfter:     time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC), // RFC 5280 4.1.2.5: no end
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		DNSNames:     []string{serverName},
	}
	cert, err := x509.CreateCertificate(rand.Reader, t, t, signer.Public(), signer)
	if err != nil {
		return nil, nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(signer)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert}), nil
}

func onlyBlock(kind string, b []byte) ([]byte, error) {
	block, rest := pem.Decode(b)
	if block == nil || block.Type != kind || len(bytes.TrimSpace(rest)) > 0 {
		return nil, fmt.Errorf("want one PEM block, %s", kind)
	}
	return block.Bytes, nil
}

// ParseCert reads the certificate of the other end.
func ParseCert(certPEM []byte) (*Cert, error) {
	der, err := onlyBlock("CERTIFICATE", certPEM)
	if err != nil {
		return nil, err
	}
	x, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	if !is87(x.PublicKey) {
		return nil, errors.New("the certificate's key is not ML-DSA-87")
	}
	return &Cert{x}, nil
}

// ParseKey reads an end's own key and certificate.
func ParseKey(keyPEM, certPEM []byte) (*Key, error) {
	cert, err := ParseCert(certPEM)
	if err != nil {
		return nil, err
	}
	der, err := onlyBlock("PRIVATE KEY", keyPEM)
	if err != nil {
		return nil, err
	}
	k, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, errors.New("the private key cannot be read") // the cause may quote it
	}
	signer, ok := k.(crypto.Signer)
	if !ok {
		return nil, errors.New("the private key cannot sign")
	}
	if pub, ok := signer.Public().(interface{ Equal(crypto.PublicKey) bool }); !ok || !pub.Equal(cert.x.PublicKey) {
		return nil, errors.New("the key and the certificate are not a pair")
	}
	return &Key{signer: signer, cert: cert}, nil
}

// Cert is the key's own certificate.
func (k *Key) Cert() *Cert { return k.cert }

func (k *Key) sign(text []byte) ([]byte, error) { return signText(k.signer, text) }

func (c *Cert) verify(text, sig []byte) error { return verifyText(c.x.PublicKey, text, sig) }

// Fingerprint is the SHA-384 of the certificate, for a person to compare.
func (c *Cert) Fingerprint() string {
	h := sha512.Sum384(c.x.Raw)
	return hex.EncodeToString(h[:])
}

// Equal reports whether both are the same certificate, byte for byte.
func (c *Cert) Equal(o *Cert) bool { return bytes.Equal(c.x.Raw, o.x.Raw) }

// groups are ADR-159's for a link both of whose ends are ours. 0x0202 is
// MLKEM1024, a go1.27 name.
var groups = []tls.CurveID{tls.SecP384r1MLKEM1024, tls.CurveID(0x0202)}

// config is the link's TLS: 1.3, ML-KEM-1024, AES-256, the own certificate, and
// a check that the peer shows one of peers and nothing else.
func (k *Key) config(peers []*Cert) *tls.Config {
	return &tls.Config{
		MinVersion:             tls.VersionTLS13,
		CurvePreferences:       []tls.CurveID{tls.SecP384r1MLKEM1024, tls.CurveID(0x0202)},
		Certificates:           []tls.Certificate{{Certificate: [][]byte{k.cert.x.Raw}, PrivateKey: k.signer, Leaf: k.cert.x}},
		SessionTicketsDisabled: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if cs.CipherSuite != tls.TLS_AES_256_GCM_SHA384 {
				return fmt.Errorf("the link takes AES-256 only, not %s", tls.CipherSuiteName(cs.CipherSuite))
			}
			if !slices.Contains(groups, cs.CurveID) {
				return fmt.Errorf("the link takes ML-KEM-1024 only, not %s", cs.CurveID)
			}
			if Peer(cs, peers) < 0 {
				return errors.New("not a certificate this end holds")
			}
			return nil
		},
	}
}

func pool(certs []*Cert) *x509.CertPool {
	p := x509.NewCertPool()
	for _, c := range certs {
		p.AddCert(c.x)
	}
	return p
}

// ClientConfig is the sender's side of the link to the one receiver.
func (k *Key) ClientConfig(receiver *Cert) *tls.Config {
	cfg := k.config([]*Cert{receiver})
	cfg.RootCAs = pool([]*Cert{receiver})
	cfg.ServerName = serverName
	return cfg
}

// ServerConfig is the receiver's side: only these senders.
func (k *Key) ServerConfig(senders []*Cert) *tls.Config {
	cfg := k.config(senders)
	cfg.ClientAuth = tls.RequireAndVerifyClientCert
	cfg.ClientCAs = pool(senders)
	return cfg
}

// Peer is which of certs the other end showed; -1 for none of them.
func Peer(cs tls.ConnectionState, certs []*Cert) int {
	if len(cs.PeerCertificates) == 0 {
		return -1
	}
	return slices.IndexFunc(certs, func(c *Cert) bool { return bytes.Equal(c.x.Raw, cs.PeerCertificates[0].Raw) })
}

// KeyFile and CertFile are what WriteKey makes.
const (
	KeyFile  = "stream.key"
	CertFile = "stream.crt"
)

// WriteKey makes an end's key in dir, readable by this account alone, and its
// certificate, which goes to the other end. It overwrites nothing.
func WriteKey(dir, name string) (*Cert, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	key, cert, err := NewKey(name)
	if err != nil {
		return nil, err
	}
	for _, f := range []struct {
		name string
		mode os.FileMode
		data []byte
	}{{KeyFile, 0o400, key}, {CertFile, 0o444, cert}} {
		out, err := root.OpenFile(f.name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, f.mode)
		if err != nil {
			return nil, err
		}
		_, err = out.Write(f.data)
		if err := errors.Join(err, out.Sync(), out.Close()); err != nil {
			return nil, err
		}
	}
	return ParseCert(cert)
}

// ReadKey reads an end's own key and certificate.
func ReadKey(keyFile, certFile string) (*Key, error) {
	key, err := disk.ReadPath(keyFile, 1<<20)
	if err != nil {
		return nil, err
	}
	cert, err := disk.ReadPath(certFile, 1<<20)
	if err != nil {
		return nil, err
	}
	k, err := ParseKey(key, cert)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", keyFile, err)
	}
	return k, nil
}

// ReadCert reads the certificate of the other end.
func ReadCert(file string) (*Cert, error) {
	b, err := disk.ReadPath(file, 1<<20)
	if err != nil {
		return nil, err
	}
	c, err := ParseCert(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return c, nil
}
