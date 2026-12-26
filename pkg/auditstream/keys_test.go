// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package auditstream

import (
	"crypto/tls"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newKey(t *testing.T) *Key {
	t.Helper()
	k, c, err := NewKey("test")
	if err != nil {
		t.Fatal(err)
	}
	key, err := ParseKey(k, c)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// shake runs one handshake and says what each end thought of it.
func shake(t *testing.T, client, server *tls.Config) (cs tls.ConnectionState, cerr, serr error) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	a, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	b, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []net.Conn{a, b} {
		_ = c.SetDeadline(time.Now().Add(20 * time.Second))
		defer func() { _ = c.Close() }()
	}
	done := make(chan error, 1)
	go func() {
		s := tls.Server(b, server)
		err := s.Handshake()
		if err == nil {
			_, err = s.Write([]byte("x"))
		}
		done <- err
		_ = b.Close()
	}()
	c := tls.Client(a, client)
	if cerr = c.Handshake(); cerr == nil {
		_, cerr = io.ReadFull(c, make([]byte, 1)) // a refused client certificate is said here
	}
	cs = c.ConnectionState()
	_ = a.Close()
	return cs, cerr, <-done
}

func TestLink(t *testing.T) {
	sender, other, receiver := newKey(t), newKey(t), newKey(t)
	cs, cerr, serr := shake(t, sender.ClientConfig(receiver.Cert()), receiver.ServerConfig([]*Cert{other.Cert(), sender.Cert()}))
	if cerr != nil || serr != nil {
		t.Fatalf("client %v, server %v", cerr, serr)
	}
	if cs.Version != tls.VersionTLS13 || cs.CurveID != tls.SecP384r1MLKEM1024 || cs.CipherSuite != tls.TLS_AES_256_GCM_SHA384 {
		t.Errorf("version %x, group %s, suite %s", cs.Version, cs.CurveID, tls.CipherSuiteName(cs.CipherSuite))
	}
	if Peer(cs, []*Cert{sender.Cert(), receiver.Cert()}) != 1 || Peer(cs, []*Cert{other.Cert()}) != -1 || Peer(tls.ConnectionState{}, []*Cert{other.Cert()}) != -1 {
		t.Error("the peer is somebody else")
	}

	in1970 := func(cfg *tls.Config) *tls.Config {
		cfg.Time = func() time.Time { return time.Unix(60, 0) }
		return cfg
	}
	if _, cerr, serr := shake(t, in1970(sender.ClientConfig(receiver.Cert())), in1970(receiver.ServerConfig([]*Cert{sender.Cert()}))); cerr != nil || serr != nil {
		t.Errorf("in 1970: client %v, server %v", cerr, serr)
	}
}

func TestLink_Refused(t *testing.T) {
	sender, receiver, thief := newKey(t), newKey(t), newKey(t)
	good := func() (*tls.Config, *tls.Config) {
		return sender.ClientConfig(receiver.Cert()), receiver.ServerConfig([]*Cert{sender.Cert()})
	}
	for name, change := range map[string]func(c, s *tls.Config) (*tls.Config, *tls.Config){
		"a receiver nobody knows": func(c, _ *tls.Config) (*tls.Config, *tls.Config) {
			return c, thief.ServerConfig([]*Cert{sender.Cert()})
		},
		"a sender nobody knows": func(_, s *tls.Config) (*tls.Config, *tls.Config) { return thief.ClientConfig(receiver.Cert()), s },
		"no certificate":        func(c, s *tls.Config) (*tls.Config, *tls.Config) { c.Certificates = nil; return c, s },
		"TLS 1.2": func(c, s *tls.Config) (*tls.Config, *tls.Config) {
			c.MinVersion, c.MaxVersion = tls.VersionTLS12, tls.VersionTLS12
			return c, s
		},
		"a classical group": func(c, s *tls.Config) (*tls.Config, *tls.Config) {
			c.CurvePreferences = []tls.CurveID{tls.X25519, tls.CurveP384}
			return c, s
		},
		"ML-KEM-768": func(c, s *tls.Config) (*tls.Config, *tls.Config) {
			c.CurvePreferences = []tls.CurveID{tls.X25519MLKEM768}
			return c, s
		},
		// The pool alone would let these through.
		"another certificate in the pool, sender": func(_, s *tls.Config) (*tls.Config, *tls.Config) {
			s.ClientCAs = pool([]*Cert{sender.Cert(), thief.Cert()})
			return thief.ClientConfig(receiver.Cert()), s
		},
		"another certificate in the pool, receiver": func(c, _ *tls.Config) (*tls.Config, *tls.Config) {
			c.RootCAs = pool([]*Cert{receiver.Cert(), thief.Cert()})
			return c, thief.ServerConfig([]*Cert{sender.Cert()})
		},
	} {
		c, s := change(good())
		if _, cerr, serr := shake(t, c, s); cerr == nil || serr == nil && !strings.Contains(name, "receiver") {
			t.Errorf("%s: client %v, server %v", name, cerr, serr)
		}
	}
	// What the handshake settled on is looked at again by each end.
	cfg := sender.ClientConfig(receiver.Cert())
	state, _, _ := shake(t, cfg, receiver.ServerConfig([]*Cert{sender.Cert()}))
	weak, classical := state, state
	weak.CipherSuite = tls.TLS_AES_128_GCM_SHA256
	classical.CurveID = tls.X25519
	if cfg.VerifyConnection(state) != nil || cfg.VerifyConnection(weak) == nil || cfg.VerifyConnection(classical) == nil {
		t.Error("the suite or the group is not looked at")
	}
}

func TestKey_Refused(t *testing.T) {
	k1, c1, err := NewKey("a")
	if err != nil {
		t.Fatal(err)
	}
	k2, c2, _ := NewKey("b")
	for name, c := range map[string][2][]byte{
		"not a pair":   {k1, c2},
		"swapped":      {c1, k1},
		"two in a row": {k1, append(append([]byte{}, c1...), c2...)},
		"nothing":      {nil, nil},
	} {
		if _, err := ParseKey(c[0], c[1]); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
	a, _ := ParseCert(c1)
	b, _ := ParseCert(c2)
	if _, err := ParseKey(k2, c2); err != nil || !a.Equal(a) || a.Equal(b) || a.Fingerprint() == b.Fingerprint() || len(a.Fingerprint()) != 96 {
		t.Errorf("certificates: %v", err)
	}
}

func TestWriteKey(t *testing.T) {
	dir := t.TempDir()
	c, err := WriteKey(dir, "west")
	if err != nil {
		t.Fatal(err)
	}
	key, cert := filepath.Join(dir, KeyFile), filepath.Join(dir, CertFile)
	k, err := ReadKey(key, cert)
	if err != nil || !k.Cert().Equal(c) {
		t.Fatalf("read back: %v", err)
	}
	if st, err := os.Stat(key); err != nil || st.Mode().Perm() != 0o400 {
		t.Errorf("the key's mode is %v, %v", st.Mode(), err)
	}
	// Even where the modes would let it.
	for _, f := range []string{key, cert} {
		if err := os.Chmod(f, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := WriteKey(dir, "west"); err == nil {
		t.Error("a key was written over")
	}
	if again, err := ReadCert(cert); err != nil || !again.Equal(c) {
		t.Errorf("the certificate is another: %v", err)
	}
}

func TestGoodbye(t *testing.T) {
	key, other := newKey(t), newKey(t)
	_, _, h := two(t)
	r, err := key.Goodbye("west/full", h, WhyHost, when)
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := h.Next("west/full", when, r)
	if err != nil {
		t.Fatal(err)
	}
	l, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	if why, err := key.Cert().CheckGoodbye(l); err != nil || why != WhyHost {
		t.Fatalf("%q %v", why, err)
	}
	if _, err := other.Cert().CheckGoodbye(l); err == nil {
		t.Error("signed by somebody else")
	}
	for name, change := range map[string]func(*Line){
		"stream": func(l *Line) { l.Stream = "west/zhen" },
		"life":   func(l *Line) { l.Life = NewLife() },
		"number": func(l *Line) { l.N++ },
		"after":  func(l *Line) { l.Prev = strings.Repeat("1", 96) },
		"why":    func(l *Line) { l.Data = []byte(strings.Replace(string(l.Data), WhyHost, WhyProgram, 1)) },
		"reason": func(l *Line) {
			r, _ := key.Goodbye("west/full", h, "tea", when)
			l.Data = r.Data
		},
		"kind":   func(l *Line) { l.Data = []byte(strings.Replace(string(l.Data), KindGoodbye, KindBeat, 1)) },
		"source": func(l *Line) { l.Source = "journal" },
	} {
		c := *l
		change(&c)
		if _, err := key.Cert().CheckGoodbye(&c); err == nil {
			t.Errorf("%s: another one, and the signature is good", name)
		}
	}
}
