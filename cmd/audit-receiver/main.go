// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// audit-receiver takes the audit stream of another host and keeps it (ADR-167).
// Over the network it does one thing, append; everything else it does is for a
// person at its own keyboard. It runs on a plain Debian machine with nothing
// else of this project: deploy/audit-receiver/README.md.
//
//	audit-receiver run --config /etc/audit-receiver/receiver.json
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"unheaded/pkg/auditstream"
	"unheaded/pkg/auditstream/disk"
	"unheaded/pkg/auditstream/receive"
	"unheaded/pkg/cmdline"
)

const (
	defaultConfig = "/etc/audit-receiver/receiver.json"
	// maxHeads is some four million lines of the other receiver.
	maxHeads = 1 << 30
)

var spec = cmdline.Spec{
	Name:     "audit-receiver",
	Purpose:  "Keep the audit stream of another host, and mail when it stops or breaks (ADR-167).",
	Operands: "COMMAND [OPTION]...",
	Commands: []cmdline.Command{
		{Name: "run", Purpose: "take the stream (--config)"},
		{Name: "keygen", Purpose: "make this end's key and certificate (--dir, --name)"},
		{Name: "fingerprint", Purpose: "print a certificate's SHA-384, to compare by eye (--cert)"},
		{Name: "test-mail", Purpose: "send one mail with the settings of run (--config)"},
		{Name: "looked", Purpose: "say that somebody has looked into the gaps and breaks that are mailed every day (--config)"},
		{Name: "verify", Purpose: "read every line again and say what is wrong (--data, --heads); exit 1 for a break"},
		{Name: "heads", Purpose: "print what this receiver was told of the other one's stream, for verify --heads there (--data); exit 1 if its own is not whole"},
	},
	Examples: []string{
		"audit-receiver run --config " + defaultConfig,
		"audit-receiver heads --data /var/lib/audit-receiver/data > heads.jsonl",
		"audit-receiver verify --data /var/lib/audit-receiver/data --heads heads.jsonl",
	},
	Details: "Only run opens a port, and only to append. Exit codes: 0 ok, 1 a break was found, 2 usage or error.",
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	switch {
	case len(args) == 0:
		return cmdline.ReportUsageError(stderr, spec, "a command is missing")
	case cmdline.IsHelpArg(args[0]):
		cmdline.Usage(stdout, flag.NewFlagSet(spec.Name, flag.ContinueOnError), spec)
		return 0
	case cmdline.IsVersionArg(args[0]):
		cmdline.PrintVersion(stdout, spec)
		return 0
	case cmdline.IsManArg(args[0]):
		cmdline.Man(stdout, nil, spec)
		return 0
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	parse := func() (int, bool) {
		return cmdline.ParseSet(fs, cmdline.Spec{Name: spec.Name + " " + args[0], Purpose: purpose(args[0])}, args[1:], stdout, stderr)
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "audit-receiver: %v\n", err)
		return 2
	}
	switch args[0] {
	case "run":
		config := fs.String("config", defaultConfig, "`FILE` with the settings")
		if code, done := parse(); done {
			return code
		}
		if err := serve(*config, stderr); err != nil {
			return fail(err)
		}
		return 0
	case "keygen":
		dir := fs.String("dir", "", "`DIR` to write "+auditstream.KeyFile+" and "+auditstream.CertFile+" to; nothing is overwritten")
		name := fs.String("name", "audit-receiver", "the name in the certificate, for people")
		if code, done := parse(); done {
			return code
		}
		if *dir == "" {
			return cmdline.ReportUsageError(stderr, spec, "keygen wants --dir")
		}
		c, err := auditstream.WriteKey(*dir, *name)
		if err != nil {
			return fail(err)
		}
		fmt.Fprintln(stdout, c.Fingerprint())
		return 0
	case "fingerprint":
		cert := fs.String("cert", "", "`FILE` with the certificate")
		if code, done := parse(); done {
			return code
		}
		c, err := auditstream.ReadCert(*cert)
		if err != nil {
			return fail(err)
		}
		fmt.Fprintln(stdout, c.Fingerprint())
		return 0
	case "test-mail":
		config := fs.String("config", defaultConfig, "`FILE` with the settings")
		if code, done := parse(); done {
			return code
		}
		c, err := receive.ReadConfig(*config)
		if err != nil {
			return fail(err)
		}
		if c.Mail == nil {
			return fail(errors.New("the settings have no mail"))
		}
		if err := c.Mail.Send(receive.Message{Subject: "audit stream, " + c.Name + ": " + receive.KindTest, Body: "This is a test. The receiver can mail.\n"}); err != nil {
			return fail(err)
		}
		fmt.Fprintln(stdout, "the relay took it")
		return 0
	case "looked":
		config := fs.String("config", defaultConfig, "`FILE` with the settings")
		if code, done := parse(); done {
			return code
		}
		c, err := receive.ReadConfig(*config)
		if err != nil {
			return fail(err)
		}
		state, err := disk.Dir(c.StateDir)
		if err != nil {
			return fail(err)
		}
		if err := receive.Looked(state, time.Now()); err != nil {
			return fail(err)
		}
		fmt.Fprintln(stdout, "the receiver reads it within a minute; what comes after this is mailed again")
		return 0
	case "verify":
		data := fs.String("data", "", "`DIR` with the streams (data_dir)")
		heads := fs.String("heads", "", "`FILE` the heads command wrote on the other receiver")
		if code, done := parse(); done {
			return code
		}
		whole, err := verify(*data, *heads, stdout)
		if err != nil {
			return fail(err)
		}
		if !whole {
			return 1
		}
		return 0
	case "heads":
		data := fs.String("data", "", "`DIR` with the streams (data_dir)")
		if code, done := parse(); done {
			return code
		}
		whole, err := heads(*data, stdout, stderr)
		if err != nil {
			return fail(err)
		}
		if !whole {
			return 1
		}
		return 0
	}
	return cmdline.ReportUnknownCommand(stderr, spec, args[0])
}

func purpose(cmd string) string {
	for _, c := range spec.Commands {
		if c.Name == cmd {
			return c.Purpose
		}
	}
	return ""
}

func serve(config string, stderr io.Writer) error {
	c, err := receive.ReadConfig(config)
	if err != nil {
		return err
	}
	opt, err := c.Options()
	if err != nil {
		return err
	}
	opt.Log = func(s string) { fmt.Fprintf(stderr, "%s\n", s) }
	if opt.Send == nil {
		opt.Log("no mail is set up: alarms are only in the files and in this log")
	}
	s, err := receive.New(opt)
	if err != nil {
		return err
	}
	l, err := net.Listen("tcp", c.Listen)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	opt.Log("listening on " + l.Addr().String())
	return s.Serve(ctx, l)
}

func streams(dir string) (disk.FS, []string, error) {
	if dir == "" {
		return nil, nil, errors.New("--data is missing")
	}
	data, err := disk.Dir(dir)
	if err != nil {
		return nil, nil, err
	}
	names, err := receive.Streams(data)
	if err == nil && len(names) == 0 {
		err = fmt.Errorf("no stream in %s", dir)
	}
	return data, names, err
}

func verify(dir, headsFile string, stdout io.Writer) (whole bool, err error) {
	data, names, err := streams(dir)
	if err != nil {
		return false, err
	}
	var told []auditstream.Named
	if headsFile != "" {
		b, err := disk.ReadPath(headsFile, maxHeads)
		if err != nil {
			return false, err
		}
		if told, err = receive.ReadTold(bytes.NewReader(b)); err != nil {
			return false, fmt.Errorf("%s: %w", headsFile, err)
		}
	}
	whole = true
	matched := 0
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	for _, n := range names {
		r, err := receive.Verify(data, n, told)
		if err != nil {
			return false, err
		}
		whole = whole && len(r.Breaks) == 0
		matched += r.Matched
		if err := enc.Encode(r); err != nil {
			return false, err
		}
	}
	if headsFile != "" && matched == 0 && whole {
		return false, errors.New("nothing in the heads file is about a stream that is here")
	}
	return whole, nil
}

func heads(dir string, stdout, stderr io.Writer) (whole bool, err error) {
	data, names, err := streams(dir)
	if err != nil {
		return false, err
	}
	enc := json.NewEncoder(stdout)
	n := 0
	whole = true
	for _, name := range names {
		damaged, err := receive.Told(data, name, func(h auditstream.Named) error { n++; return enc.Encode(h) })
		if err != nil {
			return false, err
		}
		// What this receiver was told is worth as much as its own chain.
		r, err := receive.Verify(data, name, nil)
		if err != nil {
			return false, err
		}
		if damaged > 0 || len(r.Breaks) > 0 {
			whole = false
			fmt.Fprintf(stderr, "audit-receiver: %s is not whole here: %d lines are none, %d breaks (audit-receiver verify)\n", name, damaged, len(r.Breaks))
		}
	}
	if n == 0 {
		return false, errors.New("no stream here names another one")
	}
	return whole, enc.Encode(receive.End{End: true, Lines: n})
}
