// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

// Command cask-verify checks a Sealed Cask (ADR-010) before deployment: the
// Binding Rune (BINDING_RUNE.sha256) must carry a build-key ML-DSA seal
// (BINDING_RUNE.sig, purpose sealed-cask-v1) that verifies with a trusted
// build.pubkey, and the cask's files must be exactly the rune's. The tarball
// is read as hostile input (pkg/sealedcask): links, devices, "..", absolute
// names, oversize members and trailing bytes are refused before anything is
// written.
//
//	cask-verify verify  --cask <cask.tar.gz> --pubkey <build.pubkey> [--pubkey <old.pubkey>]
//	cask-verify extract --cask <cask.tar.gz> --pubkey <build.pubkey> --dest <new dir>
//
// --pubkey may be repeated during a rotation overlap (both keys valid for a
// quarter, runbooks/security/build-key-ceremony.yaml). It is a standalone
// binary so a deploy host can verify without the Yggdrasil tooling; casks are
// signed with `yggdrasil-evidence cask sign`.
//
// Exit codes: 0 verified, 1 refused, 2 usage or unreadable key.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"unheaded/pkg/crypto/mlsig"

	"unheaded/pkg/cmdline"
	"unheaded/pkg/gungnir"
	"unheaded/pkg/sealedcask"
	_ "unheaded/pkg/tls/aes256" // AES-256 first on TLS 1.3 (ADR-159)
)

const (
	exitOK    = 0
	exitFail  = 1
	exitUsage = 2
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

var manSpec = cmdline.Spec{
	Name:     "cask-verify",
	Purpose:  "Verify (and safely extract) a signed Sealed Cask against trusted build keys.",
	Operands: "verify|extract --cask FILE --pubkey KEY [--pubkey OLD] [--dest DIR]",
	Commands: []cmdline.Command{
		{Name: "verify --cask FILE --pubkey KEY", Purpose: "check the cask's seal; more --pubkey for keys still trusted"},
		{Name: "extract --cask FILE --pubkey KEY --dest DIR", Purpose: "verify, then extract into a new directory"},
	},
	Details: "Exit codes: 0 verified, 1 refused, 2 usage or unreadable key.",
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && cmdline.IsManArg(args[0]) {
		cmdline.Man(stdout, nil, manSpec)
		return exitOK
	}
	if len(args) < 1 {
		usage(stderr)
		return exitUsage
	}
	switch args[0] {
	case "verify":
		return cmdVerify(args[1:], false, stdout, stderr)
	case "extract":
		return cmdVerify(args[1:], true, stdout, stderr)
	case "-h", "--help", "help":
		usage(stdout)
		return exitOK
	case "--version", "-version", "-V":
		cmdline.PrintVersion(stdout, cmdline.Spec{Name: "cask-verify"})
		return exitOK
	default:
		return cmdline.ReportUsageError(stderr, cmdline.Spec{Name: "cask-verify"}, "unknown subcommand '%s'", args[0])
	}
}

func usage(w io.Writer) {
	fmt.Fprintln(w, `cask-verify: verify (and safely extract) a signed Sealed Cask.

Usage:
  cask-verify verify  --cask <cask.tar.gz> --pubkey <build.pubkey> [--pubkey <old.pubkey>]
  cask-verify extract --cask <cask.tar.gz> --pubkey <build.pubkey> --dest <new dir>

Exit codes: 0 verified, 1 refused, 2 usage or unreadable key.`)
}

// pubkeys is a repeatable --pubkey flag.
type pubkeys []string

func (p *pubkeys) String() string     { return strings.Join(*p, ",") }
func (p *pubkeys) Set(v string) error { *p = append(*p, v); return nil }

func cmdVerify(args []string, extract bool, stdout, stderr io.Writer) int {
	name := "verify"
	if extract {
		name = "extract"
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	cask := fs.String("cask", "", "the cask tarball")
	dest := fs.String("dest", "", "extract: directory to create (must not exist)")
	var keys pubkeys
	fs.Var(&keys, "pubkey", "trusted ML-DSA build public key (repeatable)")
	if err := fs.Parse(args); err != nil {
		return cmdline.HandleParseError(err, fs, cmdline.Spec{Name: "cask-verify " + name, Purpose: "Verify (or extract) a Sealed Cask against trusted build keys.", Details: "Exit codes: 0 verified, 1 refused, 2 usage or unreadable key."}, args, stdout, stderr)
	}
	if fs.NArg() != 0 || *cask == "" || len(keys) == 0 || extract != (*dest != "") {
		fmt.Fprintf(stderr, "%s: --cask and --pubkey are required", name)
		if extract {
			fmt.Fprint(stderr, ", and --dest")
		} else {
			fmt.Fprint(stderr, " (--dest only with extract)")
		}
		fmt.Fprintln(stderr, "; no positional args")
		return exitUsage
	}
	trusted := make([]*mlsig.PublicKey, 0, len(keys))
	for _, k := range keys {
		pub, err := gungnir.LoadPublicKeyFile(k)
		if err != nil {
			fmt.Fprintf(stderr, "%s: public key: %v\n", name, err)
			return exitUsage
		}
		trusted = append(trusted, pub)
	}
	var (
		res *sealedcask.Result
		err error
	)
	if extract {
		res, err = sealedcask.ExtractFile(*cask, *dest, trusted, sealedcask.DefaultLimits)
	} else {
		res, err = sealedcask.VerifyFile(*cask, trusted, sealedcask.DefaultLimits)
	}
	if err != nil {
		fmt.Fprintf(stderr, "%s: %s: REFUSED: %v\n", name, *cask, err)
		return exitFail
	}
	fmt.Fprintf(stdout, "%s: %s: VERIFIED %s, %d files, Binding Rune sha256 %s, signed by build key %s\n",
		name, *cask, res.Root, res.Files, res.RuneSha256, res.KeyID)
	if extract {
		fmt.Fprintf(stdout, "%s: extracted to %s\n", name, *dest)
	}
	return exitOK
}
