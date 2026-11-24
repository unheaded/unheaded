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
	"os"
	"os/signal"
	"syscall"
	"time"

	"unheaded/pkg/cmdline"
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
	},
	Examples: []string{"honeypot check -config deploy/honeypot/honeypot.yaml"},
	Details:  "Exit codes: 0 ok, 1 failure, 2 usage or configuration error. Every key: wiki/Tripwire.md.",
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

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
		return check(c, stdout)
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

func check(c Config, w io.Writer) int {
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
	return 0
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
