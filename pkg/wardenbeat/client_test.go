// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package wardenbeat

import (
	"context"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"unheaded/pkg/auth"
	"unheaded/pkg/auth/authtest"
	"unheaded/pkg/expectations"
	utls "unheaded/pkg/tls"
)

func newCA(t *testing.T) *utls.CA {
	t.Helper()
	ca, err := utls.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	return ca
}

// serve is a mailer's listener with a certificate of ca, and h behind it.
func serve(t *testing.T, ca *utls.CA, h http.Handler) string {
	t.Helper()
	sc, err := ca.IssueCert(utls.CertRequest{ServiceName: "alert-mailer", TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := utls.NewServerTLSConfig(utls.ServerConfig{CertPEM: sc.CertPEM, KeyPEM: sc.KeyPEM})
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h, TLSConfig: utls.ApplyStrict(cfg), ReadHeaderTimeout: 5 * time.Second}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = utls.Serve(srv, ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return ln.Addr().String()
}

func newClient(t *testing.T, f *authtest.Fixture, pool *x509.CertPool, timeout time.Duration) *Client {
	t.Helper()
	c, err := NewClient("warden-west", filepath.Join(f.Keys, "warden-west.key"), pool, timeout)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// The token opens the mailer of the host it is for, and not the other one's:
// the audience is the target's.
func TestATokenIsMintedForItsTarget(t *testing.T) {
	f := authtest.New(t, "alert-mailer-west", "warden-west")
	ca := newCA(t)
	answer := expectations.BeatAnswer{Path: expectations.AlertPath{State: expectations.PathUnknown, Role: expectations.RolePrimary}, DigestDay: "2026-12-26"}
	mailer := func(host string) string {
		chain, err := auth.NewServiceChain(f.Config("alert-mailer-"+host, "warden-west"), auth.ServiceRoutes{})
		if err != nil {
			t.Fatal(err)
		}
		return serve(t, ca, chain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if r.Method != http.MethodPost || r.URL.Path != "/v1/beat/west" || string(body) != "the beat" || auth.IdentityFromContext(r.Context()).Subject != "warden-west" {
				http.Error(w, "", http.StatusTeapot)
				return
			}
			if host != "west" {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			raw, _ := answer.Encode()
			_, _ = w.Write(raw)
		})))
	}
	west, east := mailer("west"), mailer("east")
	c := newClient(t, f, ca.CertPool(), 5*time.Second)
	if r := c.Post(t.Context(), Target{"west", west}, "west", []byte("the beat")); r.Outcome != Taken || r.Answer == nil || *r.Answer != answer {
		t.Errorf("west's mailer: %+v", r)
	}
	if r := c.Post(t.Context(), Target{"east", east}, "west", []byte("the beat")); r.Outcome != Taken || r.Answer != nil {
		t.Errorf("east's mailer: %+v", r)
	}
	if r := c.Post(t.Context(), Target{"west", east}, "west", []byte("the beat")); r.Outcome != Refused || r.Why != "status 403" {
		t.Errorf("a token for west shown to east's mailer: %+v", r)
	}
}

// What a failure means: only silence is silence.
// unheard is an address that refuses every connection until the test ends: its
// port is bound and nothing listens. A port that was only freed is soon some
// other test's server.
func unheard(t *testing.T) string {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Fatal(err)
	}
	sa, err := syscall.Getsockname(fd)
	if err != nil {
		t.Fatal(err)
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(sa.(*syscall.SockaddrInet4).Port))
}

func TestWhatAFailureMeans(t *testing.T) {
	f := authtest.New(t, "warden-west")
	ca := newCA(t)
	status := func(code int, body string) string {
		return serve(t, ca, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if code >= 300 && code < 400 {
				w.Header().Set("Location", "https://192.0.2.1/")
			}
			w.WriteHeader(code)
			_, _ = io.WriteString(w, body)
		}))
	}
	listener := func(each func(net.Conn)) string {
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
				each(c)
			}
		}()
		return ln.Addr().String()
	}
	// Held to the end of the test: a connection nobody refers to is closed by
	// the garbage collector, and a closed one is Refused.
	held := make(chan net.Conn, 16)
	gone := listener(func(c net.Conn) { held <- c })
	t.Cleanup(func() {
		for len(held) > 0 {
			_ = (<-held).Close()
		}
	})
	closed := unheard(t)
	c := newClient(t, f, ca.CertPool(), 400*time.Millisecond)
	for name, tc := range map[string]struct {
		addr string
		want Outcome
	}{
		"nothing listens":                   {closed, Silent},
		"it takes the connection and hangs": {gone, Silent},
		"it closes the connection":          {listener(func(c net.Conn) { _ = c.Close() }), Refused},
		"it is no TLS":                      {listener(func(c net.Conn) { _, _ = io.WriteString(c, "HTTP/1.0 400 no\r\n\r\n"); _ = c.Close() }), Refused},
		"another CA's certificate":          {serve(t, newCA(t), http.NotFoundHandler()), Refused},
		"401":                               {status(401, ""), Refused},
		"409":                               {status(409, ""), Refused},
		"429":                               {status(429, ""), Refused},
		"500":                               {status(500, ""), Refused},
		"a redirect":                        {status(307, ""), Refused},
		"200 and no answer":                 {status(200, "{}"), Refused},
		"200 and a flood":                   {status(200, strings.Repeat("x", 1<<20)), Refused},
	} {
		if r := c.Post(t.Context(), Target{"west", tc.addr}, "west", []byte("{}")); r.Outcome != tc.want || r.Answer != nil || r.Why == "" {
			t.Errorf("%s: %+v, want outcome %d", name, r, tc.want)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if r := c.Post(ctx, Target{"west", closed}, "west", []byte("{}")); r.Outcome != Canceled {
		t.Errorf("a round that was cut: %+v", r)
	}
}

// Without a key or a CA there is no client: the warden does not start.
func TestAClientNeedsItsKeyAndTheCA(t *testing.T) {
	f := authtest.New(t, "warden-west")
	key := filepath.Join(f.Keys, "warden-west.key")
	if _, err := NewClient("warden-west", key, nil, time.Second); err == nil {
		t.Error("a client with no CA")
	}
	if _, err := NewClient("warden-west", key+"x", newCA(t).CertPool(), time.Second); err == nil {
		t.Error("a client with no key")
	}
}
