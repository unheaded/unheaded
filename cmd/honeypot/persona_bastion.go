// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"net"
	"time"

	"golang.org/x/crypto/ssh"
)

// The bastion persona: SSH that lets root/root in on the third try from a
// source (ADR-154 D5), into the fake shell. No exec, no subsystem, no
// forwarding, no agent, no X11: only a shell on one session channel.

const (
	bastionTries   = 3
	bastionSession = 5 * time.Minute
	bastionInput   = 64 << 10
	maxTrySources  = 1024
	maxChannels    = 10 // OpenSSH's own MaxSessions default
)

// rootTry counts a root/root try from src and says whether it is let in.
func (ps *persona) rootTry(src string) bool {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if _, ok := ps.tries[src]; !ok && len(ps.tries) >= maxTrySources {
		for k := range ps.tries { // forget one: a full table never blocks the bait
			delete(ps.tries, k)
			break
		}
	}
	ps.tries[src]++
	return ps.tries[src] >= bastionTries
}

func (ps *persona) bastion(nc net.Conn) {
	defer func() { _ = nc.Close() }()
	now := ps.now()
	if err := nc.SetDeadline(now.Add(ps.lim.ReadTimeout)); err != nil {
		return
	}
	c := &capture{Conn: nc, left: bastionInput}
	src := source(nc).String()
	esrc := escape([]byte(nc.RemoteAddr().String()), maxField)
	login := func(method string, cm ssh.ConnMetadata, pw []byte, outcome string) {
		ev := ps.log.Warn().Str("event", "login").Str("method", method).Str("src", esrc).
			Str("user", escape([]byte(cm.User()), maxField)).Str("client", escape(cm.ClientVersion(), maxField))
		if pw != nil {
			ev.Str("pw_hmac", ps.k.passwordMAC(pw)).Int("pw_len", len(pw))
		}
		ev.Str("outcome", outcome).Send()
	}
	cfg := &ssh.ServerConfig{
		ServerVersion: defaultSSHBanner,
		MaxAuthTries:  maxAttempts,
		PasswordCallback: func(cm ssh.ConnMetadata, pw []byte) (*ssh.Permissions, error) {
			ps.m.auth["password"].Inc()
			if cm.User() == "root" && string(pw) == "root" && ps.rootTry(src) {
				ps.m.taken["root-login"].Inc()
				login("password", cm, pw, "bait_taken")
				return &ssh.Permissions{}, nil
			}
			login("password", cm, pw, "refused")
			return nil, errDenied
		},
		PublicKeyCallback: func(cm ssh.ConnMetadata, _ ssh.PublicKey) (*ssh.Permissions, error) {
			ps.m.auth["publickey"].Inc()
			login("publickey", cm, nil, "refused")
			return nil, errDenied
		},
		KeyboardInteractiveCallback: func(cm ssh.ConnMetadata, _ ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
			ps.m.auth["keyboard-interactive"].Inc()
			login("keyboard-interactive", cm, nil, "refused")
			return nil, errDenied
		},
	}
	cfg.AddHostKey(ps.k.host)
	conn, chans, reqs, err := ssh.NewServerConn(c, cfg)
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()
	if err := nc.SetDeadline(ps.now().Add(bastionSession)); err != nil {
		return
	}
	go ssh.DiscardRequests(reqs) // tcpip-forward and the rest: refused
	channels := 0
	for nch := range chans {
		if nch.ChannelType() != "session" || channels >= maxChannels {
			_ = nch.Reject(ssh.Prohibited, "administratively prohibited")
			continue
		}
		ch, creqs, err := nch.Accept()
		if err != nil {
			continue
		}
		channels++
		go ps.sshSession(ch, creqs, conn, esrc)
	}
}

// sshSession answers a session channel's requests: a pty and a shell are
// granted, everything else refused. The end of the shell ends the login.
func (ps *persona) sshSession(ch ssh.Channel, reqs <-chan *ssh.Request, conn ssh.Conn, src string) {
	defer func() { _ = ch.Close() }()
	started := false
	for r := range reqs {
		switch r.Type {
		case "pty-req", "window-change", "env":
			_ = r.Reply(r.Type != "env", nil)
		case "shell":
			if started {
				_ = r.Reply(false, nil)
				continue
			}
			started = true
			_ = r.Reply(true, nil)
			go func() {
				sh := &fakeShell{host: ps.p.Name, user: "root", addr: ps.addr.V4, peers: ps.peers, start: ps.start, now: ps.now,
					onCommand: func(line string) {
						ps.log.Warn().Str("event", "command").Str("src", src).Str("line", line).Send()
					},
					onRead: func(bait string) {
						if c := ps.m.read[bait]; c != nil {
							c.Inc()
						}
						ps.log.Warn().Str("event", "bait_read").Str("src", src).Str("bait", bait).Send()
					}}
				sh.run(ch)
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
				_ = ch.Close()
				_ = conn.Close() // the shell's end is the login's end
			}()
		default: // exec, subsystem, x11-req, auth-agent-req@openssh.com, ...
			_ = r.Reply(false, nil)
		}
	}
}
