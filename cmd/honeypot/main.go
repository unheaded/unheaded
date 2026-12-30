// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// honeypot listens on ports nothing legitimate uses and says when one is
// touched (ADR-153, wiki/Tripwire.md):
//
//	honeypot serve      [-config FILE]   # listen until told to stop
//	honeypot check      [-config FILE]   # what the file means; exit 2 if it is wrong
//	honeypot render-nft [-config FILE]   # its nft table, for unheaded-nft-table@honeypot
//
// It runs as its own account with no capability, starts nothing, and opens
// no connection; its nft table drops any it would. Every connection is one
// journal line and one count. Passwords typed at the SSH decoy are kept only
// as an HMAC under a key of this host, and a length.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/rs/zerolog"

	"unheaded/pkg/cmdline"
	"unheaded/pkg/logger"
	_ "unheaded/pkg/tls/aes256" // AES-256 first on TLS 1.3 (ADR-159)
)

const defaultConfig = "/etc/unheaded/honeypot.yaml"

var spec = cmdline.Spec{
	Name:     "honeypot",
	Purpose:  "Listen on ports nothing legitimate uses, and say when one is touched.",
	Operands: "COMMAND [OPTION]...",
	Commands: []cmdline.Command{
		{Name: "serve", Purpose: "listen until told to stop (-config FILE)"},
		{Name: "check", Purpose: "say what the configuration means; exit 2 when it is wrong (-config FILE)"},
		{Name: "render-nft", Purpose: "print the nft table the configuration needs (-config FILE)"},
		{Name: "persona-net", Purpose: "render, check, egress, up or down NAME: a decoy machine's namespace, address and egress block (up and down as root)"},
		{Name: "persona", Purpose: "serve NAME: run one decoy machine, as its own account inside its namespace (ADR-154)"},
	},
	Examples: []string{"honeypot check -config deploy/honeypot/honeypot.yaml"},
	Details:  "Exit codes: 0 ok, 1 failure, 2 usage or configuration error. Every key: wiki/Tripwire.md.",
}

func main() {
	if logger.MustStart("honeypot") > logger.WarnLevel {
		// What touched a decoy is written at warn, and nothing may hide it.
		zerolog.SetGlobalLevel(zerolog.WarnLevel)
	}
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 {
		switch {
		case cmdline.IsManArg(args[0]):
			cmdline.Man(stdout, nil, spec)
			return 0
		case cmdline.IsVersionArg(args[0]):
			cmdline.PrintVersion(stdout, spec)
			return 0
		case cmdline.IsHelpArg(args[0]):
			cmdline.Usage(stdout, flag.NewFlagSet(spec.Name, flag.ContinueOnError), spec)
			return 0
		}
	}
	if len(args) == 0 {
		return cmdline.ReportUsageError(stderr, spec, "a command is needed")
	}
	cmd := args[0]
	switch cmd {
	case "persona-net":
		return runPersonaNet(args[1:], stdout, stderr)
	case "persona":
		return runPersona(args[1:], stdout, stderr)
	}
	switch cmd {
	case "serve", "check", "render-nft":
	default:
		return cmdline.ReportUnknownCommand(stderr, spec, cmd)
	}
	fs := flag.NewFlagSet("honeypot "+cmd, flag.ContinueOnError)
	path := fs.String("config", defaultConfig, "configuration file")
	if code, exit := cmdline.ParseSet(fs, cmdline.Spec{Name: "honeypot " + cmd, Purpose: spec.Purpose}, args[1:], stdout, stderr); exit {
		return code
	}
	c, err := Load(*path)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "honeypot:", err)
		return 2
	}
	switch cmd {
	case "check":
		host, err := hostPrefixes()
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "honeypot: this host's own addresses:", err)
			return 1
		}
		return check(c, stdout, host)
	case "render-nft":
		_, _ = io.WriteString(stdout, renderNft(c))
		return 0
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := serve(ctx, c, stderr); err != nil {
		_, _ = fmt.Fprintln(stderr, "honeypot:", err)
		return 1
	}
	return 0
}

func check(c Config, w io.Writer, host []netip.Prefix) int {
	at := "every address"
	if len(c.Listen) > 0 {
		at = fmt.Sprint(c.Listen)
	}
	for _, d := range c.Decoys {
		state := "on"
		if !d.on() {
			state = "off"
		}
		port := fmt.Sprint(d.Port)
		if p := c.bindPort(d.Port); p != d.Port {
			port += fmt.Sprintf(" -> %d", p)
		}
		_, _ = fmt.Fprintf(w, "%-16s %-7s %-14s %-4s %s\n", d.Name, d.Kind, port, state, at)
	}
	_, _ = fmt.Fprintf(w, "metrics %q, %d connections at once, %d per address, %v each\n", c.MetricsListen, c.Limits.MaxConns, c.Limits.MaxConnsPerSource, c.Limits.ReadTimeout)
	if len(c.Personas) == 0 {
		_, _ = fmt.Fprintln(w, "personas: none")
		return 0
	}
	if err := c.PersonaNet.checkHost(host); err != nil {
		_, _ = fmt.Fprintln(w, "honeypot:", err)
		return 2
	}
	addrs, err := c.PersonaNet.Assign(c.Personas)
	if err != nil {
		_, _ = fmt.Fprintln(w, "honeypot:", err)
		return 2
	}
	where := c.PersonaNet.Mode
	if c.PersonaNet.Parent != "" {
		where += " on " + c.PersonaNet.Parent
	}
	for _, p := range c.Personas {
		state := "on"
		if !p.on() {
			state = "off"
		}
		v6 := "-"
		if a := addrs[p.Name].V6; a.IsValid() {
			v6 = a.String()
		}
		_, _ = fmt.Fprintf(w, "persona %-16s %-7s %-15s %-24s %-4s %s, %s\n", p.Name, p.Kind, addrs[p.Name].V4, v6, state, p.Account(), where)
	}
	return 0
}

// hostPrefixes lists this host's own addresses with their networks.
func hostPrefixes() ([]netip.Prefix, error) {
	as, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	var out []netip.Prefix
	for _, a := range as {
		if p, err := netip.ParsePrefix(a.String()); err == nil {
			out = append(out, p)
		}
	}
	return out, nil
}

// serve runs the decoys and /metrics until ctx ends.
func serve(ctx context.Context, c Config, log io.Writer) error {
	s, err := newServer(c, log)
	if err != nil {
		return err
	}
	if err := s.listen(ctx); err != nil {
		return err
	}
	if err := s.watchReady(ctx); err != nil {
		s.close()
		return err
	}
	if c.MetricsListen != "" {
		l, err := (&net.ListenConfig{Control: freebind}).Listen(ctx, "tcp", c.MetricsListen)
		if err != nil {
			s.close()
			return fmt.Errorf("metrics: %w", err)
		}
		h := s.m.httpServer()
		go func() {
			if err := h.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
				s.log.Error().Str("event", "metrics").Err(err).Send()
			}
		}()
		defer func() {
			sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			_ = h.Shutdown(sctx)
		}()
	}
	s.log.Info().Str("event", "started").Int("decoys", len(s.up)).Int("listeners", len(s.listeners)).Send()
	if err := s.serve(ctx); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}
