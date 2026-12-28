// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// Acting on LXD is off unless a switch says exactly "true".
func TestLoadConfig_ActingIsOptIn(t *testing.T) {
	switches := func(c *Config) [3]bool { return [3]bool{c.Enforce, c.Prune, c.Chaos} }
	set := func(v string) {
		for _, k := range []string{"CUIRASS_ENFORCE", "CUIRASS_PRUNE", "CUIRASS_CHAOS"} {
			t.Setenv(k, v)
		}
	}
	for v, want := range map[string]bool{"": false, "1": false, "TRUE": false, "yes": false, "true": true} {
		set(v)
		if got := switches(loadConfig("")); got != [3]bool{want, want, want} {
			t.Errorf("%q: enforce, prune, chaos = %v, want %v", v, got, want)
		}
	}
	file := func(body string) string {
		p := filepath.Join(t.TempDir(), "daemon.yaml")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	set("true")
	if got := switches(loadConfig(file("enforce: false\nprune: false\n"))); got != [3]bool{false, false, true} {
		t.Errorf("the file turns both off: %v", got)
	}
	set("")
	if got := switches(loadConfig(file("enforce: true\nprune: true\n"))); got != [3]bool{true, true, false} {
		t.Errorf("the file turns both on: %v", got)
	}
}

// The client checks a proxy and the limits itself: the desired state file is
// not checked again when it is read.
func TestLXDREST_ChecksTheSpecBeforeSending(t *testing.T) {
	f := newFakeLXD()
	f.instances["web"] = instance("web", "Running", map[string]string{ManagedLabel: "true"})
	c := unixLXD(t, f, "")
	everywhere := &ProxySpec{Listen: "tcp:0.0.0.0:26000", Connect: "tcp:127.0.0.1:80"}
	for name, err := range map[string]error{
		"negative cpu":     c.CreateContainer(t.Context(), &ContainerSpec{ID: "a", Image: "x", CPU: -1}),
		"negative memory":  c.CreateContainer(t.Context(), &ContainerSpec{ID: "a", Image: "x", Memory: -1}),
		"create, any host": c.CreateContainer(t.Context(), &ContainerSpec{ID: "a", Image: "x", Proxy: everywhere}),
		"update, any host": c.UpdateProxy(t.Context(), "web", everywhere),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if log := f.callLog(); log != "" {
		t.Errorf("sent:\n%s", log)
	}
	padded := &ProxySpec{Listen: "tcp:127.0.0.1:0026000", Connect: "tcp:127.0.0.1:80"}
	if err := padded.validate(nil); err == nil {
		t.Error("a padded port is accepted: the same endpoint in two spellings is two owners")
	}
}

// LXD answers a client it does not trust too, with less.
func TestLXDREST_UntrustedClientIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"type": "sync", "metadata": map[string]string{"auth": "untrusted"}})
	}))
	defer srv.Close()
	c := &lxdREST{http: srv.Client(), base: srv.URL}
	if _, err := c.serverInfo(context.Background()); err == nil {
		t.Error("an untrusted client is reported as trusted")
	}
}

func TestLXDREST_RefusesTLS12(t *testing.T) {
	dir := t.TempDir()
	serverCrt, _, serverPair := selfSigned(t, dir, "server")
	clientCrt, clientKey, _ := selfSigned(t, dir, "client")
	srv := httptest.NewUnstartedServer(newFakeLXD().handler())
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{serverPair}, MaxVersion: tls.VersionTLS12}
	srv.StartTLS()
	defer srv.Close()
	c, err := newLXDREST(LXDRESTConfig{URL: srv.URL, ClientCert: clientCrt, ClientKey: clientKey, ServerCert: serverCrt})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.serverInfo(t.Context()); err == nil {
		t.Error("spoke TLS 1.2 with the pinned server")
	}
}
