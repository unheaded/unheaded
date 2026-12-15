// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Command unheaded-crypto-facts writes a host's crypto facts as a textfile
// for huginn (ADR-160 layer A, S-CNSA-NOW Phase 8): when the certificates on
// disk end and how old the keys are, what sshd offers, when each WireGuard
// peer last shook hands and how old its pre-shared key is.
//
// It runs as root on a timer (unheaded-crypto-facts.service) because sshd -T,
// WireGuard and the key directories need privilege and huginn has none.
// It reads certificates and public keys. A file named as a private key or a
// pre-shared key is only stat'ed; a .pem that holds a key beside its
// certificate is read for the certificate and counted as a key. It writes one file and changes nothing else.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"unheaded/pkg/cmdline"
)

const (
	defaultOut = "/var/lib/unheaded/textfile/crypto_facts.prom"
	// defaultDirs are the directories the Kingdom's own tools write to. One
	// that does not exist on a host is left out.
	defaultDirs = "tls=/etc/unheaded/tls,well-tls=/etc/unheaded/well-tls,keys=/etc/unheaded/keys,alert-mailer=/etc/unheaded/alert-mailer,cuirass=/etc/unheaded/cuirass,wireguard=/etc/wireguard"
)

type options struct {
	classes []class
	ifaces  []string
	// autoIfaces asks WireGuard which interfaces there are.
	autoIfaces bool
	wgDir      string
	sshd       bool
}

func main() {
	out := flag.String("out", defaultOut, "textfile to write, replaced atomically; - for standard output")
	dirs := flag.String("dirs", defaultDirs, "`LIST` of name=directory, comma-separated: where certificates and keys are")
	ifaces := flag.String("interface", "auto", "WireGuard `INTERFACES`, comma-separated; auto for the ones this host has, empty for none")
	wgDir := flag.String("wireguard-dir", "/etc/wireguard", "`DIR` holding <interface>.psk")
	sshd := flag.Bool("sshd", true, "report what sshd offers (sshd -T)")
	list := flag.Bool("list", false, "print each certificate and key file with its end or age instead, for a person")
	cmdline.Parse(cmdline.Spec{
		Name:    "unheaded-crypto-facts",
		Purpose: "Write this host's crypto facts (certificates, key ages, sshd, WireGuard) for huginn's textfile directory.",
		Examples: []string{
			"unheaded-crypto-facts",
			"unheaded-crypto-facts --list",
			"unheaded-crypto-facts --out - --dirs tls=/etc/unheaded/tls",
		},
		Details: "Needs root. Files named as private keys are never opened. The series are in wiki/Crypto-Policy.md.\nExit codes: 0 written (a source that failed is in the file as a collect error); 1 nothing written; 2 usage.",
	})
	classes, err := parseClasses(*dirs)
	if err != nil {
		cmdline.Fail(cmdline.Spec{Name: "unheaded-crypto-facts"}, "%v", err)
	}
	o := options{classes: classes, wgDir: *wgDir, sshd: *sshd, autoIfaces: *ifaces == "auto"}
	for _, i := range strings.Split(*ifaces, ",") {
		if i = strings.TrimSpace(i); i == "" || o.autoIfaces {
			continue
		}
		if !ifaceRE.MatchString(i) {
			cmdline.Fail(cmdline.Spec{Name: "unheaded-crypto-facts"}, "%q is not an interface name", i)
		}
		o.ifaces = append(o.ifaces, i)
	}
	if *list {
		listFiles(os.Stdout, o, time.Now())
		return
	}
	text := collect(o, run, time.Now())
	if *out == "-" {
		_, _ = io.WriteString(os.Stdout, text)
		return
	}
	if err := writeAtomic(*out, text); err != nil {
		fmt.Fprintf(os.Stderr, "unheaded-crypto-facts: %v\n", err)
		os.Exit(1)
	}
}

// writeAtomic replaces path through a file beside it, so huginn never reads
// half a file.
func writeAtomic(path, text string) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".crypto-facts-*")
	if err != nil {
		return err
	}
	_, err = f.WriteString(text)
	// 0644: huginn runs as its own user. The file holds dates and names.
	err = errors.Join(err, f.Chmod(0o644), f.Sync(), f.Close())
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

// listFiles is --list: the one place file names are shown, to the person at
// the terminal and never to the metrics.
func listFiles(w io.Writer, o options, now time.Time) {
	for _, c := range o.classes {
		f := scanClass(c)
		if !f.readable {
			fmt.Fprintf(w, "%-12s %s: not there, or not readable\n", c.name, c.dir)
			continue
		}
		for _, x := range f.certs {
			fmt.Fprintf(w, "%-12s cert %-4s %-10s ends %s (%d days)  %s\n", c.name, x.kind, x.alg, x.notAfter.UTC().Format(time.DateOnly), days(x.notAfter.Sub(now)), x.path)
		}
		for _, x := range f.keys {
			mode := ""
			if x.exposed {
				mode = "  EXPOSED"
			}
			fmt.Fprintf(w, "%-12s key  %-17s %d days old  %s%s\n", c.name, x.kind, days(now.Sub(x.written)), x.path, mode)
		}
	}
}

func days(d time.Duration) int { return int(d / (24 * time.Hour)) }
