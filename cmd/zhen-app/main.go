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
	"io/fs"
	stdlog "log"
	"maps"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/rs/zerolog"

	"unheaded/cmd/zhen-app/internal/agentd"
	"unheaded/cmd/zhen-app/internal/chat"
	"unheaded/cmd/zhen-app/internal/front"
	"unheaded/cmd/zhen-app/internal/gate"
	"unheaded/cmd/zhen-app/internal/highlight"
	"unheaded/cmd/zhen-app/internal/listen"
	"unheaded/cmd/zhen-app/internal/ops"
	"unheaded/cmd/zhen-app/internal/outbound"
	"unheaded/cmd/zhen-app/internal/slots"
	"unheaded/cmd/zhen-app/internal/web"
	"unheaded/cmd/zhen-app/internal/well"
	"unheaded/pkg/cmdline"
	"unheaded/pkg/logger"
	pqtls "unheaded/pkg/tls"
	"unheaded/pkg/vorclient"
)

const (
	serviceName = "zhen-app"

	readHeaderTimeout = 5 * time.Second
	// readTimeout is for the whole request, its body too, from its first
	// byte: a slow upload does not move it. It does not run while a handler
	// waits for an answer.
	readTimeout = 60 * time.Second
	// idleTimeout is longer than the front keeps an idle connection (30 s),
	// so the front closes first and never sends on one the app is closing.
	idleTimeout = 90 * time.Second
	// writeSlack is what a response may take past the upload and the longest
	// call it waits for. The clock for all three starts at the end of the
	// headers.
	writeSlack = 30 * time.Second
	// maxHeaderBytes is over the front's own cap (32 KiB): the front adds
	// the person's token to what a browser sent.
	maxHeaderBytes = 64 << 10
	dialTimeout    = 5 * time.Second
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
// that is built, behind the gate. db is the Well; who says whom a request is
// from.
func newHandler(cfg config, db *well.Store, who func(*http.Request) (gate.Person, bool), log zerolog.Logger) (http.Handler, error) {
	daemon, err := newDaemon(cfg, log)
	if err != nil {
		return nil, err
	}
	return newRoutes(cfg, db, daemon, who, log)
}

// newDaemon is the client of zhen-agentd, with every call's limit.
func newDaemon(cfg config, log zerolog.Logger) (*agentd.Client, error) {
	tr, err := transport(cfg.AgentdURL)
	if err != nil {
		return nil, fmt.Errorf("ZHEN_AGENTD_URL: %w", err)
	}
	return agentd.New(agentd.Config{
		BaseURL: cfg.AgentdURL, Transport: tr, MaxCalls: cfg.MaxCalls, MaxCallsPerPerson: cfg.MaxCallsPerPerson,
		CallsPerSecond: cfg.CallsPerSecond, Log: log,
		Limits: agentd.Limits{Ask: cfg.AskTimeout, Runbook: cfg.RunbookTimeout, ModelSwitch: cfg.ModelSwitchTimeout,
			Kanban: cfg.KanbanTimeout, Scheduler: cfg.SchedulerTimeout, Probe: cfg.ProbeTimeout},
	})
}

func newRoutes(cfg config, db *well.Store, daemon *agentd.Client, who func(*http.Request) (gate.Person, bool), log zerolog.Logger) (http.Handler, error) {
	chatPage, err := web.Page(web.ChatPage)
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
	probes, err := newProbes(cfg, log)
	if err != nil {
		return nil, err
	}
	talk, err := newChat(cfg, db, daemon, probes, log)
	if err != nil {
		return nil, err
	}
	sheets, err := newSource(cfg, log)
	if err != nil {
		return nil, err
	}
	large := slots.New(cfg.MaxLargeAnswers)
	// The gate lets nobody without a login as far as these.
	searches := slots.New(cfg.MaxSearches).PerPerson(cfg.MaxSearchesPerPerson, func(r *http.Request) string {
		if p := gate.PersonFrom(r.Context()); p != nil {
			return p.Subject()
		}
		return ""
	})
	handlers := newOps(cfg, db, daemon, probes, log).Handlers()
	maps.Copy(handlers, map[string]http.Handler{
		"GET /":            chatPage,
		"GET /view/source": source,
		"GET /static/":     static,
		// Ready is that the app serves. Whether vor and the model do is
		// behind the login (/api/v1/system/state).
		"GET /health": gate.Health(func() gate.HealthState { return gate.HealthState{RAGReady: true, WellConnected: db.Connected()} }),

		"POST /api/v1/query":   http.HandlerFunc(talk.Query),
		"POST /api/v1/search":  searches.Hold(http.HandlerFunc(talk.Search)),
		"POST /api/v1/context": searches.Hold(http.HandlerFunc(talk.Context)),

		"GET /api/v1/conversations":        http.HandlerFunc(db.Conversations),
		"GET /api/v1/conversations/search": http.HandlerFunc(db.SearchConversations),
		"GET /api/v1/audit/recent":         http.HandlerFunc(db.RecentActions),
		"GET /api/v1/runbooks/recent":      http.HandlerFunc(db.RecentRuns),
		"GET /api/v1/kanban/summary":       http.HandlerFunc(db.BoardSummary),
		"POST /api/v1/remember":            db.Remember(cfg.MaxBodyBytes),
		"POST /api/v1/forget":              db.Forget(cfg.MaxBodyBytes),

		"GET /api/v1/highlight.css": highlight.Stylesheet(),
		"POST /api/v1/highlight":    large.Hold(highlight.Handler(int64(cfg.MaxBodyBytes))),

		"GET /api/v1/source": large.Hold(sheets),
	})
	return gate.New(gate.Config{AllowedHosts: cfg.AllowedHosts, Identify: who, Handlers: handlers, MaxBodyBytes: cfg.MaxBodyBytes, Log: log})
}

// newProbes asks who is up, and what model is loaded: the services that the
// settings name, each inside ZHEN_PROBE_TIMEOUT. No request names one. Without
// the deployment CA's file those over https count as down: they carry nothing
// and are shown and no more, so the app starts.
func newProbes(cfg config, log zerolog.Logger) (outbound.Probes, error) {
	urls := []string{cfg.VorURL, cfg.InferenceURL, cfg.AgentdURL}
	for _, t := range cfg.HealthTargets {
		urls = append(urls, t.URL)
	}
	var tr http.RoundTripper
	tr, err := transport(urls...)
	if errors.Is(err, fs.ErrNotExist) {
		log.Warn().Err(err).Msg("the services of ZHEN_HEALTH_TARGETS over https count as down until the app is started with the CA's file in place")
		var plain *http.Transport
		if plain, err = transport(); err == nil {
			tr = withoutCA{plain}
		}
	}
	if err != nil {
		return outbound.Probes{}, fmt.Errorf("ZHEN_HEALTH_TARGETS: %w", err)
	}
	return outbound.Probes{Client: &http.Client{Transport: tr, CheckRedirect: outbound.NoRedirect}, Timeout: cfg.ProbeTimeout}, nil
}

// withoutCA makes no https call: there is nothing to check the other side by.
type withoutCA struct{ plain http.RoundTripper }

func (t withoutCA) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "http" {
		return nil, errors.New("no CA to check an https service by")
	}
	return t.plain.RoundTrip(r)
}

// newOps is the operator's surface.
func newOps(cfg config, db *well.Store, daemon *agentd.Client, probes outbound.Probes, log zerolog.Logger) *ops.Ops {
	var targets []ops.Target
	for _, t := range cfg.HealthTargets {
		targets = append(targets, ops.Target(t))
	}
	return ops.New(ops.Config{
		Daemon: daemon, Probes: probes, Connected: db.Connected,
		VorURL: cfg.VorURL, InferenceURL: cfg.InferenceURL, AgentdURL: cfg.AgentdURL, Targets: targets,
		RunbooksDir: cfg.RunbooksDir(), Model: cfg.Model, LocalMaxTokens: cfg.LocalMaxTokens, TrustLevel: cfg.TrustLevel,
		MaxBodyBytes: cfg.MaxBodyBytes, Log: log,
	})
}

// newChat is the chat, with vor for its sources and the daemon for its
// answers.
func newChat(cfg config, db *well.Store, daemon *agentd.Client, probes outbound.Probes, log zerolog.Logger) (*chat.Chat, error) {
	toVor, err := transport(cfg.VorURL)
	if err != nil {
		return nil, fmt.Errorf("VOR_URL: %w", err)
	}
	vor, err := vorclient.New(cfg.VorURL, &http.Client{Transport: toVor, CheckRedirect: outbound.NoRedirect})
	if err != nil {
		return nil, fmt.Errorf("VOR_URL: %w", err)
	}
	health := []chat.Target{
		{Label: "vor (retrieval)", URL: cfg.VorURL + "/api/health"},
		{Label: "llama-server (LLM)", URL: cfg.InferenceURL + "/health"},
		{Label: "zhen-agentd (gate)", URL: cfg.AgentdURL + "/health"},
	}
	for _, t := range cfg.HealthTargets {
		health = append(health, chat.Target{Label: t.Name, URL: t.URL})
	}
	return chat.New(chat.Config{
		Retriever: chat.NewRetriever(vor, cfg.VorTimeout, cfg.MaxSearches, log), Daemon: daemon, Well: db, Probes: probes,
		InferenceURL: cfg.InferenceURL, Health: health, RunbooksDir: cfg.RunbooksDir(),
		Model: cfg.Model, ServedBy: cfg.ServedBy, TrustLevel: cfg.TrustLevel,
		MaxBodyBytes: cfg.MaxBodyBytes, MaxQuestionBytes: cfg.MaxQuestionBytes, MaxFileBytes: cfg.MaxFileBytes,
		MaxTurnBytes: cfg.MaxTurnBytes, MaxAskBytes: cfg.MaxAskBytes, Log: log,
	}), nil
}

// transport is for calls to services of this deployment: where one is over
// https it trusts the deployment CA when there is one (UNHEADED_TLS_ENABLED),
// and it uses no proxy, whatever the environment names.
func transport(urls ...string) (*http.Transport, error) {
	if !slices.ContainsFunc(urls, func(u string) bool { return strings.HasPrefix(strings.ToLower(u), "https:") }) {
		return &http.Transport{
			DialContext:         (&net.Dialer{Timeout: dialTimeout}).DialContext,
			MaxIdleConnsPerHost: 4,
			IdleConnTimeout:     30 * time.Second,
		}, nil
	}
	tr, err := pqtls.TransportFromEnv()
	if err != nil {
		return nil, err
	}
	tr.Proxy = nil
	return tr, nil
}

func newServer(cfg config, h http.Handler, log zerolog.Logger) *http.Server {
	h1 := new(http.Protocols)
	h1.SetHTTP1(true)
	return &http.Server{
		Handler:           h,
		Protocols:         h1,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      readTimeout + cfg.longestCall() + writeSlack,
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
	daemon, err := newDaemon(cfg, log)
	if err != nil {
		return err
	}
	h, err := newRoutes(cfg, db, daemon, front.Person, log)
	if err != nil {
		return err
	}
	if h, err = withProbes(cfg, db, daemon, h); err != nil {
		return err
	}
	ln, err := listen.Bind(cfg.Socket)
	if err != nil {
		return err
	}
	defer func() { _ = ln.Close() }() // and with it the socket's file
	log.Info().Str("version", spec.VersionString()).Str("socket", cfg.Socket).Strs("allowed_hosts", cfg.AllowedHosts).
		Str("vor", outbound.Origin(cfg.VorURL)).Str("inference", outbound.Origin(cfg.InferenceURL)).Str("agentd", outbound.Origin(cfg.AgentdURL)).
		Str("well", cfg.Well.Host).Bool("well_password_set", cfg.Well.Password != "").
		Str("project_root", cfg.ProjectRoot).Int("trust_level", cfg.TrustLevel).
		Msg("serving on the Unix socket; TLS, the TCP port and the login are zhen-ui-front's")
	// The first contact with the Well, for the log: nobody waits for it.
	go db.Connected()
	return serve(ctx, cfg, ln, newServer(cfg, h, log), daemon, log)
}

// serve runs srv until ctx is over and then lets what is running end. The
// daemon does its work inside a call, so a call that is still open when the
// grace is over is cut, and with it a confirmed runbook: the log then says
// whose.
func serve(ctx context.Context, cfg config, ln *listen.Listener, srv *http.Server, daemon *agentd.Client, log zerolog.Logger) error {
	failed := make(chan error, 1)
	go func() { failed <- ln.Serve(srv) }()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	if calls := daemon.Running(); len(calls) > 0 {
		log.Info().Strs("calls", calls).Str("at_most", cfg.StopGrace.String()).Msg("stopping once these calls into zhen-agentd have ended")
	}
	stop, cancel := context.WithTimeout(context.Background(), cfg.StopGrace)
	defer cancel()
	if err := srv.Shutdown(stop); err != nil {
		log.Warn().Strs("calls", daemon.Running()).Str("waited", cfg.StopGrace.String()).
			Msg("stopped with requests open: these calls into zhen-agentd are cut, and a runbook among them stops halfway")
		_ = srv.Close()
	}
	return nil
}

func main() {
	logger.MustStart(serviceName)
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
