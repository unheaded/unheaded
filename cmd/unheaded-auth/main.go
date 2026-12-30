// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

// unheaded-auth is the built-in OIDC-shaped issuer (ADR-103 §3, S-IRON-GATE
// Phase 4): password login (argon2id), EdDSA access tokens (15 minutes) with
// a "roles" claim, JWKS and discovery. Services verify its tokens through
// auth.JWKSVerifier (AUTH_OIDC_ISSUER_URL = -issuer-url); any other OIDC
// provider with EdDSA keys plugs in the same way.
//
//	unheaded-auth [-listen :19020] -issuer-url https://host:19020 \
//	    [-key-file /etc/unheaded/keys/unheaded-auth.key] \
//	    [-users-file /etc/unheaded/auth/users.json] [-audiences unheaded,...] [-dev-plaintext]
//	unheaded-auth user add <name> --roles viewer,operator [--password-stdin]
//	unheaded-auth user passwd <name> [--password-stdin]
//	unheaded-auth user list
//	unheaded-auth user del <name>
//
// TLS comes from pkg/tls (UNHEADED_TLS_*), hybrid ML-KEM only (ADR-105).
// Without it, only /health, /ready and /metrics answer, unless
// -dev-plaintext. The users file is read again when it changes on disk
// (usersync.go); SIGHUP reads it at once.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"unheaded/pkg/auth"
	"unheaded/pkg/cmdline"
	"unheaded/pkg/logger"
	"unheaded/pkg/ports"
	utls "unheaded/pkg/tls"
	"unheaded/pkg/webauthn"
)

const (
	defaultKeyFile   = "/etc/unheaded/keys/unheaded-auth.key"
	defaultUsersFile = "/etc/unheaded/auth/users.json"
)

// envOr is the environment variable k, or def when it is unset or empty.
func envOr(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func main() {
	logger.MustStart(serviceName)
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 1 && cmdline.IsVersionArg(args[0]) {
		cmdline.PrintVersion(stdout, cmdline.Spec{Name: "unheaded-auth"})
		return 0
	}
	if len(args) > 0 && args[0] == "user" {
		return runUser(args[1:], stdin, stdout, stderr)
	}
	if len(args) > 0 && args[0] == "fed" {
		return runFed(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "scim" {
		return runSCIM(args[1:], stdout, stderr)
	}
	return runServer(args, stderr)
}

func runServer(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("unheaded-auth", flag.ContinueOnError)
	listen := fs.String("listen", fmt.Sprintf(":%d", ports.Auth), "listen address")
	issuerURL := fs.String("issuer-url", "", "external issuer URL: the tokens' iss and the discovery base (required)")
	keyFile := fs.String("key-file", defaultKeyFile, "issuer Ed25519 key (unheaded-keygen unheaded-auth), 0400")
	usersFile := fs.String("users-file", defaultUsersFile, "users file (unheaded-auth user add), 0600")
	audiences := fs.String("audiences", defaultAudience, "comma-separated audiences a login may ask for; the first is the default")
	devPlaintext := fs.Bool("dev-plaintext", false, "serve login, JWKS and discovery over plain HTTP (development only)")
	authSpec := cmdline.Spec{
		Name:     "unheaded-auth",
		Purpose:  "Serve the Kingdom's login, JWKS and OIDC discovery endpoints; `unheaded-auth user` manages the users file.",
		Commands: []cmdline.Command{{Name: "user add|passwd|list|del|key|mfa|fix-owner", Purpose: "manage users and their security keys (see unheaded-auth user --help)"}},
	}
	if code, exit := cmdline.ParseSet(fs, authSpec, args, os.Stdout, stderr); exit {
		return code
	}

	log.Logger = zerolog.New(stderr).With().Timestamp().Str("service", serviceName).Logger()
	lockFile := os.Getenv("AUTH_LOCKOUT_FILE")
	if lockFile == "" {
		lockFile = DefaultLockoutFile
	}
	limits, err := loadLockoutLimits(lockFile)
	if err != nil {
		log.Error().Err(err).Msg("refusing to start: login lockout")
		return 1
	}
	if limits.PerPair < defaultFailuresPerPair || limits.PerSource < defaultFailuresPerSource {
		// The login fronts' budgets are sized to the defaults: under them, one
		// client spending every front's budget can lock others out again.
		log.Warn().Int("pair_failures", limits.PerPair).Int("source_failures", limits.PerSource).
			Msg("login lockout under the defaults the login fronts' budgets are sized to (wiki/Service-Auth.md, Login budgets)")
	}
	log.Info().Int("pair_failures", limits.PerPair).Int("source_failures", limits.PerSource).
		Dur("window", limits.Window).Str("file", lockFile).Msg("login lockout")
	minKeys := 0
	if v := os.Getenv("AUTH_MFA_MIN_KEYS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			log.Error().Str("AUTH_MFA_MIN_KEYS", v).Msg("refusing to start: not a number")
			return 1
		}
		minKeys = n
	}
	fedCfg, closeFed, err := federationFromEnv()
	if err != nil {
		log.Error().Err(err).Msg("refusing to start")
		return 1
	}
	defer closeFed()
	gate, err := auth.ProgramReadsConfig(serviceName)
	if err != nil {
		log.Error().Err(err).Msg("refusing to start")
		return 1
	}
	iss, err := newIssuer(issuerConfig{
		IssuerURL:     *issuerURL,
		KeyFile:       *keyFile,
		UsersFile:     *usersFile,
		DevPlaintext:  *devPlaintext,
		Audiences:     splitList(*audiences),
		Lockout:       limits,
		MFARoles:      splitList(os.Getenv("AUTH_MFA_ROLES")),
		MFAMinKeys:    minKeys,
		RP:            webauthn.RelyingParty{ID: os.Getenv("AUTH_WEBAUTHN_RP_ID"), Origins: splitList(os.Getenv("AUTH_WEBAUTHN_ORIGINS"))},
		StateDir:      os.Getenv("AUTH_STATE_DIR"),
		MFAVerifiers:  splitList(os.Getenv("AUTH_MFA_VERIFIERS")),
		TrustDir:      os.Getenv("AUTH_TRUST_DIR"),
		ClientsFile:   envOr("AUTH_CLIENTS_FILE", defaultClientsFile),
		ProvidersFile: fedCfg.ProvidersFile,
		Identity:      fedCfg.Identity,
		FedStateTTL:   fedCfg.FedStateTTL,
		Revoker:       fedCfg.Revoker,
		Proxies:       gate.Proxies,
		Gate:          gate,
	})
	if err != nil {
		log.Error().Err(err).Msg("refusing to start")
		return 1
	}

	// The listener's profile is pkg/tls's (Browser unless
	// UNHEADED_TLS_PROFILE=strict): browsers reach the login page, and the
	// fronts, which are Strict clients, get an ML-KEM-1024 group from it. For
	// the browsers it asks for a client certificate and requires none.
	srv, tlsOn, err := utls.MaybeWrapFront(*listen, iss.Handler())
	if err != nil {
		log.Error().Err(err).Msg("TLS configuration")
		return 1
	}
	if !tlsOn && !*devPlaintext {
		log.Warn().Msg("no TLS (UNHEADED_TLS_ENABLED unset) and no -dev-plaintext: only /health, /ready and /metrics will answer")
	}
	srv.ReadHeaderTimeout = 5 * time.Second
	srv.ReadTimeout = 10 * time.Second
	srv.WriteTimeout = 15 * time.Second
	srv.IdleTimeout = 60 * time.Second
	srv.MaxHeaderBytes = 16 << 10

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	iss.watchProviders(ctx)
	iss.watchPublic(ctx, true)
	iss.watchUsers(ctx, usersPollInterval)
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-hup:
				if err := iss.ReloadUsers(); err != nil {
					log.Error().Err(err).Msg("users file reload failed; keeping the users already loaded")
				} else {
					log.Info().Msg("users file reloaded")
				}
			}
		}
	}()

	errc := make(chan error, 1)
	go func() {
		log.Info().Str("listen", *listen).Bool("tls", tlsOn).Str("issuer", iss.cfg.IssuerURL).Str("kid", iss.kid).Msg("issuer listening")
		errc <- utls.ListenAndServe(srv) // TLS through pkg/tls's listener when srv has a TLSConfig
	}()
	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Error().Err(err).Msg("server")
			return 1
		}
	case <-ctx.Done():
	}
	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutCtx)
	return 0
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
