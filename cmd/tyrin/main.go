// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Command tyrin is the Kingdom's third-party verdicts register (ADR-113): the
// inventory of every outside dependency, the rubric's recommendation for each,
// and an append-only log of keep / replace / cut verdicts, served as a page
// and an API behind the Kingdom's login, and checked against a checkout. It
// signs the verdict set for a gate that cannot reach it, keeps who changed
// which verdict, and writes its advisories as a CycloneDX VEX document.
package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/rs/zerolog"

	"unheaded/cmd/tyrin/internal/advisory"
	"unheaded/cmd/tyrin/internal/collect"
	"unheaded/cmd/tyrin/internal/signed"
	"unheaded/cmd/tyrin/internal/verdict"
	"unheaded/cmd/tyrin/internal/vex"
	"unheaded/cmd/tyrin/internal/wellstore"
	"unheaded/pkg/auth"
	"unheaded/pkg/bff"
	"unheaded/pkg/cmdline"
	"unheaded/pkg/crypto/mlsig"
	"unheaded/pkg/database"
	"unheaded/pkg/gungnir"
	"unheaded/pkg/httputil"
	"unheaded/pkg/metrics"
	"unheaded/pkg/ports"
	utls "unheaded/pkg/tls"
)

const serviceName = "tyrin"

var spec = cmdline.Spec{
	Name:     "tyrin",
	Purpose:  "Keep the verdicts on every third-party dependency, and check a checkout against them.",
	Operands: "COMMAND [OPTION]...",
	Commands: []cmdline.Command{
		{Name: "serve", Purpose: "serve the page and the API (configuration from the environment; wiki/Service-Tyrin.md)"},
		{Name: "export", Purpose: "print the decisions as markdown (-log FILE; no FILE: the seed verdicts)"},
		{Name: "scan", Purpose: "print the direct dependencies of a checkout and their drift from the inventory, as JSON (-root DIR)"},
		{Name: "check", Purpose: "exit 1 when a checkout uses a dependency whose verdict is cut; the verdicts are the Well's, or a signed export's, or the seed's when neither is there (-root DIR, -export FILE, -export-key FILE, -log FILE, -well-timeout D, -require-verdict, -json)"},
		{Name: "enrich", Purpose: "write the advisories that touch a checkout's pins, from the OSV copy and KEV (-root DIR, -osv-dir DIR, -kev FILE, -out FILE)"},
		{Name: "verify", Purpose: "check the signature of a signed export or signed VEX against a public key (-key FILE, -print) FILE"},
		{Name: "vex", Purpose: "write the advisories report as a CycloneDX 1.6 VEX document (-advisories FILE, -out FILE)"},
	},
	Examples: []string{
		"tyrin check -root .",
		"tyrin check -root . -export docs/policy/third-party-verdicts.json -export-key tyrin-export.pub",
		"tyrin verify -key /etc/unheaded/keys/tyrin-export.pub third-party-verdicts.json",
		"tyrin export -log /var/lib/unheaded/tyrin/verdicts.jsonl",
	},
	Details: "Exit codes: 0 ok, 1 failure or a gate violation, 2 usage or configuration error.\n" +
		"serve needs AUTH_ENABLED=true: every call needs a login, an API key or a service token, and a verdict needs a person with admin or operator.\n" +
		"check says on stderr where its verdicts came from. A signed export that is there and does not verify is a failure, never a reason to use the seed.",
}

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
	fs := flag.NewFlagSet("tyrin "+cmd, flag.ContinueOnError)
	sub := cmdline.Spec{Name: "tyrin " + cmd, Purpose: spec.Purpose}
	var (
		root     *string
		logPath  *string
		reqVerd  *bool
		asJSON   *bool
		warnPin  *bool
		warnDigs *bool
		osvDir   *string
		kevFile  *string
		outPath  *string
		commit   *string
		expPath  *string
		expKey   *string
		wellWait *time.Duration
		pubKey   *string
		printDoc *bool
		advPath  *string
	)
	switch cmd {
	case "serve":
	case "export":
		logPath = fs.String("log", "", "the verdict log (JSONL); empty: the seed verdicts only")
	case "scan":
		root = fs.String("root", ".", "the checkout to scan")
	case "check":
		root = fs.String("root", ".", "the checkout to scan")
		logPath = fs.String("log", "", "a verdict log (JSONL) to read instead of the Well")
		expPath = fs.String("export", "", "a signed export of the Well's verdicts to read instead of the Well (GET /api/v1/export)")
		expKey = fs.String("export-key", "", "the public key the export must verify against (default $TYRIN_EXPORT_PUBKEY, then "+defaultExportPub+")")
		wellWait = fs.Duration("well-timeout", defaultWellTimeout, "how long the Well may take to answer before the seed is used")
		reqVerd = fs.Bool("require-verdict", false, "a dependency with no verdict is an error too")
		asJSON = fs.Bool("json", false, "print the violations as JSON")
		warnPin = fs.Bool("warn-unpinned", true, "warn on a workflow action not pinned to a commit SHA")
		warnDigs = fs.Bool("warn-digest", true, "warn on a container image without a digest")
	case "enrich":
		root = fs.String("root", ".", "the checkout to scan (a clone of develop)")
		osvDir = fs.String("osv-dir", "/var/lib/unheaded/threat-feeds/osv", "osv-poller's state directory")
		kevFile = fs.String("kev", "/var/lib/unheaded/threat-feeds/cisa-kev/latest.json", "kev-poller's catalog; empty for none")
		outPath = fs.String("out", defaultAdvisories, "the report to write")
		commit = fs.String("commit", "", "the commit scanned; empty reads the checkout's HEAD")
	case "verify":
		sub.Operands, sub.MinArgs, sub.MaxArgs = "FILE", 1, 1
		pubKey = fs.String("key", "", "the public key to verify against (default $TYRIN_EXPORT_PUBKEY, then "+defaultExportPub+")")
		printDoc = fs.Bool("print", false, "print the verified document instead of a summary")
	case "vex":
		advPath = fs.String("advisories", defaultAdvisories, "the advisories report tyrin enrich wrote")
		outPath = fs.String("out", "", "the file to write; empty prints the document")
	default:
		return cmdline.ReportUnknownCommand(stderr, spec, cmd)
	}
	if code, exit := cmdline.ParseSet(fs, sub, args[1:], stdout, stderr); exit {
		return code
	}
	fail := func(err error) int {
		_, _ = fmt.Fprintln(stderr, "tyrin:", err)
		return 1
	}
	switch cmd {
	case "verify":
		if err := verifyFile(stdout, fs.Arg(0), exportPubPath(*pubKey), *printDoc); err != nil {
			return fail(err)
		}
		return 0
	case "vex":
		if err := writeVEX(stdout, *advPath, *outPath); err != nil {
			return fail(err)
		}
		return 0
	case "check":
		if *logPath != "" && *expPath != "" {
			return cmdline.ReportUsageError(stderr, sub, "-log and -export are two sources: name one")
		}
		if *wellWait <= 0 || *wellWait > maxWellTimeout {
			return cmdline.ReportUsageError(stderr, sub, "-well-timeout %s: more than 0 and at most %s", *wellWait, maxWellTimeout)
		}
	}
	cat, err := verdict.LoadCatalog()
	if err != nil {
		return fail(fmt.Errorf("catalog: %w", err))
	}
	switch cmd {
	case "serve":
		if err := serve(cat); err != nil {
			return fail(err)
		}
		return 0
	case "export":
		st, err := openReadStore(cat, *logPath)
		if err != nil {
			return fail(err)
		}
		defer st.Close()
		snap, _ := st.Snapshot()
		if err := verdict.WriteMarkdown(stdout, cat, snap); err != nil {
			return fail(err)
		}
		return 0
	case "enrich":
		c := *commit
		if c == "" {
			c = headCommit(*root)
		}
		ids := make([]string, 0, len(cat.Items))
		for _, it := range cat.Items {
			ids = append(ids, it.ID)
		}
		r, err := advisory.Build(*root, *osvDir, *kevFile, c, ids, time.Now())
		if err != nil {
			return fail(err)
		}
		if err := advisory.Write(*outPath, r); err != nil {
			return fail(err)
		}
		inCat := 0
		for _, f := range r.Findings {
			if f.Item != "" {
				inCat++
			}
		}
		_, _ = fmt.Fprintf(stdout, "tyrin enrich: %d components at %s, %d advisories (%d on catalog items), %d ranges not compared -> %s\n",
			r.Components, c, len(r.Findings), inCat, r.Unchecked, *outPath)
		return 0
	case "scan":
		res, err := collect.Scan(*root, collect.Options{})
		if err != nil {
			return fail(err)
		}
		known := make(map[string]bool, len(cat.Items))
		for _, it := range cat.Items {
			known[it.ID] = true
		}
		if err := writeJSON(stdout, struct {
			Result *collect.Result `json:"result"`
			Drift  collect.Drift   `json:"drift"`
		}{res, collect.Diff(known, res)}); err != nil {
			return fail(err)
		}
		return 0
	}
	// check
	verdicts, from, err := gateVerdicts(cat, gateOpts{logPath: *logPath, exportPath: *expPath, exportKey: *expKey, wellTimeout: *wellWait})
	if err != nil {
		return fail(err)
	}
	// Which verdict set decided, on stderr so stdout stays the violations.
	_, _ = fmt.Fprintln(stderr, "tyrin check:", from)
	res, err := collect.Scan(*root, collect.Options{})
	if err != nil {
		return fail(err)
	}
	// What was not read was not judged: say each, and do not pass on it.
	unread := 0
	for _, w := range res.Warnings {
		_, _ = fmt.Fprintf(stderr, "tyrin check: %q:%d: %s\n", w.Path, w.Line, w.Msg)
		if w.Line == 0 { // a whole file or directory
			unread++
		}
	}
	if len(res.Files) == 0 {
		return fail(fmt.Errorf("no manifest read under %s: nothing was checked", *root))
	}
	vs := collect.Check(res, verdicts, collect.CheckPolicy{
		RequireVerdict: *reqVerd, WarnUnpinnedActions: *warnPin, WarnImageNoDigest: *warnDigs,
	})
	if *asJSON {
		if err := writeJSON(stdout, vs); err != nil {
			return fail(err)
		}
	} else {
		for _, v := range vs {
			_, _ = fmt.Fprintf(stdout, "%s: %s: %s [%s] %s\n", v.Where(), v.Severity, v.ID, v.Rule, v.Message)
		}
	}
	if collect.Failed(vs) {
		return 1
	}
	if unread > 0 {
		return fail(fmt.Errorf("%d manifests or directories not read: not checked", unread))
	}
	return 0
}

// openReadStore loads a JSONL log read-only; no path, or a missing file, is
// the seed verdicts alone. A read command never creates a file.
func openReadStore(cat *verdict.Catalog, p string) (*verdict.Store, error) {
	if p != "" {
		dir, err := os.OpenRoot(filepath.Dir(p))
		if errors.Is(err, os.ErrNotExist) {
			return verdict.Open(cat, "")
		}
		if err != nil {
			return nil, err
		}
		_, err = dir.Stat(filepath.Base(p))
		_ = dir.Close()
		if errors.Is(err, os.ErrNotExist) {
			p = ""
		}
	}
	return verdict.OpenRead(cat, p)
}

// openLog opens the service's own verdict log, and says so when the last
// write to it had failed half-way.
func openLog(cat *verdict.Catalog, path string, log zerolog.Logger) (*verdict.Store, error) {
	s, err := verdict.Open(cat, path)
	if err != nil {
		return nil, err
	}
	switch t := s.Tail(); {
	case t.Kept:
		log.Warn().Str("log", path).Int64("bytes", t.Bytes).Msg("the verdict log ended with a whole verdict and no newline: kept, and the newline written")
	case t.Bytes > 0:
		log.Warn().Str("log", path).Int64("bytes", t.Bytes).Msg("the verdict log ended with part of a line, from a write that failed: cut back to the last whole line")
	}
	return s, nil
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", " ")
	return enc.Encode(v)
}

// config is serve's environment (wiki/Service-Tyrin.md).
type config struct {
	listen   []string // TYRIN_LISTEN, comma-separated; default :20003
	store    string   // TYRIN_STORE: well (default) or jsonl
	logPath  string   // TYRIN_LOG: the JSONL log for store=jsonl
	readOnly bool     // TYRIN_READ_ONLY=true refuses every write
	level    string   // TYRIN_LOG_LEVEL: info (default) or debug (ADR-113 R8)
	// advisories is the enrichment report `tyrin enrich` writes
	// (TYRIN_ADVISORIES); serve shows it at /api/v1/advisories and, as a
	// VEX document, at /api/v1/vex.
	advisories string
	// exportKey is the ML-DSA private key that signs /api/v1/export and
	// /api/v1/vex.signed (TYRIN_EXPORT_KEY_FILE). No file there: those two
	// routes answer 503 and everything else works.
	exportKey string
}

const defaultExportKey = "/etc/unheaded/keys/tyrin-export.key"

func loadConfig() (config, error) {
	c := config{
		listen:     httputil.ListenAddrs(envOr("TYRIN_LISTEN", ":"+strconv.Itoa(ports.Tyrin))),
		store:      envOr("TYRIN_STORE", "well"),
		logPath:    envOr("TYRIN_LOG", "/var/lib/unheaded/tyrin/verdicts.jsonl"),
		level:      envOr("TYRIN_LOG_LEVEL", "info"),
		advisories: envOr("TYRIN_ADVISORIES", defaultAdvisories),
		exportKey:  envOr("TYRIN_EXPORT_KEY_FILE", defaultExportKey),
	}
	switch v := os.Getenv("TYRIN_READ_ONLY"); v {
	case "", "false":
	case "true":
		c.readOnly = true
	default:
		return c, fmt.Errorf("TYRIN_READ_ONLY %q: want true or false", v)
	}
	if len(c.listen) == 0 {
		return c, errors.New("TYRIN_LISTEN: no address")
	}
	for _, a := range c.listen {
		if _, _, err := net.SplitHostPort(a); err != nil {
			return c, fmt.Errorf("TYRIN_LISTEN %q: %w", a, err)
		}
	}
	if c.store != "well" && c.store != "jsonl" {
		return c, fmt.Errorf("TYRIN_STORE %q: want well or jsonl", c.store)
	}
	if c.level != "info" && c.level != "debug" {
		return c, fmt.Errorf("TYRIN_LOG_LEVEL %q: want info or debug", c.level)
	}
	return c, nil
}

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func serve(cat *verdict.Catalog) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	lvl := zerolog.InfoLevel
	if cfg.level == "debug" {
		lvl = zerolog.DebugLevel
	}
	log := zerolog.New(os.Stderr).Level(lvl).With().Timestamp().Str("service", serviceName).Logger()

	authCfg := auth.LoadServiceAuthConfig(serviceName)
	if !authCfg.Enabled {
		// ADR-113 requirement 4: every interaction needs an API key or an
		// authenticated user. There is no open mode.
		return errors.New("AUTH_ENABLED is not true: tyrin serves nothing without auth (ADR-113)")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var store verdict.VerdictStore
	var db *sql.DB
	switch cfg.store {
	case "jsonl":
		s, err := openLog(cat, cfg.logPath, log)
		if err != nil {
			return fmt.Errorf("store: %w", err)
		}
		store = s
	case "well":
		dcfg := database.TyrinConfig()
		if err := database.CheckVerifiedTLS(dcfg, false); err != nil {
			return fmt.Errorf("the Well: %w", err)
		}
		err = database.AtStart(ctx, func(why error, waited time.Duration) {
			log.Warn().Err(why).Dur("waited", waited).Msg("the Well is not there yet: waiting for it, not serving")
		}, func(ctx context.Context) (err error) {
			cctx, cancel := context.WithTimeout(ctx, wellstore.OpenTimeout)
			defer cancel()
			db, err = database.Connect(cctx, dcfg)
			return err
		})
		if ctx.Err() != nil {
			return nil // stopped while it waited
		}
		if err != nil {
			return fmt.Errorf("the Well: %w", err)
		}
		defer db.Close()
		s, err := wellstore.Open(ctx, db, cat)
		if err != nil {
			return err
		}
		store = s
	}
	defer store.Close()

	// The key that signs the export and the VEX comes from a file on this
	// host, never from the repository; without one the service still serves.
	signer, err := loadExportSigner(cfg.exportKey)
	if err != nil {
		return fmt.Errorf("TYRIN_EXPORT_KEY_FILE: %w", err)
	}
	if signer == nil {
		log.Warn().Str("key_file", cfg.exportKey).Msg("no export key: /api/v1/export and /api/v1/vex.signed answer 503 (unheaded-keygen -algo mldsa87 -owner unheaded-tyrin tyrin-export)")
	}

	srv := verdict.NewServer(cat, store, verdict.Config{ReadOnly: cfg.readOnly, Log: log, Signer: signer})
	mux := http.NewServeMux()
	srv.Register(mux)
	registerAdvisories(mux, cfg.advisories, signer)
	mux.HandleFunc("/health", httputil.ProbeMethods(func(w http.ResponseWriter, _ *http.Request) {
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok", "service": serviceName})
	}))
	mux.HandleFunc("/ready", httputil.ProbeMethods(func(w http.ResponseWriter, r *http.Request) {
		if db != nil {
			pctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			defer cancel()
			if err := db.PingContext(pctx); err != nil {
				httputil.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not_ready", "error": "the Well does not answer"})
				return
			}
		}
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "ready", "service": serviceName, "store": cfg.store})
	}))
	mux.Handle("/metrics", metrics.Handler())
	mux.HandleFunc("/auth/auth.js", bff.ServeAuthJS)
	mux.HandleFunc("/auth/nav.js", bff.ServeNavJS)

	routes := auth.ServiceRoutes{
		OpenPaths:     []string{"/auth"},
		AnonymousFrom: authCfg.AnonymousFrom,
		SourceGated:   []string{"/metrics"},
	}
	login, err := loginFront(mux)
	if err != nil {
		return fmt.Errorf("login: %w", err)
	}
	if login != nil {
		defer login.Close()
		routes.Authenticators = []auth.Authenticator{login.Authenticator()}
	} else {
		log.Warn().Msg("no AUTH_ISSUER_URL: no browser login; the API needs an API key or a service token")
	}
	chain, err := auth.NewServiceChain(authCfg, routes)
	if err != nil {
		return fmt.Errorf("auth: %w (ADR-103)", err)
	}
	guarded := chain(mux)
	var handler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The page shell and its two files hold no data; auth.js on it
		// shows the login panel when an API call answers 401.
		if isShell(r) {
			mux.ServeHTTP(w, r)
			return
		}
		guarded.ServeHTTP(w, r)
	})
	handler = httputil.AccessLogFunc(handler, func(a httputil.AccessRecord) {
		log.Debug().Str("method", a.Method).Str("path", a.Path).Int("status", a.Status).Dur("duration", a.Duration).Msg("request")
	}, func(context.Context) string { return "" })
	handler = httputil.SecurityHeaders(httputil.NewServiceMetrics(serviceName).Instrument(mux, handler),
		httputil.WithCSP("default-src 'self'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'"))

	hs := &http.Server{
		Addr:              cfg.listen[0],
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	tlsOn, err := utls.ConfigureServer(hs)
	if err != nil {
		return err
	}
	// Every address or none (pkg/httputil): never up on part of the list.
	lns, err := httputil.ListenAll(cfg.listen)
	if err != nil {
		return err
	}
	errc := make(chan error, len(lns))
	for _, ln := range lns {
		go func() { errc <- utls.Serve(hs, ln) }()
	}
	log.Info().Strs("listen", cfg.listen).Bool("tls", tlsOn).Str("store", cfg.store).Bool("read_only", cfg.readOnly).
		Bool("export_key", signer != nil).Int("items", len(cat.Items)).Msg("tyrin serving")
	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return hs.Shutdown(sctx)
}

// loginFront mounts the browser login (pkg/bff) under /auth/ when the
// environment names an issuer (AUTH_ISSUER_URL), and returns it; nil without
// one. Where a session lives is pkg/bff's keys, as on every login front:
// unset, in this process's memory and ending with the issuer's token
// (15 minutes, and at a restart); AUTH_SESSION_STORE=well, a row in the Well
// under Tyrin's own session role bff_tyrin (migration 076, never tyrin_svc),
// which outlives a restart and can be listed and revoked
// (wiki/Service-Auth.md, "Server-side sessions"). A store it cannot use is an
// error and Tyrin does not start; nothing falls back to memory.
func loginFront(mux *http.ServeMux) (*bff.BFF, error) {
	cfg := bff.ConfigFromEnv(serviceName)
	if !cfg.Enabled() {
		return nil, nil
	}
	b, err := bff.New(cfg)
	if err != nil {
		return nil, err
	}
	mux.Handle("/auth/", b.Handler())
	return b, nil
}

// isShell is a GET or HEAD of the page itself: exactly /, /app.js or
// /app.css, with no escapes in the path.
func isShell(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	if r.URL.RawPath != "" {
		return false
	}
	switch r.URL.Path {
	case "/", "/app.js", "/app.css":
		return true
	}
	return false
}

const defaultAdvisories = "/var/lib/unheaded/tyrin/advisories.json"

var hexCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

var refName = regexp.MustCompile(`^refs/heads/[A-Za-z0-9._-]+(?:/[A-Za-z0-9._-]+)*$`)

// headCommit is the commit the checkout's HEAD names: a detached hash, or a
// branch's, read from its ref file or packed-refs. "" when it cannot tell.
func headCommit(root string) string {
	git := os.DirFS(filepath.Join(root, ".git"))
	b, err := fs.ReadFile(git, "HEAD")
	if err != nil {
		return ""
	}
	s := strings.TrimSpace(string(b))
	if hexCommit.MatchString(s) {
		return s
	}
	ref, ok := strings.CutPrefix(s, "ref: ")
	if !ok || !refName.MatchString(ref) || strings.Contains(ref, "..") {
		return ""
	}
	if b, err := fs.ReadFile(git, ref); err == nil {
		if h := strings.TrimSpace(string(b)); hexCommit.MatchString(h) {
			return h
		}
	}
	packed, err := fs.ReadFile(git, "packed-refs")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(packed), "\n") {
		if h, name, ok := strings.Cut(strings.TrimSpace(line), " "); ok && name == ref && hexCommit.MatchString(h) {
			return h
		}
	}
	return ""
}

// advisoriesHandler serves the enrichment report, read again only when the
// file changes. No report yet is 404, said plainly.
func advisoriesHandler(path string) http.Handler {
	var (
		mu    sync.Mutex
		mod   time.Time
		cache []byte
	)
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fi, err := os.Stat(path)
		if err != nil {
			httputil.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "no advisories report yet (tyrin enrich writes it daily)"})
			return
		}
		// The lock covers the cache, not the write: a client that reads
		// slowly must not hold the others up.
		body, problem := func() ([]byte, string) {
			mu.Lock()
			defer mu.Unlock()
			if cache != nil && fi.ModTime().Equal(mod) {
				return cache, ""
			}
			r, err := advisory.Load(path)
			if err != nil {
				return nil, "the advisories report does not read"
			}
			b, err := json.Marshal(r)
			if err != nil {
				return nil, "the advisories report does not encode"
			}
			cache, mod = b, fi.ModTime()
			return cache, ""
		}()
		if problem != "" {
			httputil.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": problem})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(body)
	})
}

// loadExportSigner reads the export key. No file at path is no signer and no
// error; a file that is there must be a private key only its owner can read
// (gungnir.LoadSeedFile), or the service does not start.
func loadExportSigner(path string) (*gungnir.Signer, error) {
	ok, err := exists(path)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	priv, err := gungnir.LoadSeedFile(path)
	if err != nil {
		return nil, err
	}
	s, err := gungnir.NewSignerWithID(priv)
	if err != nil {
		return nil, err
	}
	// Its signatures are counted as evidence (pkg/gungnir); the key's age
	// is published under the same purpose, so the crypto rules pair them.
	return s.For(mlsig.PurposeEvidence), nil
}

// verifyFile checks a signed export or signed VEX against the public key at
// key, then prints one line about it, or with printDoc the document itself.
// Nothing of the file is printed before it verifies.
func verifyFile(w io.Writer, file, key string, printDoc bool) error {
	pub, err := mlsig.LoadPublicKeyFile(key)
	if err != nil {
		return fmt.Errorf("the public key to verify with: %w", err)
	}
	env, err := readBounded(file, signed.MaxEnvelope)
	if err != nil {
		return err
	}
	// The envelope says what it is; the signature decides whether it is.
	purpose, err := signed.Purpose(env)
	if err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	payload, info, err := signed.Open(env, pub, purpose)
	if err != nil {
		return fmt.Errorf("%s does not verify against %s: %w", file, key, err)
	}
	what := ""
	switch purpose {
	case signed.PurposeVerdicts:
		ex, err := verdict.ParseExport(payload)
		if err != nil {
			return fmt.Errorf("%s is signed but does not read: %w", file, err)
		}
		what = fmt.Sprintf("%d verdicts, seq %d of the %s store, generated %s", len(ex.Verdicts), ex.Seq, ex.Source, ex.GeneratedAt.UTC().Format(time.RFC3339))
	case signed.PurposeVEX:
		if err := vex.Validate(payload); err != nil {
			return fmt.Errorf("%s is signed but does not read: %w", file, err)
		}
		what = "a CycloneDX VEX document"
	}
	if printDoc {
		_, err := w.Write(append(payload, '\n'))
		return err
	}
	_, err = fmt.Fprintf(w, "tyrin verify: ok: %s (%s), signed %s by key %s (%s)\n", purpose, what, info.SignedAt.Format(time.RFC3339), info.KeyID, info.Algorithm)
	return err
}

// registerAdvisories mounts what is served from the enrichment report: the
// report itself, and the same findings as a CycloneDX VEX document, plain
// and signed. All three sit behind the auth chain like the rest of the API.
func registerAdvisories(mux *http.ServeMux, report string, signer *gungnir.Signer) {
	mux.Handle("GET /api/v1/advisories", advisoriesHandler(report))
	vx := newVEXServer(report, signer)
	mux.HandleFunc("GET /api/v1/vex", vx.plain)
	mux.HandleFunc("GET /api/v1/vex.signed", vx.signed)
}

// vexOf builds the VEX document of the advisories report at path.
func vexOf(path string) ([]byte, int, error) {
	r, err := advisory.Load(path)
	if err != nil {
		return nil, 0, err
	}
	d, err := vex.Build(r, cmdline.Version)
	if err != nil {
		return nil, 0, err
	}
	b, err := d.JSON()
	return b, len(d.Vulnerabilities), err
}

// writeVEX prints the VEX document of a report, or writes it to out through
// a temporary file beside it.
func writeVEX(w io.Writer, report, out string) error {
	b, n, err := vexOf(report)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if out == "" {
		_, err := w.Write(b)
		return err
	}
	dir, err := os.OpenRoot(filepath.Dir(out))
	if err != nil {
		return err
	}
	defer dir.Close()
	name := filepath.Base(out)
	tmp := "." + name + "." + rand.Text()
	f, err := dir.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = dir.Rename(tmp, name)
	}
	if err != nil {
		_ = dir.Remove(tmp)
		return err
	}
	_, err = fmt.Fprintf(w, "tyrin vex: %d advisories -> %s\n", n, out)
	return err
}

// vexServer serves the advisories report as a CycloneDX VEX document, plain
// and in a signed envelope. Both are made once per report: the document
// again only when the file changes, its signature once per document.
type vexServer struct {
	path   string
	signer *gungnir.Signer

	mu  sync.Mutex
	mod time.Time
	doc []byte
	env []byte // the signed envelope of doc; nil until asked for
}

func newVEXServer(path string, signer *gungnir.Signer) *vexServer {
	return &vexServer{path: path, signer: signer}
}

// current returns the document, building it when the report changed, or its
// signed envelope; else a status and what to say. Nothing is written to a
// client under v.mu: one that reads slowly must not hold the others up.
func (v *vexServer) current(sign bool) (body []byte, code int, problem string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	fi, err := os.Stat(v.path)
	if err != nil {
		return nil, http.StatusNotFound, "no advisories report yet (tyrin enrich writes it daily)"
	}
	if v.doc == nil || !fi.ModTime().Equal(v.mod) {
		b, _, err := vexOf(v.path)
		if err != nil {
			return nil, http.StatusInternalServerError, "the advisories report does not read as a VEX document"
		}
		v.doc, v.env, v.mod = b, nil, fi.ModTime()
	}
	if !sign {
		return v.doc, http.StatusOK, ""
	}
	if v.env == nil {
		env, err := signed.Sign(v.signer, signed.PurposeVEX, v.doc)
		if err != nil {
			return nil, http.StatusInternalServerError, "could not sign the VEX document"
		}
		v.env = env
	}
	return v.env, http.StatusOK, ""
}

func (v *vexServer) plain(w http.ResponseWriter, _ *http.Request) {
	body, code, problem := v.current(false)
	if problem != "" {
		httputil.WriteJSON(w, code, map[string]string{"error": problem})
		return
	}
	w.Header().Set("Content-Type", "application/vnd.cyclonedx+json; version=1.6")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(body)
}

func (v *vexServer) signed(w http.ResponseWriter, _ *http.Request) {
	if v.signer == nil {
		httputil.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": verdict.NoExportKey})
		return
	}
	body, code, problem := v.current(true)
	if problem != "" {
		httputil.WriteJSON(w, code, map[string]string{"error": problem})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(body)
}
