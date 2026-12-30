// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Command warden watches a host for the signals the registry expects of it
// (ADR-116, config/monitoring/expectations.yaml, pkg/expectations).
//
//	warden check [--host H]     read the registry and count what it holds
//	warden rules [--check]      write the Prometheus rules the registry gives
//	warden report               write the day's signed report (public: a day and a signature)
//	warden own-report FILE      say whether this key signed such a report, of whatever day
//	warden verify-report FILE   hold such a report against its key and the clock
//
// Each subcommand is one file and one line of the table below.
//
// Exit codes: 0 done, 1 the registry or a report does not hold or a rule file is stale, 2 usage.
package main

import (
	"flag"
	"io"
	"os"

	"unheaded/pkg/cmdline"
	"unheaded/pkg/logger"
	_ "unheaded/pkg/tls/aes256" // AES-256 first on TLS 1.3 (ADR-159)
)

// subcommand is one line of the table.
type subcommand struct {
	name, purpose string
	run           func(args []string, stdout, stderr io.Writer) int
}

var subcommands = []subcommand{
	{"run", "look at every row of this host each interval and say what is missing", runRun},
	{"check", "read the registry and count its rows by host and kind", runCheck},
	{"rules", "write the Prometheus rules of the registry, or check them", runRules},
	{"report", "write today's signed report for the job outside the house", runReport},
	{"own-report", "say whether a file is a report this key signed, of whatever day", runOwnReport},
	{"verify-report", "hold a daily report against its key and the clock", runVerifyReport},
}

func spec() cmdline.Spec {
	s := cmdline.Spec{
		Name:     "warden",
		Purpose:  "Watch this host for the signals the registry expects (ADR-116).",
		Operands: "COMMAND [OPTION]...",
		Examples: []string{"warden check", "warden check --host east", "warden rules --check"},
		Details:  "Exit codes: 0 done, 1 the registry or a report does not hold or a rule file is stale, 2 usage.",
	}
	for _, c := range subcommands {
		s.Commands = append(s.Commands, cmdline.Command{Name: c.name, Purpose: c.purpose})
	}
	return s
}

func main() {
	logger.MustStart("warden")
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	s := spec()
	if len(args) == 0 {
		return cmdline.ReportUsageError(stderr, s, "a command is needed")
	}
	switch {
	case len(args) == 1 && cmdline.IsManArg(args[0]):
		cmdline.Man(stdout, nil, s)
		return 0
	case len(args) == 1 && cmdline.IsVersionArg(args[0]):
		cmdline.PrintVersion(stdout, s)
		return 0
	case cmdline.IsHelpArg(args[0]):
		cmdline.Usage(stdout, flag.NewFlagSet(s.Name, flag.ContinueOnError), s)
		return 0
	}
	for _, c := range subcommands {
		if c.name == args[0] {
			return c.run(args[1:], stdout, stderr)
		}
	}
	return cmdline.ReportUnknownCommand(stderr, s, args[0])
}
