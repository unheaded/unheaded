// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// unheaded-watch says which traffic a host has, and which it should not have
// (ADR-153, wiki/Tripwire.md):
//
//	unheaded-watch check  [-config FILE]                   # what the file means; exit 2 if it is wrong
//	unheaded-watch render [-config FILE] [-honeypot FILE]  # its nft table, for unheaded-nft-table@watch
//	unheaded-watch sample [-config FILE]                   # counters to the textfile, until told to stop
//	unheaded-watch open   [-config FILE] WINDOW [DURATION] # allow a window's flows for a while
//	unheaded-watch close  [-config FILE] WINDOW
//	unheaded-watch status [-config FILE]
//
// The table counts and logs the first packet of each flow by class. It never
// drops, rejects or accepts one.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"unheaded/pkg/cmdline"
)

const defaultConfig = "/etc/unheaded/watch.yaml"

var spec = cmdline.Spec{
	Name:     "unheaded-watch",
	Purpose:  "Say which traffic a host has, and which it should not have.",
	Operands: "COMMAND [OPTION]...",
	Commands: []cmdline.Command{
		{Name: "check", Purpose: "say what the configuration means; exit 2 when it is wrong (-config FILE)"},
		{Name: "render", Purpose: "print the nft table the configuration needs (-config FILE, -honeypot FILE)"},
		{Name: "sample", Purpose: "write the counters to the textfile until told to stop (-config FILE)"},
		{Name: "open", Purpose: "open a window for a while (-config FILE WINDOW [DURATION])"},
		{Name: "close", Purpose: "close a window now (-config FILE WINDOW)"},
		{Name: "status", Purpose: "list the windows and the time each has left (-config FILE)"},
	},
	Examples: []string{"unheaded-watch open apt 30m"},
	Details:  "Exit codes: 0 ok, 1 failure, 2 usage or configuration error. open, close, status and sample need CAP_NET_ADMIN. Every key: wiki/Tripwire.md.",
}

// operands per command: fewest, most.
var operands = map[string][2]int{"check": {0, 0}, "render": {0, 0}, "sample": {0, 0}, "status": {0, 0}, "open": {1, 2}, "close": {1, 1}}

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
	n, ok := operands[cmd]
	if !ok {
		return cmdline.ReportUnknownCommand(stderr, spec, cmd)
	}
	fs := flag.NewFlagSet("unheaded-watch "+cmd, flag.ContinueOnError)
	path := fs.String("config", defaultConfig, "configuration file")
	honeypot := new(string)
	if cmd == "render" {
		honeypot = fs.String("honeypot", "", "the honeypot's configuration, to know its decoys; empty: no decoys")
	}
	sub := cmdline.Spec{Name: "unheaded-watch " + cmd, Purpose: spec.Purpose, MinArgs: n[0], MaxArgs: n[1]}
	if n[1] > 0 {
		sub.Operands = "WINDOW"
	}
	if n[1] > 1 {
		sub.Operands += " [DURATION]"
	}
	if code, exit := cmdline.ParseSet(fs, sub, args[1:], stdout, stderr); exit {
		return code
	}
	c, err := Load(*path)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "unheaded-watch:", err)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	fail := func(err error) int {
		_, _ = fmt.Fprintln(stderr, "unheaded-watch:", err)
		if errors.Is(err, errNoWindow) {
			return 2
		}
		return 1
	}
	switch cmd {
	case "check":
		return check(c, stdout)
	case "render":
		var decoys []int
		if *honeypot != "" {
			if decoys, err = loadDecoys(*honeypot); err != nil {
				_, _ = fmt.Fprintln(stderr, "unheaded-watch:", err)
				return 2
			}
		}
		_, _ = io.WriteString(stdout, render(c, decoys))
	case "sample":
		if err := sample(ctx, c, realNft, stderr); err != nil {
			return fail(err)
		}
	case "open":
		var d time.Duration
		if fs.NArg() == 2 {
			if d, err = time.ParseDuration(fs.Arg(1)); err != nil || d < time.Second {
				return cmdline.ReportUsageError(stderr, spec, "%q is not a duration of a second or more", fs.Arg(1))
			}
		}
		d, err := openWindow(ctx, c, realNft, fs.Arg(0), d)
		if err != nil {
			return fail(err)
		}
		_, _ = fmt.Fprintf(stdout, "%s is open for %v\n", fs.Arg(0), d)
	case "close":
		if err := closeWindow(ctx, c, realNft, fs.Arg(0)); err != nil {
			return fail(err)
		}
	case "status":
		s, err := readTable(ctx, realNft)
		if err != nil {
			return fail(err)
		}
		for _, w := range c.Windows {
			left := "shut"
			if d := s.left[w.Name]; d > 0 {
				left = "open, " + d.String() + " left"
			}
			_, _ = fmt.Fprintf(stdout, "%-24s %s\n", w.Name, left)
		}
	}
	return 0
}

func check(c Config, w io.Writer) int {
	ifs := "every interface but loopback"
	if len(c.Interfaces) > 0 {
		ifs = fmt.Sprint(c.Interfaces)
	}
	_, _ = fmt.Fprintf(w, "mode %s on %s: %d peers, %d profiles, %d windows\n", c.Mode, ifs, len(c.Peers), len(c.Profiles), len(c.Windows))
	for _, p := range c.Peers {
		_, _ = fmt.Fprintf(w, "peer    %-16s %s, may start %d kinds of flow\n", p.Name, p.Address, len(p.In))
	}
	missing := func(kind, name string, as []string) {
		for _, a := range as {
			if !hasAccount(a) {
				_, _ = fmt.Fprintf(w, "warning: %s %s: account %s is not on this host; a rule naming only missing accounts is left out\n", kind, name, a)
			}
		}
	}
	for _, p := range c.Profiles {
		var as []string
		for _, f := range p.Out {
			as = append(as, f.Accounts...)
		}
		_, _ = fmt.Fprintf(w, "profile %-16s %d outbound%s\n", p.Name, len(p.Out), byAccount(as))
		missing("profile", p.Name, as)
	}
	for _, x := range c.Windows {
		_, _ = fmt.Fprintf(w, "window  %-16s %v, %v at most, opened by %v%s\n", x.Name, x.Default, x.Max, x.OpenOn, byAccount(x.Accounts))
		missing("window", x.Name, x.Accounts)
	}
	_, _ = fmt.Fprintf(w, "log allowed flows: %v\n", c.LogAllowed)
	return 0
}

func byAccount(as []string) string {
	if len(as) == 0 {
		return ""
	}
	return fmt.Sprintf(", only %v", as)
}
