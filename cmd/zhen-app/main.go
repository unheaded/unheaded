// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// zhen-app is the Zhen web UI's app: the pages and the API behind
// cmd/zhen-ui-front, on one Unix socket (ADR-138). It binds no TCP port,
// holds no TLS code and logs nobody in: the front does all three.
//
// Every route is closed until internal/gate's table opens it. Everything a
// person changes leaves the app as a call into zhen-agentd in that person's
// name; the app holds no key of its own.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	stdlog "log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/rs/zerolog"

	"unheaded/cmd/zhen-app/internal/gate"
	"unheaded/cmd/zhen-app/internal/listen"
	"unheaded/cmd/zhen-app/internal/web"
	"unheaded/cmd/zhen-app/internal/well"
	"unheaded/pkg/cmdline"
)

const (
	serviceName = "zhen-app"

	readHeaderTimeout = 5 * time.Second
	readTimeout       = 60 * time.Second
	// idleTimeout is longer than the front keeps an idle connection (30 s),
	// so the front closes first and never sends on one the app is closing.
	idleTimeout = 90 * time.Second
	// writeSlack is what a response may take past the longest call it waits
	// for.
	writeSlack = 30 * time.Second
	// maxHeaderBytes is over the front's own cap (32 KiB): the front adds
	// the person's token to what a browser sent.
	maxHeaderBytes = 64 << 10
	shutdownGrace  = 10 * time.Second
	// errorLogBurst is how many of net/http's own complaints are logged a
	// minute.
	errorLogBurst = 10
)

var spec = cmdline.Spec{
	Name:     serviceName,
	Purpose:  "Serve the Zhen web UI's pages and API on a Unix socket, behind zhen-ui-front (ADR-138).",
	Examples: []string{"zhen-app --socket /run/unheaded-zhen-ui/app.sock"},
	Details: "Every other setting is read from the environment once, at start; a bad one stops the program and names\n" +
		"its key (wiki/Zhen-AI.md). The app binds no TCP port: ZHEN_BIND_ADDR is retired, and so are\n" +
		"ZHEN_PROXY_VIA_AGENTD, ZHEN_AGENTD_API_KEY and ZHEN_AGENTD_NO_AUTH. Set, each stops the program.\n" +
		"The socket's directory must exist and be writable by its owner only. In a setgid directory the\n" +
		"directory's group may connect, and that group's account is taken as the front.",
}

// parseFlags returns the socket the command line names, or "" when it names
// none and the environment decides.
func parseFlags(args []string, stdout, stderr io.Writer) (string, error) {
	fs := flag.NewFlagSet(serviceName, flag.ContinueOnError)
	socket := fs.String("socket", listen.DefaultSocket, "the Unix socket to serve on; without it "+listen.SocketEnv+" names the socket")
	if err := cmdline.ParseFlags(fs, spec, args, stdout, stderr); err != nil {
		return "", err
	}
	given := false
	fs.Visit(func(f *flag.Flag) { given = given || f.Name == "socket" })
	if !given {
		return "", nil
	}
	if err := listen.CheckPath(*socket); err != nil {
		return "", fmt.Errorf("--socket: %w", err)
	}
	return *socket, nil
}

// newHandler is the whole app but for what the listener adds: every route
// that is built, behind the gate. db is the Well; identify is who a request is
// from; nil, and everyone is a stranger.
func newHandler(cfg config, db *well.Store, identify func(*http.Request) gate.Person) (http.Handler, error) {
	chat, err := web.Page(web.ChatPage)
	if err != nil {
		return nil, err
	}
	source, err := web.Page(web.SourcePage)
	if err != nil {
		return nil, err
	}
	static, err := web.Static()
	if err != nil {
		return nil, err
	}
	return gate.New(gate.Config{
		AllowedHosts: cfg.AllowedHosts,
		Identify:     identify,
		Handlers: map[string]http.Handler{
			"GET /":            chat,
			"GET /view/source": source,
			"GET /static/":     static,
			// The retrieval is not built yet, and /health says so.
			"GET /health": gate.Health(func() gate.HealthState { return gate.HealthState{WellConnected: db.Connected()} }),

			"GET /api/v1/conversations":        http.HandlerFunc(db.Conversations),
			"GET /api/v1/conversations/search": http.HandlerFunc(db.SearchConversations),
			"GET /api/v1/audit/recent":         http.HandlerFunc(db.RecentActions),
			"GET /api/v1/runbooks/recent":      http.HandlerFunc(db.RecentRuns),
			"GET /api/v1/kanban/summary":       http.HandlerFunc(db.BoardSummary),
			"POST /api/v1/remember":            db.Remember(cfg.MaxBodyBytes),
			"POST /api/v1/forget":              db.Forget(cfg.MaxBodyBytes),
		},
	})
}

func newServer(cfg config, h http.Handler, log zerolog.Logger) *http.Server {
	h1 := new(http.Protocols)
	h1.SetHTTP1(true)
	return &http.Server{
		Handler:           h,
		Protocols:         h1,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      cfg.longestCall() + writeSlack,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		// "OPTIONS *" goes to the gate like everything else.
		DisableGeneralOptionsHandler: true,
		ErrorLog:                     stdlog.New(log.Sample(&zerolog.BurstSampler{Burst: errorLogBurst, Period: time.Minute}), "", 0),
	}
}

func run(ctx context.Context, cfg config, log zerolog.Logger) error {
	db, err := well.Open(well.Config(cfg.Well), log)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	h, err := newHandler(cfg, db, nil)
	if err != nil {
		return err
	}
	ln, err := listen.Bind(cfg.Socket)
	if err != nil {
		return err
	}
	defer func() { _ = ln.Close() }() // and with it the socket's file
	srv := newServer(cfg, h, log)
	log.Info().Str("version", spec.VersionString()).Str("socket", cfg.Socket).Strs("allowed_hosts", cfg.AllowedHosts).
		Str("vor", origin(cfg.VorURL)).Str("inference", origin(cfg.InferenceURL)).Str("agentd", origin(cfg.AgentdURL)).
		Str("well", cfg.Well.Host).Bool("well_password_set", cfg.Well.Password != "").Bool("well_connected", db.Connected()).
		Str("project_root", cfg.ProjectRoot).Int("trust_level", cfg.TrustLevel).
		Msg("serving on the Unix socket; TLS, the TCP port and the login are zhen-ui-front's")
	failed := make(chan error, 1)
	go func() { failed <- ln.Serve(srv) }()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	stop, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if err := srv.Shutdown(stop); err != nil {
		_ = srv.Close()
	}
	return nil
}

func main() {
	socket, err := parseFlags(os.Args[1:], os.Stdout, os.Stderr)
	var exit *cmdline.ExitError
	if errors.As(err, &exit) {
		os.Exit(exit.Code)
	}
	if err != nil {
		os.Exit(cmdline.ReportUsageError(os.Stderr, spec, "%v", err))
	}
	log := zerolog.New(os.Stderr).With().Timestamp().Str("service", serviceName).Logger()
	cfg, err := loadConfig(socket, os.LookupEnv)
	if err != nil {
		log.Error().Err(err).Msg("bad setting; not started")
		os.Exit(1)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, cfg, log); err != nil {
		log.Error().Err(err).Msg("stopped")
		cancel()
		os.Exit(1)
	}
}
