// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package campaigns

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"unheaded/pkg/testport"
)

// answer is a server that greets each connection with what it is given.
func answer(t *testing.T, greeting []byte) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_, _ = c.Write(greeting)
			_ = c.Close()
		}
	}()
	return ln.Addr().String()
}

func titles(r CampaignResult) []string {
	var out []string
	for _, f := range r.Findings {
		out = append(out, f.ID+" "+f.Title)
	}
	return out
}

// With nothing listening D3 reported six tests passed.
func TestD3NothingToLookAtIsNoPass(t *testing.T) {
	quiet := testport.Unheard(t)
	r := NewRunner(Config{GatewayAddr: "http://" + quiet, WotanAddr: quiet}).Run(context.Background(), []string{"d3"})[0]
	if want := []string{"plaintext_grpc", "weak_tls_version", "hsts_header"}; r.TestsPassed != 0 || !slices.Equal(r.NotTested, want) {
		t.Fatalf("%d passed, not tested %q, want %q", r.TestsPassed, r.NotTested, want)
	}
	if rep := GenerateReport([]CampaignResult{r}); strings.Contains(rep, "All campaigns passed") || !strings.Contains(rep, "| d3 | INCOMPLETE |") {
		t.Errorf("report:\n%s", rep)
	}
}

func TestD3FindsAndPasses(t *testing.T) {
	gateway := func(lowest uint16, hsts string) string {
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if hsts != "" {
				w.Header().Set("Strict-Transport-Security", hsts)
			}
		}))
		srv.TLS = &tls.Config{MinVersion: lowest}
		srv.StartTLS()
		t.Cleanup(srv.Close)
		return srv.URL
	}
	run := func(gw string, wotan []byte) CampaignResult {
		return (&D3TransportSecurity{}).Run(context.Background(), Config{GatewayAddr: gw, WotanAddr: answer(t, wotan)})
	}
	if r := run(gateway(tls.VersionTLS13, "max-age=63072000"), []byte{21, 3, 3, 0, 2, 2, 70}); r.TestsPassed != 3 || len(r.NotTested)+len(r.Findings) != 0 {
		t.Errorf("a sound target: %+v", r)
	}
	r := run(gateway(tls.VersionTLS10, ""), []byte{0, 0, 0, 4, 0, 0, 0, 0, 0})
	want := []string{"D3-001 Plaintext gRPC accepted", "D3-002 TLS 1.0 connection accepted", "D3-003 No Strict-Transport-Security header"}
	if got := titles(r); !slices.Equal(got, want) {
		t.Errorf("findings %q, want %q", got, want)
	}
}

// The search asked grep for file names only and then looked for an
// assignment in them, so it could not find one.
func TestD4FindsALiteralSecret(t *testing.T) {
	root := t.TempDir()
	put := func(name, body string) {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	literal := "package x\n\nvar db" + "Password = \"" + strings.Repeat("a1", 6) + "\"\n"
	put(".git/HEAD", "")
	put("a/names.go", "package a\n\nconst passwordEnv, apiKeyFile = \"DB_PASSWORD\", \"/etc/x/keys2.json\"\nvar secretKind = \"certificate\"\n")
	put("a/x_test.go", literal)
	t.Chdir(filepath.Join(root, "a"))
	d := &D4Secrets{}
	if f := d.testHardcodedSecretsInCode(context.Background(), Config{}); f != nil {
		t.Fatalf("a tree without a secret: %+v", f)
	}
	put("b/y.go", literal)
	f := d.testHardcodedSecretsInCode(context.Background(), Config{})
	if f == nil || !strings.HasSuffix(f.Description, "b/y.go:3") {
		t.Fatalf("finding = %+v", f)
	}
}

func TestD4NothingToLookAtIsNoPass(t *testing.T) {
	t.Chdir(t.TempDir())
	r := (&D4Secrets{}).Run(context.Background(), Config{GatewayAddr: "http://" + testport.Unheard(t)})
	for _, name := range []string{"hardcoded_secrets_code", "secrets_in_debug", "git_history_secrets"} {
		if !slices.Contains(r.NotTested, name) {
			t.Errorf("%s had nothing to look at and is not among %q", name, r.NotTested)
		}
	}
}
