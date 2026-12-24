// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"io"
	"math/big"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"
)

// fakeWell speaks just enough of PostgreSQL's protocol to refuse a password,
// and to let one in and then refuse every statement that has a value. What it
// says quotes the value, as PostgreSQL's messages do.
type fakeWell struct {
	port string
	tls  *tls.Config

	mu         sync.Mutex
	lets       bool     // the password is good
	passwords  []string // as they came
	statements int      // with a value
}

func newFakeWell(t *testing.T) *fakeWell {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	about := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, about, about, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeWell{port: strconv.Itoa(ln.Addr().(*net.TCPAddr).Port),
		tls: &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				f.serve(c)
			}()
		}
	}()
	return f
}

// env is the settings that lead to it.
func (f *fakeWell) env(password string) map[string]string {
	return map[string]string{"ZHEN_DB_HOST": "127.0.0.1", "ZHEN_DB_PORT": f.port, "ZHEN_DB_PASSWORD": password, "ZHEN_DB_SSLMODE": "require", "ZHEN_DB_TIMEOUT": "2s"}
}

func (f *fakeWell) letIn(yes bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lets = yes
}

func (f *fakeWell) seen() (passwords []string, statements int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.passwords...), f.statements
}

func message(kind byte, body []byte) []byte {
	return append(binary.BigEndian.AppendUint32([]byte{kind}, uint32(len(body)+4)), body...)
}

func pgError(code, text string) []byte {
	return message('E', []byte("SERROR\x00C"+code+"\x00M"+text+"\x00\x00"))
}

func (f *fakeWell) serve(raw net.Conn) {
	_ = raw.SetDeadline(time.Now().Add(time.Minute))
	ask := make([]byte, 8) // SSLRequest
	if _, err := io.ReadFull(raw, ask); err != nil {
		return
	}
	_, _ = raw.Write([]byte("S"))
	c := tls.Server(raw, f.tls)
	size := make([]byte, 4)
	if _, err := io.ReadFull(c, size); err != nil {
		return
	}
	if _, err := io.CopyN(io.Discard, c, int64(binary.BigEndian.Uint32(size))-4); err != nil { // the startup message
		return
	}
	_, _ = c.Write(message('R', []byte{0, 0, 0, 3})) // the password, please
	head, ready := make([]byte, 5), message('Z', []byte("I"))
	var values bytes.Buffer
	for {
		if _, err := io.ReadFull(c, head); err != nil {
			return
		}
		body := make([]byte, binary.BigEndian.Uint32(head[1:])-4)
		if _, err := io.ReadFull(c, body); err != nil {
			return
		}
		switch head[0] {
		case 'p':
			password := string(bytes.TrimRight(body, "\x00"))
			f.mu.Lock()
			f.passwords = append(f.passwords, password)
			lets := f.lets
			f.mu.Unlock()
			if !lets {
				_, _ = c.Write(pgError("28P01", "password "+password+" is wrong"))
				return
			}
			_, _ = c.Write(append(message('R', []byte{0, 0, 0, 0}), ready...))
		case 'Q': // a ping, or the look at a table
			_, _ = c.Write(append(message('C', []byte("SELECT 0\x00")), ready...))
		case 'P', 'D':
			values.Write(body)
		case 'S':
			f.mu.Lock()
			f.statements++
			f.mu.Unlock()
			_, _ = c.Write(append(pgError("42501", "no: "+values.String()), ready...))
			values.Reset()
		case 'X':
			return
		}
	}
}
