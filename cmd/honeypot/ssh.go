// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"errors"
	"slices"

	"github.com/rs/zerolog"
	"golang.org/x/crypto/ssh"
)

var errDenied = errors.New("permission denied")

const maxAttempts = 6

// ssh runs a real handshake that never lets anyone in. Passwords are kept
// only as an HMAC and a length (ADR-153 H3).
func (s *server) ssh(c *capture, d Decoy, ev *zerolog.Event) {
	var users, macs []string
	var lens []int
	count := func(method string) {
		if ctr := s.m.auth[d.Name][method]; ctr != nil {
			ctr.Inc()
		}
	}
	user := func(cm ssh.ConnMetadata) {
		if u := escape([]byte(cm.User()), maxField); len(users) < maxAttempts && !slices.Contains(users, u) {
			users = append(users, u)
		}
	}
	secret := func(pw []byte) {
		if len(macs) < maxAttempts {
			macs = append(macs, s.k.passwordMAC(pw))
			lens = append(lens, len(pw))
		}
	}
	client := ""
	cfg := &ssh.ServerConfig{
		ServerVersion: d.Banner,
		MaxAuthTries:  maxAttempts,
		PasswordCallback: func(cm ssh.ConnMetadata, pw []byte) (*ssh.Permissions, error) {
			count("password")
			user(cm)
			secret(pw)
			return nil, errDenied
		},
		PublicKeyCallback: func(cm ssh.ConnMetadata, _ ssh.PublicKey) (*ssh.Permissions, error) {
			count("publickey")
			user(cm)
			return nil, errDenied
		},
		KeyboardInteractiveCallback: func(cm ssh.ConnMetadata, ask ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
			count("keyboard-interactive")
			user(cm)
			if a, err := ask("", "", []string{"Password: "}, []bool{false}); err == nil && len(a) == 1 {
				secret([]byte(a[0]))
			}
			return nil, errDenied
		},
		AuthLogCallback: func(cm ssh.ConnMetadata, _ string, _ error) { client = escape(cm.ClientVersion(), maxField) },
	}
	cfg.AddHostKey(s.k.host)
	// Every callback refuses, so a connection that comes back is a bug:
	// close it and accept nothing on it.
	if conn, _, _, err := ssh.NewServerConn(c, cfg); err == nil {
		_ = conn.Close()
		s.log.Error().Str("event", "ssh_let_in").Str("decoy", d.Name).Msg("a login succeeded against a decoy that refuses all of them")
	}
	ev.Str("client", client).Strs("users", users)
	if len(macs) > 0 {
		ev.Str("pw_hmac", macs[0]).Int("pw_len", lens[0])
	}
	if len(macs) > 1 {
		ev.Strs("pw_hmacs", macs).Ints("pw_lens", lens)
	}
}
