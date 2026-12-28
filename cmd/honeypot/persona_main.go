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
	"io/fs"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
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

const needRoot = "honeypot: persona-net up and down need root"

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
	if action == "down" {
		// Before anything that asks what the persona is now: it may have been
		// switched off, moved or taken out of the file since it came up.
		down, err := renderDown(c, name, h)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "honeypot:", err)
			return 2
		}
		if os.Geteuid() != 0 {
			_, _ = fmt.Fprintln(stderr, needRoot)
			return 1
		}
		_ = runSteps(down, stderr)
		return 0
	}
	if c.PersonaNet.Mode == netSubnet {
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
	if action == "render" {
		for _, s := range up {
			_, _ = fmt.Fprintln(stdout, s)
		}
		return 0
	}
	// Up too, not check alone: a pool over the host's own network would
	// route an address in use, its gateway's say, to the persona.
	host, err := hostAddrs()
	if err == nil {
		err = c.PersonaNet.checkHost(host)
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "honeypot:", err)
		return 2
	}
	if action == "check" {
		if c.PersonaNet.Mode == netRouted {
			if up := forwardingUplinks("/proc/sys/net/ipv4/conf"); len(up) == 0 {
				_, _ = fmt.Fprintln(stdout, "honeypot: no interface forwards IPv4 (net.ipv4.conf.<uplink>.forwarding): the personas are reachable from this host only")
			} else {
				_, _ = fmt.Fprintf(stdout, "IPv4 forwarded from: %s\n", strings.Join(up, " "))
			}
		}
		_, _ = fmt.Fprintf(stdout, "persona %s: %d steps up, %d down; nothing done\n", name, len(up), len(down))
		return 0
	}
	if os.Geteuid() != 0 {
		_, _ = fmt.Fprintln(stderr, needRoot)
		return 1
	}
	if err := upOrUndo(up, down, stderr); err != nil {
		_, _ = fmt.Fprintln(stderr, "honeypot:", err)
		return 1
	}
	return 0
}

// hostAddrs is hostPrefixes; tests replace it.
var hostAddrs = hostPrefixes

// upOrUndo runs up, and down when a step of it fails. The first step makes
// the namespace: when that fails there is nothing of this run to undo, and
// what is there belongs to a persona that is up already.
func upOrUndo(up, down []step, w io.Writer) error {
	if err := runSteps(up[:1], w); err != nil {
		return err
	}
	if err := runSteps(up[1:], w); err != nil {
		_ = runSteps(down, w)
		return fmt.Errorf("%w (undone)", err)
	}
	return nil
}

// forwardingUplinks lists the interfaces under dir (/proc/sys/net/ipv4/conf)
// that forward IPv4, but loopback, the personas' own veths and the
// all/default templates. Forwarding is per receiving interface: a host may
// keep net.ipv4.ip_forward at 0 and forward on its uplink only.
func forwardingUplinks(dir string) []string {
	fsys := os.DirFS(dir)
	ents, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		n := e.Name()
		if n == "all" || n == "default" || n == "lo" || (strings.HasPrefix(n, "hp") && len(n) == 11) {
			continue
		}
		if b, err := fs.ReadFile(fsys, n+"/forwarding"); err == nil && bytes.Equal(bytes.TrimSpace(b), []byte("1")) {
			out = append(out, n)
		}
	}
	return out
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

// personaMetricsEvery is how often a persona writes its metrics file.
const personaMetricsEvery = 15 * time.Second

func personaPorts(kind string) []uint16 {
	switch kind {
	case kindRouter:
		return []uint16{80, 23}
	case kindBastion:
		return []uint16{22}
	default:
		return []uint16{80}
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
			l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", netip.AddrPortFrom(a, port).String())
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
	tick := time.NewTicker(personaMetricsEvery)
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

// acceptPause is the wait after a failed accept, so a persona out of
// descriptors does not spin.
const acceptPause = 50 * time.Millisecond

func (ps *persona) accept(g gated, port uint16) {
	serveOne := map[uint16]func(net.Conn){22: ps.bastion, 23: ps.telnet, 80: ps.web}[port]
	if ps.p.Kind == kindRouter && port == 80 {
		serveOne = ps.routerWeb
	}
	for {
		c, err := g.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			// Out of descriptors, or a connection gone before it was taken.
			time.Sleep(acceptPause)
			continue
		}
		// Who knocked, before anything they do or leave undone: a scan that asks
		// for no login and no page is a touch like any other.
		ps.log.Warn().Str("event", "connection").Uint16("port", port).Str("src", c.RemoteAddr().String()).Send()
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
	if err := replaceFile(path, b.Bytes()); err != nil {
		ps.log.Error().Err(err).Msg("metrics file")
	}
}

// replaceFile writes data under a temporary name beside path and renames it
// over path (0644: counters, for the honeypot's own account to read). Both
// names are reached through an os.Root on path's directory, and the temporary
// one is made with O_EXCL once whatever held it is gone, so a link planted
// under either name is replaced, never written through. The root is opened
// for one write and closed with it, as the file was opened by its path every
// time: a run directory replaced under a running persona gets the next write.
func replaceFile(path string, data []byte) error {
	dir, name := filepath.Split(path)
	if dir == "" {
		dir = "."
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	tmp := name + ".tmp." + strconv.Itoa(os.Getpid())
	_ = root.Remove(tmp)
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	if err := errors.Join(werr, f.Close()); err != nil {
		return errors.Join(err, root.Remove(tmp))
	}
	if err := root.Rename(tmp, name); err != nil {
		return errors.Join(err, root.Remove(tmp))
	}
	return nil
}
