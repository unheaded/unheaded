// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package cmd

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	utls "unheaded/pkg/tls"
)

// tlsServer is an API with a certificate of its own CA. It wants a client
// certificate of that CA when mutual is set. The files are what a context names.
func tlsServer(t *testing.T, mutual bool) (addr, ca, cert, key string) {
	t.Helper()
	authority, err := utls.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	issue := func(name string) (*utls.ServiceCert, string, string) {
		c, err := authority.IssueCert(utls.CertRequest{ServiceName: name})
		if err != nil {
			t.Fatal(err)
		}
		certFile, keyFile := filepath.Join(dir, name+".crt"), filepath.Join(dir, name+".key")
		if err := errors.Join(os.WriteFile(certFile, c.CertPEM, 0o600), os.WriteFile(keyFile, c.KeyPEM, 0o600)); err != nil {
			t.Fatal(err)
		}
		return c, certFile, keyFile
	}
	sc, _, _ := issue("server")
	_, cert, key = issue("client")
	pair, err := tls.X509KeyPair(sc.CertPEM, sc.KeyPEM)
	if err != nil {
		t.Fatal(err)
	}
	ca = filepath.Join(dir, "ca.crt")
	if err := os.WriteFile(ca, authority.CertPEM(), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "[]") }))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{pair}}
	if mutual {
		pool := x509.NewCertPool()
		pool.AppendCertsFromPEM(authority.CertPEM())
		srv.TLS.ClientAuth, srv.TLS.ClientCAs = tls.RequireAndVerifyClientCert, pool
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv.URL, ca, cert, key
}

func contextFile(endpoint string, more ...string) string {
	text := "current_context: prod\ncontexts:\n  prod:\n    endpoint: " + endpoint + "\n"
	for _, m := range more {
		text += "    " + m + "\n"
	}
	return text
}

// The context's CA is the one that is trusted, and its certificate is shown.
func TestContext_TLSSettingsAreUsed(t *testing.T) {
	t.Setenv("AUTH_KEY_FILE", "")
	t.Setenv("UNHEADED_TOKEN", "x")
	addr, ca, cert, key := tlsServer(t, true)
	_, otherCA, otherCert, otherKey := tlsServer(t, false)
	for name, tc := range map[string]struct {
		set []string
		ok  bool
	}{
		"all three":             {[]string{"tls_ca: " + ca, "tls_cert: " + cert, "tls_key: " + key}, true},
		"no CA":                 {[]string{"tls_cert: " + cert, "tls_key: " + key}, false},
		"another CA":            {[]string{"tls_ca: " + otherCA, "tls_cert: " + cert, "tls_key: " + key}, false},
		"no client certificate": {[]string{"tls_ca: " + ca}, false},
		"one of another CA":     {[]string{"tls_ca: " + ca, "tls_cert: " + otherCert, "tls_key: " + otherKey}, false},
	} {
		userConfig(t, contextFile(addr, tc.set...))
		if err := NewRootCommand().Execute([]string{"container", "list"}); (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A setting that cannot be used is refused by its name, by config validate too.
func TestContext_TLSSettingsThatCannotBeUsed(t *testing.T) {
	addr, ca, cert, key := tlsServer(t, false)
	t.Chdir(filepath.Dir(ca)) // where a ca.crt is
	empty := filepath.Join(t.TempDir(), "empty.pem")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		set  []string
		want string
	}{
		"a missing file":       {[]string{"tls_ca: /nonexistent/ca.crt"}, "tls_ca"},
		"an empty CA":          {[]string{"tls_ca: " + empty}, "tls_ca"},
		"no full path":         {[]string{"tls_ca: ca.crt"}, "tls_ca"},
		"a CA that is none":    {[]string{"tls_ca: " + key}, "CA certificate"},
		"a cert without a key": {[]string{"tls_ca: " + ca, "tls_cert: " + cert}, "tls_key"},
		"a key without a cert": {[]string{"tls_ca: " + ca, "tls_key: " + key}, "tls_cert"},
	} {
		userConfig(t, contextFile(addr, tc.set...))
		if err := NewRootCommand().Execute([]string{"container", "list"}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
		if err := NewRootCommand().Execute([]string{"config", "validate"}); err == nil {
			t.Errorf("%s: config validate calls it valid", name)
		}
	}
}

// Over plain http nothing would be checked: the setting is no promise there.
func TestContext_TLSSettingsWithoutHTTPS(t *testing.T) {
	asked := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { asked = true; _, _ = io.WriteString(w, "[]") }))
	defer srv.Close()
	_, ca, _, _ := tlsServer(t, false)
	userConfig(t, contextFile(srv.URL, "tls_ca: "+ca))
	if err := NewRootCommand().Execute([]string{"container", "list"}); err == nil || !strings.Contains(err.Error(), "tls_ca") || asked {
		t.Errorf("%v, asked: %v", err, asked)
	}
}

func TestConfigSet_TLSSettings(t *testing.T) {
	path := userConfig(t, contextFile("https://prod:17000"))
	for _, k := range []string{"tls_ca", "tls_cert", "tls_key"} {
		if err := NewRootCommand().Execute([]string{"config", "set", "contexts.prod." + k, "/x/" + k}); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"tls_ca", "tls_cert", "tls_key"} {
		if !strings.Contains(string(b), k+": /x/"+k) {
			t.Errorf("%s is not in\n%s", k, b)
		}
		c, err := LoadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if got, err := getConfigValue(c, "contexts.prod."+k); err != nil || got != "/x/"+k {
			t.Errorf("%s: %q, %v", k, got, err)
		}
	}
}

// An --output that is none is a mistake, not a table.
func TestExecute_UnknownOutput(t *testing.T) {
	userConfig(t, contextFile("https://prod:17000"))
	var ue *UsageError
	if err := NewRootCommand().Execute([]string{"--output", "jsn", "version"}); !errors.As(err, &ue) || !strings.Contains(err.Error(), "jsn") {
		t.Errorf("%v", err)
	}
	// The file's own can still be mended with the CLI.
	userConfig(t, contextFile("https://prod:17000")+"defaults:\n  output_format: jsn\n")
	if err := NewRootCommand().Execute([]string{"config", "set", "defaults.output_format", "json"}); err != nil {
		t.Error(err)
	}
}
