// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// kev-poller keeps the CISA Known Exploited Vulnerabilities catalog current
// on this host (ADR-055).
//
// Each pull is a conditional GET. A changed catalog is validated, stored
// under --state-dir (latest.json, state.json, snapshots/), diffed against
// the previous one, and announced on Wotan:
//
//	threats.cisa-kev.updates  every successful pull: version, count, sha256
//	threats.cisa-kev.delta    CVEs added/removed since the last catalog
//
// A failed pull keeps the last good catalog and retries with backoff. A
// catalog older than the stored one, or with far fewer entries, counts as a
// failed pull.
//
// Usage:
//
//	kev-poller --once                    # one pull, print a summary, exit
//	kev-poller --interval 4h             # daemon (15m..24h; the default)
//	kev-poller report --since 2026-04-27 # threat-register entry from the stored catalog
//
// With --stack (config/kev-poller/stack.yaml), added entries that match what
// the Kingdom runs are tagged with their categories, logged as warnings and
// counted separately (ADR-055 Phase 3).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"unheaded/pkg/auth"
	"unheaded/pkg/cmdline"
	"unheaded/pkg/critalert"
	"unheaded/pkg/httputil"
	"unheaded/pkg/logger"
	"unheaded/pkg/metrics"
	"unheaded/pkg/ports"
	"unheaded/pkg/threatfeed/kev"
	"unheaded/pkg/transport"
	wotanClient "unheaded/pkg/wotan-client"
)

const (
	serviceName  = "kev-poller"
	topicUpdates = "threats.cisa-kev.updates"
	topicDelta   = "threats.cisa-kev.delta"

	minInterval = 15 * time.Minute // polite to CISA's CDN
	maxInterval = 24 * time.Hour   // ADR-052: the register must not go a week stale
	minBackoff  = time.Minute

	// clockStep is how far the wall clock may move against the monotonic one
	// before what was stamped with it is taken again, and clockLook how often
	// a waiting poller looks.
	clockStep = time.Minute
	clockLook = 30 * time.Second
)

type config struct {
	url       string
	interval  time.Duration
	retryMax  time.Duration
	stateDir  string
	keep      time.Duration
	timeout   time.Duration
	port      int
	listen    string
	wotan     string
	node      string
	stack     string
	once      bool
	maxShrink int // percent
}

var kevSpec = cmdline.Spec{
	Name:     "kev-poller",
	Purpose:  "Keep the CISA Known Exploited Vulnerabilities catalog current on this host (ADR-055).",
	Commands: []cmdline.Command{{Name: "report", Purpose: "print a threat-register refresh entry from the stored catalog (see kev-poller report --help)"}},
}

func parseFlags(args []string, stdout, stderr io.Writer) (config, error) {
	var c config
	fs := flag.NewFlagSet(serviceName, flag.ContinueOnError)
	fs.StringVar(&c.url, "url", envOr("KEV_FEED_URL", kev.DefaultURL), "catalog URL (https only)")
	interval := fs.String("interval", envOr("KEV_PULL_INTERVAL", "4h"), "time between pulls, 15m..24h")
	retryMax := fs.String("retry-max", envOr("KEV_RETRY_MAX", "15m"), "longest wait after a failed pull, 1m..the interval")
	fs.StringVar(&c.stateDir, "state-dir", envOr("KEV_OUTPUT_PATH", "/var/lib/unheaded/threat-feeds/cisa-kev"), "where latest.json, state.json and snapshots/ live")
	fs.DurationVar(&c.keep, "keep", 30*24*time.Hour, "delete snapshots older than this (the newest is always kept)")
	fs.DurationVar(&c.timeout, "timeout", 60*time.Second, "per-pull HTTP timeout")
	fs.IntVar(&c.port, "port", ports.KEVPoller, "HTTP port on loopback for /health, /ready, /metrics, /api/v1/kev")
	fs.StringVar(&c.listen, "listen", os.Getenv("KEV_LISTEN"), "HTTP listen addresses, comma-separated, overriding --port; off loopback needs AUTH_ENABLED=true")
	fs.StringVar(&c.wotan, "wotan", envOr("WOTAN_ADDR", "localhost:18000"), "Wotan HTTP address; empty disables publishing")
	fs.StringVar(&c.node, "node", "", "node identifier (default: hostname)")
	fs.StringVar(&c.stack, "stack", os.Getenv("KEV_STACK"), "stack file (config/kev-poller/stack.yaml): tag entries the Kingdom runs")
	shrink := fs.String("max-shrink-percent", envOr("KEV_MAX_SHRINK_PERCENT", strconv.Itoa(kev.DefaultMaxShrinkPercent)), "refuse a catalog with more than this many percent fewer entries than are held, 1..100; 100 takes any")
	fs.BoolVar(&c.once, "once", false, "pull once, print a summary, exit (non-zero on failure)")
	if err := cmdline.ParseFlags(fs, kevSpec, args, stdout, stderr); err != nil {
		return c, err
	}
	d, err := time.ParseDuration(*interval)
	if err != nil {
		return c, fmt.Errorf("--interval: %w", err)
	}
	if d < minInterval || d > maxInterval {
		return c, fmt.Errorf("--interval %s outside %s..%s", d, minInterval, maxInterval)
	}
	c.interval = d
	r, err := time.ParseDuration(*retryMax)
	if err != nil {
		return c, fmt.Errorf("--retry-max: %w", err)
	}
	if r < minBackoff || r > d {
		return c, fmt.Errorf("--retry-max %s outside %s..%s (the interval)", r, minBackoff, d)
	}
	c.retryMax = r
	n, err := strconv.Atoi(*shrink)
	if err != nil || n < 1 || n > 100 {
		return c, fmt.Errorf("--max-shrink-percent %q: not a whole number from 1 to 100", *shrink)
	}
	c.maxShrink = n
	if c.keep < 0 {
		return c, errors.New("--keep must not be negative")
	}
	if c.node == "" {
		c.node, _ = os.Hostname()
	}
	return c, nil
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	logger.MustStart(serviceName)
	log.Logger = zerolog.New(os.Stderr).With().Timestamp().Str("service", serviceName).Logger()

	if len(os.Args) > 1 && os.Args[1] == "report" {
		os.Exit(runReport(os.Args[2:], os.Stdout))
	}
	if len(os.Args) == 2 && cmdline.IsVersionArg(os.Args[1]) {
		cmdline.PrintVersion(os.Stdout, cmdline.Spec{Name: "kev-poller"})
		return
	}
	cfg, err := parseFlags(os.Args[1:], os.Stdout, os.Stderr)
	if err != nil {
		var ex *cmdline.ExitError
		if errors.As(err, &ex) {
			os.Exit(ex.Code)
		}
		os.Exit(cmdline.ReportUsageError(os.Stderr, kevSpec, "%s", err))
	}
	fetcher, err := kev.NewFetcher(cfg.url, cfg.timeout, false)
	if err != nil {
		log.Fatal().Err(err).Msg("bad feed URL")
	}
	var stack *kev.Stack
	if cfg.stack != "" {
		if stack, err = kev.LoadStack(cfg.stack); err != nil {
			log.Fatal().Err(err).Msg("bad stack file")
		}
	}
	p := cfg.poller(fetcher)
	if err := p.Init(); err != nil {
		// The next good pull replaces it; until then there is nothing to diff against.
		log.Error().Err(err).Str("dir", cfg.stateDir).Msg("stored catalog unusable; next pull is a bootstrap")
	}

	if cfg.once {
		os.Exit(runOnce(p, stack, cfg))
	}

	m := newPollMetrics()
	// Bind before connecting anything: a listener this service must refuse
	// stops the start. With auth on and nothing to verify against the API
	// stays closed and the poller runs: its job is the catalog on disk.
	authCfg := auth.LoadServiceAuthConfig(serviceName)
	lns, err := openListeners(cfg.listenList(), authCfg)
	if err != nil {
		log.Fatal().Err(err).Msg("refusing to start")
	}
	pub, wc := connectWotan(cfg.wotan)
	// Every service on the bus tracks critical alerts (ADR-147 Phase 8).
	crit := critalert.Attach(context.Background(), wc, serviceName)
	d := &daemon{cfg: cfg, poller: p, stack: stack, metrics: m, publish: pub, crit: crit, auth: auth.SetupMiddleware(authCfg)}
	if st := p.Current(); st != nil {
		m.count.Set(float64(st.Count))
	}
	d.setRelevantCount()

	srv := &http.Server{
		Handler:           d.handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	for _, ln := range lns {
		go func() {
			log.Info().Str("addr", ln.Addr().String()).Msg("HTTP listening")
			if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Fatal().Err(err).Msg("HTTP listen failed")
			}
		}()
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	log.Info().Str("url", cfg.url).Dur("interval", cfg.interval).Str("dir", cfg.stateDir).Msg("kev-poller started")
	d.run(ctx)

	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdown)
	log.Info().Msg("kev-poller stopped")
}

func (c config) poller(f *kev.Fetcher) *kev.Poller {
	return &kev.Poller{Fetcher: f, Store: kev.Store{Dir: c.stateDir}, MaxShrinkPercent: c.maxShrink}
}

// listenList is --listen, or loopback on --port when it is empty.
func (c config) listenList() string {
	if c.listen != "" {
		return c.listen
	}
	return ports.LoopbackAddr(c.port)
}

// openListeners binds every address of list. Off loopback it needs auth on.
func openListeners(list string, cfg auth.ServiceAuthConfig) ([]net.Listener, error) {
	addrs := httputil.ListenAddrs(list)
	if err := auth.CheckListen(addrs, cfg); err != nil {
		return nil, err
	}
	return httputil.ListenAll(addrs)
}

func runOnce(p *kev.Poller, stack *kev.Stack, cfg config) int {
	ctx, cancel := context.WithTimeout(context.Background(), cfg.timeout+10*time.Second)
	defer cancel()
	out, err := p.Poll(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "kev-poller: pull failed: %v\n", err)
		return 1
	}
	if _, err := p.Store.Prune(cfg.keep, time.Now()); err != nil {
		fmt.Fprintf(os.Stderr, "kev-poller: prune: %v\n", err)
	}
	fmt.Printf("catalog %s: %d entries, sha256 %s\n", out.State.CatalogVersion, out.State.Count, out.State.SHA256)
	switch {
	case out.NotModified:
		fmt.Println("unchanged since the last pull")
	case out.Bootstrap:
		fmt.Printf("first catalog stored in %s (baseline, no delta)\n", cfg.stateDir)
	default:
		fmt.Printf("%d added, %d removed\n", len(out.Delta.Added), len(out.Delta.Removed))
		for _, v := range out.Delta.Added {
			tag := ""
			if cats := stack.Classify(v); len(cats) > 0 {
				tag = "  [STACK: " + strings.Join(cats, ", ") + "]"
			}
			fmt.Printf("  + %s %s %s%s\n", v.CVEID, v.VendorProject, v.Product, tag)
		}
		for _, id := range out.Delta.Removed {
			fmt.Printf("  - %s\n", id)
		}
	}
	return 0
}

type pollMetrics struct {
	reg         *metrics.Registry
	success     *metrics.Counter
	failure     *metrics.Counter
	older       *metrics.Counter
	shrunk      *metrics.Counter
	lastPull    *metrics.Gauge
	lastSuccess *metrics.Gauge
	count       *metrics.Gauge
	delta       *metrics.Gauge
	relevant    *metrics.Gauge
	relAdded    *metrics.Counter
}

func newPollMetrics() *pollMetrics {
	m := &pollMetrics{
		reg:         metrics.NewRegistry(),
		success:     metrics.NewCounter("unheaded_kev_pull_success_total", "Pulls that ended with a valid catalog stored or confirmed unchanged", nil),
		failure:     metrics.NewCounter("unheaded_kev_pull_failure_total", "Pulls that failed (network, HTTP status, validation, storage)", nil),
		older:       metrics.NewCounter("unheaded_kev_older_refused_total", "Pulls whose catalog was older than the stored one, which was kept; also counted as failures", nil),
		shrunk:      metrics.NewCounter("unheaded_kev_shrunk_refused_total", "Pulls whose catalog had far fewer entries than the stored one, which was kept; also counted as failures", nil),
		lastPull:    metrics.NewGauge("unheaded_kev_last_pull_timestamp_seconds", "Unix time of the last pull attempt", nil),
		lastSuccess: metrics.NewGauge("unheaded_kev_last_success_timestamp_seconds", "Unix time of the last successful pull; alert on its age", nil),
		count:       metrics.NewGauge("unheaded_kev_total_count", "Entries in the stored catalog", nil),
		delta:       metrics.NewGauge("unheaded_kev_delta_count", "CVEs added by the last catalog change", nil),
		relevant:    metrics.NewGauge("unheaded_kev_stack_count", "Entries in the stored catalog that match the stack file", nil),
		relAdded:    metrics.NewCounter("unheaded_kev_stack_added_total", "Added entries that match the stack file, since start", nil),
	}
	for _, c := range []metrics.Collector{m.success, m.failure, m.older, m.shrunk, m.lastPull, m.lastSuccess, m.count, m.delta, m.relevant, m.relAdded} {
		m.reg.MustRegister(c)
	}
	return m
}

// publisher sends one payload to one topic; nil when Wotan is off.
type publisher func(topic string, payload []byte) error

func connectWotan(addr string) (publisher, *wotanClient.Client) {
	if addr == "" {
		return nil, nil
	}
	wotanClient.InitServiceIdentity("kev-poller") // ADR-103 §6: Wotan calls carry kev-poller's service token
	// The process's one client: HTTP to publish, gRPC to stream
	// alerts.critical (ADR-147 Phase 8); WOTAN_GRPC_ADDR, else the --wotan
	// host on 18001.
	httpAddr := strings.TrimPrefix(addr, "http://")
	c, err := wotanClient.NewClientWithGRPC(httpAddr, transport.WotanGRPCAddr(httpAddr, os.Getenv("WOTAN_GRPC_ADDR")))
	if err != nil {
		log.Warn().Err(err).Str("addr", addr).Msg("Wotan unavailable; running without publishing")
		return nil, nil
	}
	// A client must subscribe to a topic before it may publish there.
	var mu sync.Mutex
	joined := map[string]bool{}
	return func(topic string, payload []byte) error {
		mu.Lock()
		defer mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if !joined[topic] {
			if _, err := c.Subscribe(ctx, topic, serviceName); err != nil {
				return fmt.Errorf("join %s: %w", topic, err)
			}
			joined[topic] = true
		}
		return c.Publish(ctx, topic, payload)
	}, c
}

type daemon struct {
	cfg     config
	poller  *kev.Poller
	stack   *kev.Stack // nil: no tagging
	metrics *pollMetrics
	publish publisher
	crit    *critalert.Tracker              // /health's critical_alerts; nil-safe
	auth    func(http.Handler) http.Handler // nil: no auth (loopback only)

	// clock gives the wall clock and the monotonic one, poll makes one pull;
	// run sets the real ones.
	clock func() (time.Time, time.Duration)
	poll  func(context.Context) error

	mu      sync.Mutex
	lastErr string
	nextAt  time.Time
}

// run polls at once, then every interval; after a failure it retries
// sooner, doubling from a minute up to --retry-max. The cap is not the
// interval: a host whose way out is another host's (east's is west) fails all
// night, and used to find the way open only up to four hours after it was.
func (d *daemon) run(ctx context.Context) {
	if d.clock == nil {
		start := time.Now()
		d.clock = func() (time.Time, time.Duration) { return time.Now().Round(0), time.Since(start) }
	}
	if d.poll == nil {
		d.poll = d.pollOnce
	}
	backoff := minBackoff
	for {
		wall, up := d.clock() // before the pull: a step during it counts
		wait := d.cfg.interval
		if err := d.poll(ctx); err != nil {
			wait = backoff // never over retryMax: it is at least minBackoff
			backoff = min(backoff*2, d.cfg.retryMax)
		} else {
			backoff = minBackoff
		}
		d.mu.Lock()
		d.nextAt = time.Now().Add(wait)
		d.mu.Unlock()
		if !d.wait(ctx, wall, up, wait) {
			return
		}
	}
}

// wait returns after dur, or sooner when the wall clock was stepped since
// (wall, up), and false when ctx ends. The last pull is stamped with the wall
// clock. A host whose hardware clock is wrong stamps the first pull after a
// boot hours off, and once the time is set the feed looks that old until the
// next pull: west's did after every night off (six hours, 2026-12).
func (d *daemon) wait(ctx context.Context, wall time.Time, up, dur time.Duration) bool {
	_, from := d.clock()
	for {
		w, m := d.clock()
		if step := w.Sub(wall) - (m - up); step.Abs() >= clockStep {
			log.Info().Dur("step", step).Msg("the clock was set: pulling again, so the last pull has the right time")
			return ctx.Err() == nil
		}
		left := dur - (m - from)
		if left <= 0 {
			return ctx.Err() == nil
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(min(left, clockLook)):
		}
	}
}

func (d *daemon) pollOnce(ctx context.Context) error {
	pctx, cancel := context.WithTimeout(ctx, d.cfg.timeout+10*time.Second)
	defer cancel()
	d.metrics.lastPull.SetToCurrentTime()
	out, err := d.poller.Poll(pctx)
	d.mu.Lock()
	if err != nil {
		d.lastErr = err.Error()
	} else {
		d.lastErr = ""
	}
	d.mu.Unlock()
	if err != nil {
		d.metrics.failure.Inc()
		if errors.Is(err, kev.ErrOlder) {
			d.metrics.older.Inc()
		}
		if errors.Is(err, kev.ErrShrunk) {
			d.metrics.shrunk.Inc()
		}
		log.Warn().Err(err).Msg("pull failed; keeping the last good catalog")
		return err
	}
	d.metrics.success.Inc()
	d.metrics.lastSuccess.SetToCurrentTime()
	d.metrics.count.Set(float64(out.State.Count))
	tagged := d.stack.Relevant(out.Delta.Added)
	for _, t := range tagged {
		log.Warn().Str("cve", t.CVEID).Str("vendor", t.VendorProject).Str("product", t.Product).
			Strs("categories", t.Categories).Str("due", t.DueDate).Msg("KEV entry added for something the Kingdom runs")
	}
	if !out.NotModified {
		d.metrics.delta.Set(float64(len(out.Delta.Added)))
		d.metrics.relAdded.Add(float64(len(tagged)))
		d.setRelevantCount()
		if n, err := d.poller.Store.Prune(d.cfg.keep, time.Now()); err != nil {
			log.Warn().Err(err).Msg("snapshot prune failed")
		} else if n > 0 {
			log.Info().Int("removed", n).Msg("pruned old snapshots")
		}
	}
	log.Info().
		Str("catalog_version", out.State.CatalogVersion).
		Int("count", out.State.Count).
		Bool("unchanged", out.NotModified).
		Bool("bootstrap", out.Bootstrap).
		Int("added", len(out.Delta.Added)).
		Int("removed", len(out.Delta.Removed)).
		Msg("pull ok")
	d.announce(out, len(tagged))
	return nil
}

func (d *daemon) setRelevantCount() {
	if d.stack == nil {
		return
	}
	if c := d.poller.Catalog(); c != nil {
		d.metrics.relevant.Set(float64(len(d.stack.Relevant(c.Vulnerabilities))))
	}
}

// updateMsg is published on every successful pull.
type updateMsg struct {
	Feed           string `json:"feed"`
	Node           string `json:"node"`
	CatalogVersion string `json:"catalog_version"`
	Count          int    `json:"count"`
	SHA256         string `json:"sha256"`
	Changed        bool   `json:"changed"`
	Bootstrap      bool   `json:"bootstrap"`
	Added          int    `json:"added"`
	StackAdded     int    `json:"stack_added"` // of Added, entries matching the stack file
	Removed        int    `json:"removed"`
	Time           int64  `json:"time"` // Unix ms
}

// deltaMsg carries part of a delta. A catalog change can add hundreds of
// entries (CISA's backfills); Wotan bodies are capped at 1 MB, so the delta
// goes out in chunks of deltaChunk entries, Removed in the first.
type deltaMsg struct {
	Feed           string       `json:"feed"`
	Node           string       `json:"node"`
	CatalogVersion string       `json:"catalog_version"`
	Chunk          int          `json:"chunk"`  // 1-based
	Chunks         int          `json:"chunks"` // total
	Added          []kev.Tagged `json:"added"`  // categories set where the stack file matches
	Removed        []string     `json:"removed,omitempty"`
	Time           int64        `json:"time"`
}

const deltaChunk = 50

func deltaMessages(node string, stack *kev.Stack, out kev.Outcome, now time.Time) []deltaMsg {
	if out.Delta.Empty() {
		return nil
	}
	n := (len(out.Delta.Added) + deltaChunk - 1) / deltaChunk
	if n == 0 {
		n = 1
	}
	msgs := make([]deltaMsg, 0, n)
	for i := 0; i < n; i++ {
		lo, hi := i*deltaChunk, min((i+1)*deltaChunk, len(out.Delta.Added))
		m := deltaMsg{
			Feed: "cisa-kev", Node: node, CatalogVersion: out.State.CatalogVersion,
			Chunk: i + 1, Chunks: n, Added: []kev.Tagged{}, Time: now.UnixMilli(),
		}
		for _, v := range out.Delta.Added[lo:hi] {
			m.Added = append(m.Added, kev.Tagged{Vulnerability: v, Categories: stack.Classify(v)})
		}
		if i == 0 {
			m.Removed = out.Delta.Removed
		}
		msgs = append(msgs, m)
	}
	return msgs
}

func (d *daemon) announce(out kev.Outcome, stackAdded int) {
	if d.publish == nil {
		return
	}
	now := time.Now()
	send := func(topic string, v any) {
		b, err := json.Marshal(v)
		if err == nil {
			err = d.publish(topic, b)
		}
		if err != nil {
			log.Warn().Err(err).Str("topic", topic).Msg("publish failed")
		}
	}
	send(topicUpdates, updateMsg{
		Feed: "cisa-kev", Node: d.cfg.node, CatalogVersion: out.State.CatalogVersion,
		Count: out.State.Count, SHA256: out.State.SHA256, Changed: !out.NotModified,
		Bootstrap: out.Bootstrap, Added: len(out.Delta.Added), StackAdded: stackAdded,
		Removed: len(out.Delta.Removed), Time: now.UnixMilli(),
	})
	for _, m := range deltaMessages(d.cfg.node, d.stack, out, now) {
		send(topicDelta, m)
	}
}

func (d *daemon) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", httputil.ProbeMethods(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		httputil.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "service": "kev-poller", "critical_alerts": d.crit.Health()})
	}))
	// Ready once a valid catalog is on disk, pulled now or loaded at start:
	// consumers read latest.json, not this process.
	mux.HandleFunc("/ready", httputil.ProbeMethods(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if d.poller.Current() == nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = fmt.Fprint(w, `{"status":"not_ready","reason":"no valid catalog stored yet"}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"status":"ready"}`)
	}))
	mux.Handle("/metrics", metrics.HandlerFor(d.metrics.reg, metrics.DefaultRegistry))
	mux.HandleFunc("GET /api/v1/kev", func(w http.ResponseWriter, _ *http.Request) {
		d.mu.Lock()
		resp := struct {
			Catalog   *kev.State `json:"catalog"`
			LastError string     `json:"last_error,omitempty"`
			NextPull  time.Time  `json:"next_pull,omitzero"`
			Interval  string     `json:"interval"`
		}{d.poller.Current(), d.lastErr, d.nextAt, d.cfg.interval.String()}
		d.mu.Unlock()
		httputil.WriteJSON(w, http.StatusOK, resp)
	})
	return httputil.SecurityHeaders(httputil.NewServiceMetrics(serviceName).Instrument(mux, auth.WrapHandler(mux, d.auth)))
}

// runReport prints a threat-register refresh entry (markdown) from the
// stored catalog; it does not pull.
func runReport(args []string, w io.Writer) int {
	fs := flag.NewFlagSet("kev-poller report", flag.ContinueOnError)
	since := fs.String("since", "", "count entries added on or after this date (YYYY-MM-DD); required")
	stateDir := fs.String("state-dir", envOr("KEV_OUTPUT_PATH", "/var/lib/unheaded/threat-feeds/cisa-kev"), "where latest.json is")
	stackPath := fs.String("stack", envOr("KEV_STACK", "config/kev-poller/stack.yaml"), "stack file; empty to skip matching")
	recent := fs.Int("recent", 15, "how many other new entries to list")
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		return cmdline.HandleParseError(err, fs, cmdline.Spec{Name: "kev-poller report", Purpose: "Print a threat-register refresh entry (markdown) from the stored catalog; does not pull."}, args, w, os.Stderr)
	}
	if _, err := time.Parse("2006-01-02", *since); err != nil {
		fmt.Fprintln(os.Stderr, "kev-poller report: --since YYYY-MM-DD is required")
		return 2
	}
	c, st, err := kev.Store{Dir: *stateDir}.Load()
	if err != nil || c == nil {
		fmt.Fprintf(os.Stderr, "kev-poller report: no usable catalog in %s (%v); pull one with --once\n", *stateDir, err)
		return 1
	}
	var stack *kev.Stack
	if *stackPath != "" {
		if stack, err = kev.LoadStack(*stackPath); err != nil {
			fmt.Fprintf(os.Stderr, "kev-poller report: %v\n", err)
			return 1
		}
	}
	err = kev.WriteReport(w, c, st, stack, kev.ReportOptions{
		Since: *since, Today: time.Now().UTC().Format("2006-01-02"), StackPath: *stackPath, Recent: *recent,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "kev-poller report: %v\n", err)
		return 1
	}
	return 0
}
