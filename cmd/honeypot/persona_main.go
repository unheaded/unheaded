// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	"unheaded/pkg/cmdline"
)

// personaArgs reads `-config FILE NAME`.
func personaArgs(cmd string, args []string, stdout, stderr io.Writer, extra func(*flag.FlagSet)) (Config, string, int, bool) {
	fs := flag.NewFlagSet("honeypot "+cmd, flag.ContinueOnError)
	path := fs.String("config", defaultConfig, "configuration file")
	if extra != nil {
		extra(fs)
	}
	sub := cmdline.Spec{Name: "honeypot " + cmd, Purpose: spec.Purpose, Operands: "NAME", MinArgs: 1, MaxArgs: 1}
	if code, exit := cmdline.ParseSet(fs, sub, args, stdout, stderr); exit {
		return Config{}, "", code, false
	}
	c, err := Load(*path)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "honeypot:", err)
		return Config{}, "", 2, false
	}
	return c, fs.Arg(0), 0, true
}

// runPersonaNet is `honeypot persona-net render|check|egress|up|down NAME`.
func runPersonaNet(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return cmdline.ReportUsageError(stderr, spec, "persona-net needs render, check, egress, up or down")
	}
	action := args[0]
	switch action {
	case "render", "check", "egress", "up", "down":
	default:
		return cmdline.ReportUnknownCommand(stderr, spec, "persona-net "+action)
	}
	c, name, code, ok := personaArgs("persona-net "+action, args[1:], stdout, stderr, nil)
	if !ok {
		return code
	}
	if action == "egress" {
		_, _ = io.WriteString(stdout, egressTable())
		return 0
	}
	var h hostNet
	if c.PersonaNet.Mode == netSubnet && action != "down" {
		var err error
		if h, err = discoverHostNet(c.PersonaNet.Parent); err != nil {
			_, _ = fmt.Fprintln(stderr, "honeypot:", err)
			return 1
		}
	}
	up, err := renderUp(c, name, h)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "honeypot:", err)
		return 2
	}
	down, _ := renderDown(c, name, h)
	switch action {
	case "render":
		for _, s := range up {
			_, _ = fmt.Fprintln(stdout, s)
		}
		return 0
	case "check":
		if err := c.PersonaNet.checkHost(hostPrefixes()); err != nil {
			_, _ = fmt.Fprintln(stdout, "honeypot:", err)
			return 2
		}
		if c.PersonaNet.Mode == netRouted && !forwarding() {
			_, _ = fmt.Fprintln(stdout, "honeypot: this host does not forward IPv4 (net.ipv4.ip_forward=0): the personas are reachable from it only")
		}
		_, _ = fmt.Fprintf(stdout, "persona %s: %d steps up, %d down; nothing done\n", name, len(up), len(down))
		return 0
	}
	if os.Geteuid() != 0 {
		_, _ = fmt.Fprintln(stderr, "honeypot: persona-net up and down need root")
		return 1
	}
	if action == "down" {
		_ = runSteps(down, stderr)
		return 0
	}
	if err := runSteps(up, stderr); err != nil {
		_, _ = fmt.Fprintln(stderr, "honeypot:", err, "(undoing)")
		_ = runSteps(down, stderr)
		return 1
	}
	return 0
}

func forwarding() bool {
	b, err := os.ReadFile("/proc/sys/net/ipv4/ip_forward")
	return err == nil && bytes.TrimSpace(b)[0] == '1'
}

// runPersona is `honeypot persona serve NAME`.
func runPersona(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "serve" {
		return cmdline.ReportUsageError(stderr, spec, "persona needs serve")
	}
	var metricsFile string
	c, name, code, ok := personaArgs("persona serve", args[1:], stdout, stderr, func(fs *flag.FlagSet) {
		fs.StringVar(&metricsFile, "metrics-file", "", "where to write the persona's metrics every 15 s (default /run/unheaded-hp/NAME/metrics.prom; \"-\" for none)")
	})
	if !ok {
		return code
	}
	if metricsFile == "" {
		metricsFile = filepath.Join(personaRunDir, name, "metrics.prom")
	}
	ps, err := newPersona(c, name, stderr)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "honeypot:", err)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := ps.serve(ctx, metricsFile); err != nil {
		_, _ = fmt.Fprintln(stderr, "honeypot:", err)
		return 1
	}
	return 0
}

// personaRunDir holds each persona's metrics file, for the honeypot's own
// /metrics to read (systemd RuntimeDirectory=unheaded-hp/%i, 0755).
const personaRunDir = "/run/unheaded-hp"

func personaPorts(kind string) []int {
	switch kind {
	case kindRouter:
		return []int{80, 23}
	case kindBastion:
		return []int{22}
	default:
		return []int{80}
	}
}

// serve listens on the persona's addresses until ctx ends.
func (ps *persona) serve(ctx context.Context, metricsFile string) error {
	var addrs []netip.Addr
	for _, a := range []netip.Addr{ps.addr.V4, ps.addr.V6} {
		if a.IsValid() {
			addrs = append(addrs, a)
		}
	}
	var wg sync.WaitGroup
	var closers []io.Closer
	for _, a := range addrs {
		for _, port := range personaPorts(ps.p.Kind) {
			l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", netip.AddrPortFrom(a, uint16(port)).String()) // #nosec G115 -- fixed ports
			if err != nil {
				for _, c := range closers {
					_ = c.Close()
				}
				return err
			}
			g := gated{Listener: l, ps: ps}
			closers = append(closers, l)
			wg.Add(1)
			go func() {
				defer wg.Done()
				ps.accept(g, port)
			}()
		}
	}
	ps.log.Info().Str("event", "started").Str("kind", ps.p.Kind).Str("v4", ps.addr.V4.String()).Send()
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		ps.writeMetrics(metricsFile)
		select {
		case <-ctx.Done():
			for _, c := range closers {
				_ = c.Close()
			}
			wg.Wait()
			return nil
		case <-tick.C:
		}
	}
}

func (ps *persona) accept(g gated, port int) {
	if ps.p.Kind == kindRouter && port == 80 {
		srv := &http.Server{Handler: ps.routerHTTP(), ReadHeaderTimeout: ps.lim.ReadTimeout, ReadTimeout: ps.lim.ReadTimeout,
			WriteTimeout: ps.lim.ReadTimeout, IdleTimeout: ps.lim.ReadTimeout, MaxHeaderBytes: 16 << 10,
			ErrorLog: log.New(io.Discard, "", 0)}
		_ = srv.Serve(g)
		return
	}
	serveOne := map[int]func(net.Conn){22: ps.bastion, 23: ps.telnet, 80: ps.web}[port]
	for {
		c, err := g.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		go serveOne(c)
	}
}

// writeMetrics replaces the metrics file whole; a failure is logged, never
// fatal: the decoy matters more than its count.
func (ps *persona) writeMetrics(path string) {
	if path == "-" {
		return
	}
	var b bytes.Buffer
	if err := ps.m.reg.Gather(&b); err != nil {
		return
	}
	tmp := path + ".tmp." + strconv.Itoa(os.Getpid())
	if err := os.WriteFile(tmp, b.Bytes(), 0o644); err != nil { // #nosec G306 -- counters, read by the honeypot's own account
		ps.log.Error().Err(err).Msg("metrics file")
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		ps.log.Error().Err(err).Msg("metrics file")
	}
}
