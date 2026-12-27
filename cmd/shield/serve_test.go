// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"net/http"
	"testing"

	"unheaded/pkg/tls/pqtest"
)

// UNHEADED_TLS_ENABLED was read by every other daemon and passed over here.
func TestNewServer_TLS(t *testing.T) {
	h := http.NotFoundHandler()
	t.Setenv("UNHEADED_TLS_ENABLED", "true")
	t.Setenv("UNHEADED_TLS_MTLS_ENABLED", "false")
	t.Setenv("UNHEADED_TLS_CERT", "")
	t.Setenv("UNHEADED_TLS_KEY_FILE", "")
	if _, _, err := newServer("127.0.0.1:0", h); err == nil {
		t.Error("TLS on with no certificate: no error, want refusal to start")
	}
	cert, key := pqtest.WritePEM(t, t.TempDir(), pqtest.SelfSigned(t))
	t.Setenv("UNHEADED_TLS_CERT", cert)
	t.Setenv("UNHEADED_TLS_KEY_FILE", key)
	srv, on, err := newServer("127.0.0.1:0", h)
	if err != nil || !on || srv.TLSConfig == nil {
		t.Fatalf("TLS on: on=%v err=%v", on, err)
	}
	t.Setenv("UNHEADED_TLS_ENABLED", "false")
	if srv, on, err := newServer("127.0.0.1:0", h); err != nil || on || srv.TLSConfig != nil {
		t.Fatalf("TLS off: on=%v err=%v", on, err)
	}
}

func TestPortFromEnv(t *testing.T) {
	for env, want := range map[string]int{"": 7, "19010": 19010, "19010abc": 0, "0": 0, "70000": 0, "x": 0} {
		t.Setenv("SHIELD_PORT", env)
		port := 7
		err := portFromEnv(&port)
		if want == 0 {
			if err == nil || port != 7 {
				t.Errorf("%q: port %d err %v, want an error", env, port, err)
			}
		} else if err != nil || port != want {
			t.Errorf("%q: port %d err %v, want %d", env, port, err, want)
		}
	}
}
