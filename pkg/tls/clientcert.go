// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tls

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/credentials"

	"github.com/rs/zerolog/log"

	"unheaded/pkg/metrics/auto"
	"unheaded/pkg/metrics/prom"
)

// Who has to show a certificate (ADR-168 D5, D8, D9).
//
// A service, whose callers are all programs, requires one in the handshake. A
// front, which people reach in a browser, asks in the handshake and never
// fails one over it: a browser may offer a certificate of its own that has
// nothing to do with this deployment, and its user must still get the page.
// What a program reads there is closed in the handler, which asks Verify.

// ClientCertMode is what UNHEADED_TLS_MTLS_ENABLED says.
type ClientCertMode string

const (
	// CertRequire ("true", and the default) refuses a caller without a
	// certificate the deployment CA signed and the names allow.
	CertRequire ClientCertMode = "require"
	// CertAsk ("ask") checks a certificate when one is shown and refuses
	// nobody: one that does not pass counts as none, and is counted and logged.
	CertAsk ClientCertMode = "ask"
	// CertOff ("false") asks for none.
	CertOff ClientCertMode = "off"
)

// EnvClientNames lists the names a caller's certificate may carry
// (ParseClientNames). Unset: every certificate the deployment CA signed.
const EnvClientNames = "UNHEADED_TLS_CLIENT_NAMES"

// ParseClientCertMode reads a value of UNHEADED_TLS_MTLS_ENABLED. Anything but
// "", "true", "ask" and "false" is an error.
func ParseClientCertMode(s string) (ClientCertMode, error) {
	switch strings.TrimSpace(s) {
	case "", "true":
		return CertRequire, nil
	case "ask":
		return CertAsk, nil
	case "false":
		return CertOff, nil
	}
	return "", fmt.Errorf("tls: %s=%q: want true, ask or false", EnvMTLS, s)
}

var (
	clientCerts = auto.NewCounterVec(prom.CounterOpts{
		Name: "unheaded_tls_client_cert_total",
		Help: "Connections by what the caller's certificate was: shown, none, refused_name or refused_chain. In mode require all but shown were refused",
	}, []string{"service", "result"})
	mtlsMode = auto.NewGaugeVec(prom.GaugeOpts{
		Name: "unheaded_tls_mtls_mode",
		Help: "1 for the mode this service runs in (UNHEADED_TLS_MTLS_ENABLED): require, ask or off",
	}, []string{"service", "mode"})
)

const (
	certShown        = "shown"
	certNone         = "none"
	certRefusedName  = "refused_name"
	certRefusedChain = "refused_chain"
)

// ErrNoClientCert is Verify's answer for a connection without a certificate.
var ErrNoClientCert = errors.New("tls: the client showed no certificate")

// clientCertError is a certificate that was shown and does not count.
type clientCertError struct {
	result string
	names  []string // the certificate's DNS names
	err    error
}

func (e *clientCertError) Error() string { return "tls: client certificate refused: " + e.err.Error() }
func (e *clientCertError) Unwrap() error { return e.err }

// ClientCerts is a service's rule for its callers' certificates. The zero
// value requires one and accepts none.
type ClientCerts struct {
	mode    ClientCertMode
	service string
	front   bool
	roots   *x509.CertPool
	names   ClientNames
}

// ClientCertsFromEnv reads the rule: the mode, the names, and, unless the mode
// is off or TLS is, the CA the certificates are checked against, which must
// then be there. service is the metrics' label.
func ClientCertsFromEnv(service string) (*ClientCerts, error) {
	return clientCertsFrom(service, Enabled(), os.Getenv)
}

// ListenerClientCerts is ClientCertsFromEnv for a program whose listener is
// TLS by a switch of its own (Wotan's --enable-tls), whatever
// UNHEADED_TLS_ENABLED says. Install puts it on the listener's config.
func ListenerClientCerts(service string) (*ClientCerts, error) {
	return ListenerClientCertsFrom(service, os.Getenv)
}

// ListenerClientCertsFrom is ListenerClientCerts with another reader of the
// settings.
func ListenerClientCertsFrom(service string, getenv func(string) string) (*ClientCerts, error) {
	return clientCertsFrom(service, true, getenv)
}

func clientCertsFrom(service string, serves bool, getenv func(string) string) (*ClientCerts, error) {
	cfg := ServiceTLSConfig{CAFile: getenv(EnvCACert), ClientCertMode: getenv(EnvMTLS), ClientNames: getenv(EnvClientNames)}
	mode, err := ParseClientCertMode(cfg.ClientCertMode)
	if err != nil {
		return nil, err
	}
	var caPEM []byte
	if serves && mode != CertOff {
		if caPEM, err = cfg.readCA(); err != nil {
			return nil, err
		}
	}
	return newClientCerts(service, mode, cfg.ClientNames, caPEM)
}

// newClientCerts makes a rule; with no caPEM it accepts no certificate.
func newClientCerts(service string, mode ClientCertMode, names string, caPEM []byte) (*ClientCerts, error) {
	allowed, err := ParseClientNames(names)
	if err != nil {
		return nil, fmt.Errorf("tls: %s: %w", EnvClientNames, err)
	}
	c := &ClientCerts{mode: mode, service: service, names: allowed}
	if len(caPEM) > 0 {
		c.roots = x509.NewCertPool()
		if !c.roots.AppendCertsFromPEM(caPEM) {
			return nil, errors.New("tls: failed to parse CA certificate")
		}
	}
	return c, nil
}

// Mode is the rule's mode; CertRequire for a nil or zero rule.
func (c *ClientCerts) Mode() ClientCertMode {
	if c == nil || c.mode == "" {
		return CertRequire
	}
	return c.mode
}

// Service is the name the rule's metrics carry.
func (c *ClientCerts) Service() string {
	if c == nil {
		return ""
	}
	return c.service
}

// Verify is nil when the connection's client showed a certificate that the
// deployment CA signed for client use, that is valid now, and whose DNS names
// the rule allows. crypto/tls has proven by then that the client holds the
// key. It looks at the certificate itself and not at VerifiedChains, which a
// front's connections do not have; so a request on an old connection, or on a
// resumed session, is held to the same rule as a new one.
func (c *ClientCerts) Verify(cs *tls.ConnectionState) error {
	if cs == nil || len(cs.PeerCertificates) == 0 {
		return ErrNoClientCert
	}
	if c == nil || c.roots == nil {
		return &clientCertError{certRefusedChain, cs.PeerCertificates[0].DNSNames, errors.New("this service has no CA to check one against")}
	}
	leaf := cs.PeerCertificates[0]
	opts := x509.VerifyOptions{Roots: c.roots, Intermediates: x509.NewCertPool(), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	for _, ca := range cs.PeerCertificates[1:] {
		opts.Intermediates.AddCert(ca)
	}
	if _, err := leaf.Verify(opts); err != nil {
		return &clientCertError{certRefusedChain, leaf.DNSNames, err}
	}
	if !c.names.Allows(leaf.DNSNames) {
		if len(leaf.DNSNames) == 0 {
			return &clientCertError{certRefusedName, leaf.DNSNames, fmt.Errorf("it carries no DNS name, and %s matches nothing else", EnvClientNames)}
		}
		return &clientCertError{certRefusedName, leaf.DNSNames, fmt.Errorf("none of its DNS names is in %s", EnvClientNames)}
	}
	return nil
}

// rules finds the rule of a listener's config by its ClientCAs: the pool is
// the one part of a rule that crypto/tls's config carries, and a clone of the
// config keeps the pointer.
var rules sync.Map // *x509.CertPool → *ClientCerts

// install puts the rule on a server's config, before a profile is applied, and
// says what mode the service runs in.
func (c *ClientCerts) install(cfg *tls.Config) {
	if c == nil {
		c = &ClientCerts{}
	}
	c.announce()
	if c.Mode() == CertOff {
		return
	}
	if c.roots == nil {
		c.roots = x509.NewCertPool() // nobody's; nil would be the system's
	}
	cfg.ClientCAs = c.roots
	rules.Store(c.roots, c)
	if c.front || c.mode == CertAsk {
		// Not VerifyClientCertIfGiven: that fails the handshake over a
		// certificate that does not verify.
		cfg.ClientAuth = tls.RequestClientCert
		return
	}
	cfg.ClientAuth = tls.RequireAndVerifyClientCert
	prev := cfg.VerifyConnection
	cfg.VerifyConnection = func(cs tls.ConnectionState) error {
		if err := c.Verify(&cs); err != nil {
			return err
		}
		if prev != nil {
			return prev(cs)
		}
		return nil
	}
}

// Install is install for a program that builds its own config, on the config a
// profile was put on or before it: either way the caller's certificate is judged
// and the profile's own checks still run. A rule with no CA is made by
// ClientCertsFromEnv with TLS off, and a config with it refuses everybody.
func (c *ClientCerts) Install(cfg *tls.Config) *tls.Config {
	c.install(cfg)
	return cfg
}

var announced sync.Map

// announce sets the mode's series, and logs a mode that does not require, once
// for each service of the process.
func (c *ClientCerts) announce() {
	for _, m := range []ClientCertMode{CertRequire, CertAsk, CertOff} {
		v := 0.0
		if m == c.Mode() {
			v = 1
		}
		mtlsMode.WithLabelValues(c.service, string(m)).Set(v)
	}
	if c.Mode() == CertRequire {
		return
	}
	if _, dup := announced.LoadOrStore(c.service+" "+string(c.mode), true); !dup {
		log.Warn().Str("service", c.service).Str("mode", string(c.mode)).
			Msg(EnvMTLS + " is not true: a caller is not required to show a certificate (ADR-168 D8)")
	}
}

// Announce is announce for a service whose gate follows the mode without a TLS
// listener that says it (pkg/auth).
func (c *ClientCerts) Announce() {
	if c != nil {
		c.announce()
	}
}

// errNoCertText is crypto/tls's error for a client that had to show a
// certificate and did not; it exports no value for it (a test holds the text).
const errNoCertText = "tls: client didn't provide a certificate"

// result says what one finished handshake was, "" for one that failed for
// another reason.
func (c *ClientCerts) result(cs *tls.ConnectionState, handshake error) (string, error) {
	if handshake != nil {
		var bad *tls.CertificateVerificationError
		var own *clientCertError
		switch {
		case handshake.Error() == errNoCertText:
			return certNone, ErrNoClientCert
		case errors.As(handshake, &own):
			return own.result, own
		case errors.As(handshake, &bad):
			return certRefusedChain, handshake
		}
		return "", nil
	}
	err := c.Verify(cs)
	var own *clientCertError
	switch {
	case err == nil:
		return certShown, nil
	case errors.As(err, &own):
		return own.result, own
	}
	return certNone, err
}

// note counts one finished handshake and logs a caller that has something to
// mend: the certificate's DNS names and the peer, never the certificate. A
// front's callers without one are its users and get no line.
func (c *ClientCerts) note(remote net.Addr, cs *tls.ConnectionState, handshake error) {
	result, why := c.result(cs, handshake)
	if result == "" {
		return
	}
	clientCerts.WithLabelValues(c.service, result).Inc()
	if result == certShown || (result == certNone && c.front) {
		return
	}
	host, addr := "", ""
	if remote != nil {
		addr = remote.String()
		host = addr
		if h, _, err := net.SplitHostPort(addr); err == nil {
			host = h
		}
	}
	if !mayLog(host, time.Now()) {
		refusalsNotLogged.Inc()
		return
	}
	var names []string
	var bad *tls.CertificateVerificationError
	var own *clientCertError
	switch {
	case errors.As(why, &own):
		names = own.names
	case errors.As(why, &bad) && len(bad.UnverifiedCertificates) > 0:
		names = bad.UnverifiedCertificates[0].DNSNames
	}
	l := refusalLog.Load()
	if l == nil {
		l = &log.Logger
	}
	outcome := "refused"
	if c.front || c.mode == CertAsk {
		outcome = "counts as none"
	}
	l.Warn().Str("service", c.service).Str("result", result).Str("outcome", outcome).Str("remote", addr).
		Strs("dns_names", loggedNames(names)).Str("why", cut(why.Error(), 300)).Msg("TLS client certificate")
}

// loggedNames is what of a certificate's names goes into a line. Whoever
// reaches the port chooses them, before anything is known about them: 8, each
// as long as a DNS name can be, and of a DNS name's characters.
func loggedNames(names []string) []string {
	out := make([]string, 0, 8)
	for _, n := range names[:min(len(names), 8)] {
		out = append(out, strings.Map(func(r rune) rune {
			switch {
			case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', strings.ContainsRune("-._*", r):
				return r
			}
			return '?'
		}, cut(n, 253)))
	}
	return out
}

func cut(s string, most int) string { return s[:min(len(s), most)] }

// watched is a TLS listener that notes what each caller showed. crypto/tls
// tells nobody about a handshake that failed for want of a certificate, and
// net/http makes the handshake itself: so it is started here, beside it. A
// tls.Conn makes one handshake however many ask for it, and all get its
// result; the deadlines net/http sets on the connection end this one too.
type watched struct {
	net.Listener
	rule *ClientCerts
}

func watch(ln net.Listener, cfg *tls.Config) net.Listener {
	if rule := ruleOf(cfg); rule != nil {
		return watched{ln, rule}
	}
	return ln
}

func ruleOf(cfg *tls.Config) *ClientCerts {
	if cfg == nil || cfg.ClientCAs == nil {
		return nil
	}
	if r, ok := rules.Load(cfg.ClientCAs); ok {
		return r.(*ClientCerts)
	}
	return nil
}

func (w watched) Accept() (net.Conn, error) {
	conn, err := w.Listener.Accept()
	if err != nil {
		return nil, err
	}
	if tc, ok := conn.(*tls.Conn); ok {
		go func() {
			herr := tc.HandshakeContext(context.Background())
			guarded(func() {
				var cs *tls.ConnectionState
				if herr == nil {
					s := tc.ConnectionState()
					cs = &s
				}
				w.rule.note(tc.RemoteAddr(), cs, herr)
			})
		}()
	}
	return conn, nil
}

// watchedCreds is watched for a gRPC server, whose credentials make the
// handshake.
type watchedCreds struct {
	credentials.TransportCredentials
	rule *ClientCerts
}

func (w watchedCreds) ServerHandshake(raw net.Conn) (net.Conn, credentials.AuthInfo, error) {
	conn, info, err := w.TransportCredentials.ServerHandshake(raw)
	guarded(func() {
		var cs *tls.ConnectionState
		if ti, ok := info.(credentials.TLSInfo); ok && err == nil {
			cs = &ti.State
		}
		w.rule.note(raw.RemoteAddr(), cs, err)
	})
	return conn, info, err
}

func (w watchedCreds) Clone() credentials.TransportCredentials {
	return watchedCreds{w.TransportCredentials.Clone(), w.rule}
}

// ---- the caller's side ----

const (
	// EnvClientCert and EnvClientKeyFile are what this process shows as a
	// client. Unset, it shows its listener's certificate (UNHEADED_TLS_CERT).
	// They are for a program that serves no TLS, or that is to have another
	// name as a caller: naming UNHEADED_TLS_CERT alone would turn the
	// program's own listener into a TLS one (ServesTLS).
	EnvClientCert    = "UNHEADED_TLS_CLIENT_CERT"
	EnvClientKeyFile = "UNHEADED_TLS_CLIENT_KEY_FILE"
)

// ClientPair names the files this process shows as a client, "" for none. One
// of the two without the other is an error.
func ClientPair() (cert, key string, err error) {
	cert, key = strings.TrimSpace(os.Getenv(EnvClientCert)), strings.TrimSpace(os.Getenv(EnvClientKeyFile))
	if (cert == "") != (key == "") {
		return "", "", fmt.Errorf("tls: %s and %s go together: only one is set", EnvClientCert, EnvClientKeyFile)
	}
	if cert != "" {
		return cert, key, nil
	}
	cert, key = strings.TrimSpace(os.Getenv(EnvCert)), strings.TrimSpace(os.Getenv(EnvKeyFile))
	if cert == "" || key == "" {
		return "", "", nil
	}
	return cert, key, nil
}

// LoadClientPair reads ClientPair's files, nil when none is named. The end of
// the certificate is noted for the metrics.
func LoadClientPair() (*tls.Certificate, error) {
	certFile, keyFile, err := ClientPair()
	if err != nil || certFile == "" {
		return nil, err
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("tls: client certificate: %w", err)
	}
	if leaf := leafOf(&cert); leaf != nil {
		noteCerts(roleClient, "leaf", certFile, []*x509.Certificate{leaf})
	}
	return &cert, nil
}

// showOnlyWhereAsked shows cert to a server that names its issuer among the
// CAs it accepts, and to no other: the config may lead to a public server,
// which has no business with this deployment's names.
func showOnlyWhereAsked(cert *tls.Certificate) func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
	return func(cri *tls.CertificateRequestInfo) (*tls.Certificate, error) {
		leaf := leafOf(cert)
		if leaf == nil || !slices.ContainsFunc(cri.AcceptableCAs, func(dn []byte) bool { return string(dn) == string(leaf.RawIssuer) }) ||
			cri.SupportsCertificate(cert) != nil {
			return &tls.Certificate{}, nil // no certificate, and no error
		}
		return cert, nil
	}
}
