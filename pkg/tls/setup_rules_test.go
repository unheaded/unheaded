// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tls_test

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	pqtls "unheaded/pkg/tls"
	"unheaded/pkg/tls/pqtest"
)

// With client certificates asked for (the default when TLS is on), a service
// serves who shows one of the deployment CA's, and nobody else. A client made
// from the same settings shows it.
func TestMutualTLSFromTheEnvironment(t *testing.T) {
	get := func(url string) error {
		c, err := pqtls.ClientFromEnv(0)
		if err != nil {
			t.Fatal(err)
		}
		if c.Timeout != 30*time.Second {
			t.Errorf("no timeout asked for: %s, want 30s", c.Timeout)
		}
		defer c.CloseIdleConnections()
		resp, err := c.Get(url)
		if err != nil {
			return err
		}
		_, err = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return err
	}
	devPKI(t)
	t.Setenv("UNHEADED_TLS_MTLS_ENABLED", "")
	_, port, _ := net.SplitHostPort(serve(t))
	url := "https://localhost:" + port + "/"
	if err := get(url); err != nil {
		t.Fatalf("a client with the deployment's certificate: %v", err)
	}
	ours := os.Getenv("UNHEADED_TLS_CA_CERT")
	t.Setenv("UNHEADED_TLS_CERT", "")
	if err := get(url); err == nil {
		t.Error("a client with no certificate was served")
	}
	devPKI(t) // another deployment's certificate, with the right CA for the server's
	t.Setenv("UNHEADED_TLS_CA_CERT", ours)
	if err := get(url); err == nil {
		t.Error("a client with another CA's certificate was served")
	}
	t.Setenv("UNHEADED_TLS_CERT", filepath.Join(t.TempDir(), "absent.pem"))
	if _, err := pqtls.ClientFromEnv(time.Second); err == nil {
		t.Error("a client certificate that cannot be read is no error")
	}
}

func TestGRPCClientCredentialsFromEnv(t *testing.T) {
	devPKI(t)
	if c, on, err := pqtls.GRPCClientCredentialsFromEnv(); err != nil || !on || c == nil || c.Info().SecurityProtocol != "tls" {
		t.Errorf("TLS on: %v, %v, %v", c, on, err)
	}
	t.Setenv("UNHEADED_TLS_CA_CERT", "")
	if c, _, err := pqtls.GRPCClientCredentialsFromEnv(); err == nil || c != nil {
		t.Errorf("TLS on without a CA: %v, %v", c, err)
	}
	t.Setenv("UNHEADED_TLS_ENABLED", "")
	if c, on, err := pqtls.GRPCClientCredentialsFromEnv(); err != nil || on || c != nil {
		t.Errorf("TLS off: %v, %v, %v; want none, for the caller to decide", c, on, err)
	}
}

// ListenAndServe is what every service starts with: TLS where the server has
// a config, plain HTTP where it has none, and never the one for the other.
func TestListenAndServeIsWhatTheServerSays(t *testing.T) {
	cert := pqtest.SelfSigned(t)
	trusts := pqtls.ApplyStrict(&tls.Config{RootCAs: pqtest.Pool(cert), ServerName: "localhost"})
	c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: trusts}}
	defer c.CloseIdleConnections()
	for scheme, other := range map[string]string{"http": "https", "https": "http"} {
		addr := make(chan string, 1)
		srv := &http.Server{Addr: "127.0.0.1:0", Handler: okHandler, ReadHeaderTimeout: 5 * time.Second,
			BaseContext: func(ln net.Listener) context.Context { addr <- ln.Addr().String(); return context.Background() }}
		if scheme == "https" {
			srv.TLSConfig = pqtls.ApplyStrict(&tls.Config{Certificates: []tls.Certificate{cert}})
		}
		ended := make(chan error, 1)
		go func() { ended <- pqtls.ListenAndServe(srv) }()
		var at string
		select {
		case at = <-addr:
		case err := <-ended:
			t.Fatalf("%s: %v", scheme, err)
		}
		serveBody(t, c, scheme+"://"+at)
		if resp, err := c.Get(other + "://" + at); err == nil {
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if string(b) == "ok" {
				t.Errorf("a server for %s answered %s", scheme, other)
			}
		}
		_ = srv.Close()
		<-ended
	}
}

// A config with none of this package's profiles is served as it is.
func TestAConfigWithoutAProfileIsServedAsItIs(t *testing.T) {
	cert := pqtest.SelfSigned(t)
	addr := listen(t, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13}, pqtls.NewListener)
	if cs, err := dialGroups(addr, cert, tls.X25519); err != nil || cs.CurveID != tls.X25519 {
		t.Errorf("%v, %v", cs.CurveID, err)
	}
}

// The hook that counts a server's refused hellos goes on to the caller's own.
func TestTheHelloHookKeepsTheCallersOwn(t *testing.T) {
	want, asked := &tls.Config{MinVersion: tls.VersionTLS13}, 0
	c := pqtls.ApplyStrict(&tls.Config{GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) { asked++; return want, nil }})
	got, err := pqtls.ObserveHellos(c).GetConfigForClient(&tls.ClientHelloInfo{
		SupportedVersions: []uint16{tls.VersionTLS13}, SupportedCurves: c.CurvePreferences, CipherSuites: []uint16{tls.TLS_AES_256_GCM_SHA384}})
	if got != want || err != nil || asked != 1 {
		t.Errorf("%v, %v, asked %d times", got, err, asked)
	}
}

// A unit that only dials (TLS on, a CA, no certificate) serves plain HTTP,
// and so does one whose certificate is there while TLS is off.
func TestServesTLSNeedsAllThree(t *testing.T) {
	devPKI(t)
	if !pqtls.ServesTLS() {
		t.Fatal("TLS on with a certificate and a key: not served")
	}
	for _, v := range []string{"UNHEADED_TLS_ENABLED", "UNHEADED_TLS_CERT", "UNHEADED_TLS_KEY_FILE"} {
		t.Run(v, func(t *testing.T) {
			t.Setenv(v, "")
			if pqtls.ServesTLS() {
				t.Errorf("TLS served without %s", v)
			}
		})
	}
}
