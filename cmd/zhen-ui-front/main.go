// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

// zhen-ui-front terminates TLS for the Zhen web UI and proxies to the
// app's Unix socket (ADR-138). The listener is TLS 1.3 with hybrid ML-KEM
// key exchange only (pkg/tls Strict): a client that offers only classical
// groups fails the handshake. Python's ssl cannot refuse such a client, so
// the app no longer serves TLS and listens on the socket alone.
//
// The app treats every request on the socket as having arrived over this
// listener. That holds because the front has no plaintext mode, refuses to
// start without a certificate and key, and will not use a socket other local
// users can open. No header says "this was TLS": the front adds none, and it
// drops every forwarding header a client sends. The one header it sets is
// the TCP peer's address, which the app's login limiter keys on.
//
// With AUTH_ISSUER_URL set the front also logs people in (login.go, pkg/bff;
// ADR-114 N5): it answers everything under /auth/ itself, keeps the session
// (in the Well with AUTH_SESSION_STORE=well) and names the person to the app
// on each request, in X-Unheaded- headers no client can send. Unset, a login is
// the app's: the Python app has one, cmd/zhen-app has none.
//
// Everything a client sends is hostile: methods are an allowlist, the header
// block and the body are capped, every phase has a deadline, connections are
// counted, and errors to the client say nothing about the host.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	stdlog "log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/rs/zerolog"
	"golang.org/x/sys/unix"

	"unheaded/pkg/bff"
	"unheaded/pkg/cmdline"
	svchttp "unheaded/pkg/httputil"
	"unheaded/pkg/logger"
	"unheaded/pkg/metrics"
	"unheaded/pkg/modules"
	"unheaded/pkg/ports"
	pqtls "unheaded/pkg/tls"
)

const (
	serviceName = "zhen-ui-front"

	defaultSocket   = "/run/unheaded-zhen-ui/app.sock"
	defaultTimeout  = 11 * time.Minute // the app's slowest call, a confirmed runbook, waits 620 s on zhen-agentd
	defaultMaxBody  = 4 << 20
	defaultMaxConns = 256

	minTimeout  = time.Second
	maxTimeout  = time.Hour
	maxMaxBody  = 64 << 20
	maxMaxConns = 65536
	// maxSocketPath keeps the path inside sockaddr_un's 108 bytes.
	maxSocketPath = 100

	maxHeaderBytes    = 32 << 10
	readHeaderTimeout = 5 * time.Second // also bounds the TLS handshake
	readTimeout       = 60 * time.Second
	idleTimeout       = 60 * time.Second
	writeSlack        = 30 * time.Second
	dialTimeout       = 5 * time.Second
	probeTimeout      = time.Second
	shutdownGrace     = 10 * time.Second
	opsRetry          = 30 * time.Second

	// clientAddrHeader carries the TCP peer's address to the app. A client's
	// own copy never passes (untrustedHeader).
	clientAddrHeader = "X-Unheaded-Client-Addr"

	// navPolicy is the Content-Security-Policy on the menu script, the one
	// browser-facing response the front writes itself: nothing is allowed
	// if it is ever opened as a document. The app sets the pages' policy.
	navPolicy = "default-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

	// upstreamHost fills the URL the transport needs; the dialer ignores it
	// and the app never sees it (Host is the client's).
	upstreamHost = "zhen-ui.invalid"

	// errorLogBurst is how many lines a minute net/http's own complaints
	// (failed handshakes, mostly) and upstream failures may each log.
	errorLogBurst = 10
)

// Values of unheaded_zhen_ui_front_tls_client_hellos_total{kex}.
const (
	kexHybrid    = "hybrid"
	kexClassical = "classical"
)

// Values of unheaded_zhen_ui_front_upstream_errors_total{reason}.
const (
	reasonSocket   = "socket"         // missing, not a socket, or open to other users
	reasonDial     = "dial"           // nobody listening
	reasonTimeout  = "timeout"        // the app did not answer in --timeout
	reasonBody     = "body_too_large" // the body passed --max-body mid-stream
	reasonCanceled = "client_gone"    // the client left first
	reasonOther    = "other"
)

var upstreamReasons = []string{reasonSocket, reasonDial, reasonTimeout, reasonBody, reasonCanceled, reasonOther}

// allowedMethods is what the app's routes use, plus the rest of the ordinary
// set. CONNECT, TRACE and extension methods never reach it.
var allowedMethods = []string{
	http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut,
	http.MethodPatch, http.MethodDelete, http.MethodOptions,
}

var frontSpec = cmdline.Spec{
	Name:    serviceName,
	Purpose: "Terminate hybrid-only TLS 1.3 for the Zhen web UI and proxy to its Unix socket (ADR-138).",
	Examples: []string{
		"zhen-ui-front --listen 127.0.0.1:20103 --socket /run/unheaded-zhen-ui/app.sock",
	},
	Details: "The certificate and key are the files UNHEADED_TLS_CERT and UNHEADED_TLS_KEY_FILE name; without both the\n" +
		"front refuses to start. There is no plaintext mode, and UNHEADED_TLS_PROFILE is not read: key exchange is\n" +
		"hybrid ML-KEM only, so a client without it fails the handshake. The socket must not be open to other users.\n" +
		"Forwarding headers from clients are dropped; the app gets the TCP peer in X-Unheaded-Client-Addr.\n" +
		"The app's own /ready and /metrics are 404 on --listen; --metrics serves them as /app/ready and /app/metrics.\n" +
		"With AUTH_ISSUER_URL set the front logs people in itself (the routes under /auth/, as the other login\n" +
		"fronts; AUTH_SESSION_STORE=well keeps sessions in the Well) and names the person to the app in\n" +
		"X-Unheaded-User, X-Unheaded-Roles and X-Unheaded-Act-Token, the last signed with AUTH_KEY_FILE. It logs\n" +
		"nobody in until zhen-agentd (ZHEN_AGENTD_URL) answers that it takes this front's word for a person.",
}

type config struct {
	listens  []netip.AddrPort
	metrics  netip.AddrPort
	socket   string
	timeout  time.Duration
	maxBody  int64
	maxConns int
}

// repeated is a flag that may be given more than once.
type repeated []string

func (r *repeated) String() string { return strings.Join(*r, ",") }

func (r *repeated) Set(v string) error {
	*r = append(*r, v)
	return nil
}

func parseFlags(args []string, stdout, stderr io.Writer) (config, error) {
	var (
		listens repeated
		metric  string
		c       config
	)
	defaultListen := netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), ports.ZhenWebUI).String()
	defaultMetrics := netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), ports.ZhenUIFrontMetrics).String()
	fs := flag.NewFlagSet(serviceName, flag.ContinueOnError)
	fs.Var(&listens, "listen", "IP:PORT to serve TLS on, repeatable; no wildcard address (default "+defaultListen+")")
	fs.StringVar(&metric, "metrics", defaultMetrics, "loopback IP:PORT for /metrics, /health and /ready, and the app's /app/metrics and /app/ready, plain HTTP")
	fs.StringVar(&c.socket, "socket", defaultSocket, "the app's Unix socket")
	fs.DurationVar(&c.timeout, "timeout", defaultTimeout, "time the app has to start answering a request")
	fs.Int64Var(&c.maxBody, "max-body", defaultMaxBody, "request body cap in bytes")
	fs.IntVar(&c.maxConns, "max-conns", defaultMaxConns, "client connections at once, across every listener")
	if err := cmdline.ParseFlags(fs, frontSpec, args, stdout, stderr); err != nil {
		return c, err
	}
	if len(listens) == 0 {
		listens = repeated{defaultListen}
	}
	// The module bind rule (ADR-149): off loopback, only a private address
	// on this host's allowlist, never a global one.
	allow, err := modules.ParseBindAllow(os.Getenv(modules.EnvBindAllow))
	if err != nil {
		return c, err
	}
	for _, l := range listens {
		a, err := parseBindAddr(l)
		if err != nil {
			return c, fmt.Errorf("--listen %s: %w", l, err)
		}
		if err := modules.CheckBind(a.String(), allow); err != nil {
			return c, fmt.Errorf("--listen %w (ADR-149: a module listens on loopback or an allowlisted private address)", err)
		}
		if slices.Contains(c.listens, a) {
			return c, fmt.Errorf("--listen %s is given twice", l)
		}
		c.listens = append(c.listens, a)
	}
	m, err := parseBindAddr(metric)
	if err != nil {
		return c, fmt.Errorf("--metrics %s: %w", metric, err)
	}
	if !m.Addr().IsLoopback() {
		return c, fmt.Errorf("--metrics %s: plain HTTP stays on loopback", metric)
	}
	if m.Port() != 0 && slices.Contains(c.listens, m) {
		return c, fmt.Errorf("--metrics %s is also a --listen address", metric)
	}
	c.metrics = m
	// A path with "..", "." or doubled slashes names somewhere other than it
	// reads; refuse it instead of quietly using the cleaned one.
	given := c.socket
	c.socket = filepath.Clean(given)
	switch {
	case !filepath.IsAbs(given):
		return c, fmt.Errorf("--socket %q must be an absolute path", given)
	case c.socket != given:
		return c, fmt.Errorf("--socket %q is not a clean path", given)
	case len(c.socket) > maxSocketPath:
		return c, fmt.Errorf("--socket path is too long (%d bytes; a Unix socket address holds about %d)", len(c.socket), maxSocketPath)
	case c.timeout < minTimeout || c.timeout > maxTimeout:
		return c, fmt.Errorf("--timeout must be %s..%s", minTimeout, maxTimeout)
	case c.maxBody < 1 || c.maxBody > maxMaxBody:
		return c, fmt.Errorf("--max-body must be 1..%d", maxMaxBody)
	case c.maxConns < 1 || c.maxConns > maxMaxConns:
		return c, fmt.Errorf("--max-conns must be 1..%d", maxMaxConns)
	case c.maxConns < len(c.listens):
		// Each listener holds a place while it waits for a client.
		return c, fmt.Errorf("--max-conns %d is less than one for each of %d listeners; the last would serve nobody", c.maxConns, len(c.listens))
	}
	return c, nil
}

// parseBindAddr reads IP:PORT. A literal address only, so nothing resolves
// names at start, and never a wildcard: which interfaces serve the UI is a
// decision.
func parseBindAddr(s string) (netip.AddrPort, error) {
	addr, err := netip.ParseAddrPort(s)
	if err != nil {
		return netip.AddrPort{}, err
	}
	if addr.Addr().IsUnspecified() {
		return netip.AddrPort{}, errors.New("a wildcard address is refused; name the interface's address")
	}
	return addr, nil
}

// loadTLS builds the listener's TLS config from the files the environment
// names. It reads no switch that could turn TLS off or widen key exchange:
// UNHEADED_TLS_ENABLED, UNHEADED_TLS_PROFILE and the mTLS variables other
// services honour do nothing here. No client certificate is asked for; the
// client is a browser and the login (the app's, or the front's own) is the
// identity.
func loadTLS(getenv func(string) string) (*tls.Config, error) {
	certFile := strings.TrimSpace(getenv(pqtls.EnvCert))
	keyFile := strings.TrimSpace(getenv(pqtls.EnvKeyFile))
	switch {
	case certFile == "":
		return nil, fmt.Errorf("%s is not set: the front serves TLS only and has no plaintext mode", pqtls.EnvCert)
	case keyFile == "":
		return nil, fmt.Errorf("%s is not set: the front serves TLS only and has no plaintext mode", pqtls.EnvKeyFile)
	case !filepath.IsAbs(certFile) || !filepath.IsAbs(keyFile):
		return nil, fmt.Errorf("%s and %s must be absolute paths", pqtls.EnvCert, pqtls.EnvKeyFile)
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("certificate (%s, %s): %w", pqtls.EnvCert, pqtls.EnvKeyFile, err)
	}
	// The Browser profile (ADR-159 ruling 2): browsers offer X25519MLKEM768
	// and no ML-KEM-1024 group yet; a classical-only client is refused.
	return pqtls.ApplyBrowser(&tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS13,
		NextProtos:   []string{"http/1.1"},
	}), nil
}

type frontMetrics struct {
	reg            *metrics.Registry
	hellos         *metrics.CounterVec
	upstreamErrors *metrics.CounterVec
	connections    *metrics.Gauge
}

func newMetrics() *frontMetrics {
	m := &frontMetrics{
		reg:            metrics.NewRegistry(),
		hellos:         metrics.NewCounterVec("unheaded_zhen_ui_front_tls_client_hellos_total", "TLS ClientHellos by the key exchange offered. A classical one is refused.", nil, []string{"kex"}),
		upstreamErrors: metrics.NewCounterVec("unheaded_zhen_ui_front_upstream_errors_total", "Requests the app's socket did not answer, by reason.", nil, []string{"reason"}),
		connections:    metrics.NewGauge("unheaded_zhen_ui_front_connections", "Client connections open now.", nil),
	}
	m.reg.MustRegister(m.hellos)
	m.reg.MustRegister(m.upstreamErrors)
	m.reg.MustRegister(m.connections)
	for _, k := range []string{kexHybrid, kexClassical} {
		m.hellos.WithLabelValues(k).Add(0)
	}
	for _, r := range upstreamReasons {
		m.upstreamErrors.WithLabelValues(r).Add(0)
	}
	return m
}

type front struct {
	cfg       config
	log       zerolog.Logger
	quiet     zerolog.Logger // burst-limited: one line per failure would follow a flood
	m         *frontMetrics
	transport *http.Transport
	probes    *http.Transport // the front's own questions: they wait for no request's connection
	slots     chan struct{}
	// login is the front's own login; nil: a login is the app's, if it has one.
	login *login
	// proxies are the proxies this host declares (HTTP_TRUSTED_PROXIES).
	proxies svchttp.Proxies
}

func newFront(cfg config, log zerolog.Logger) *front {
	f := &front{
		cfg:   cfg,
		log:   log,
		quiet: log.Sample(&zerolog.BurstSampler{Burst: errorLogBurst, Period: time.Minute}),
		m:     newMetrics(),
		slots: make(chan struct{}, cfg.maxConns),
	}
	f.transport = &http.Transport{
		Proxy:                 nil, // never the environment's proxy
		DialContext:           f.dialApp,
		DisableCompression:    true,
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   16,
		MaxConnsPerHost:       cfg.maxConns,
		IdleConnTimeout:       30 * time.Second,
		ResponseHeaderTimeout: cfg.timeout,
		ExpectContinueTimeout: time.Second,
	}
	f.probes = &http.Transport{DialContext: f.dialApp, DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: maxHeaderBytes}
	return f
}

// errSocket marks a socket the front will not use.
var errSocket = errors.New("app socket refused")

// checkSocket refuses a path that is not a socket, or one that other local
// users can open: such a socket would let them reach the app without TLS and
// name any client address.
func (f *front) checkSocket() error {
	// Looked up as one name inside its opened directory, never by walking
	// the path again.
	dir, err := os.OpenRoot(filepath.Dir(f.cfg.socket))
	if err != nil {
		return fmt.Errorf("%w: %w", errSocket, err)
	}
	defer func() { _ = dir.Close() }()
	fi, err := dir.Lstat(filepath.Base(f.cfg.socket))
	if err != nil {
		return fmt.Errorf("%w: %w", errSocket, err)
	}
	if fi.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("%w: %s is not a socket", errSocket, f.cfg.socket)
	}
	if perm := fi.Mode().Perm(); perm&0o007 != 0 {
		return fmt.Errorf("%w: %s is mode %04o, open to other users", errSocket, f.cfg.socket, perm)
	}
	return nil
}

func (f *front) dialApp(ctx context.Context, _, _ string) (net.Conn, error) {
	if err := f.checkSocket(); err != nil {
		return nil, err
	}
	d := net.Dialer{Timeout: dialTimeout}
	return d.DialContext(ctx, "unix", f.cfg.socket)
}

// untrustedHeader reports whether a request header is one a client must not
// be able to hand the app: anything that states where the request came from,
// how it arrived, or what it was before a proxy rewrote it; the front's own
// X-Unheaded- names; and Upgrade, which would turn the proxy into a pipe.
// Underscores count as hyphens, since WSGI servers fold the two together.
func untrustedHeader(name string) bool {
	n := strings.ReplaceAll(strings.ToLower(name), "_", "-")
	switch n {
	case "forwarded", "x-real-ip", "x-client-ip", "x-cluster-client-ip", "true-client-ip",
		"x-https", "x-scheme", "x-url-scheme", "front-end-https",
		"x-original-url", "x-rewrite-url", "x-original-host", "x-host", "upgrade":
		return true
	}
	return strings.HasPrefix(n, "x-forwarded") || strings.HasPrefix(n, "x-unheaded-")
}

// clientAddr is the address in a TCP peer's "IP:PORT", without zone or
// IPv4-mapped form, or "" when it is not one.
func clientAddr(remote string) string {
	ap, err := netip.ParseAddrPort(remote)
	if err != nil {
		return ""
	}
	return ap.Addr().Unmap().WithZone("").String()
}

// bodyState records that a request's body passed the cap while the proxy
// was sending it, so the error handler can say 413.
type bodyState struct{ tooLarge atomic.Bool }

type bodyStateKey struct{}

type cappedBody struct {
	io.ReadCloser
	state *bodyState
}

func (b cappedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		b.state.tooLarge.Store(true)
	}
	return n, err
}

// handler is what the TLS listener serves: checks, then the proxy.
func (f *front) handler() http.Handler {
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = upstreamHost
			// The app compares Host with Origin (CSRF) and with its allowlist.
			pr.Out.Host = pr.In.Host
			for name := range pr.Out.Header {
				if untrustedHeader(name) {
					delete(pr.Out.Header, name)
				}
			}
			if addr := clientAddr(pr.In.RemoteAddr); addr != "" {
				pr.Out.Header[clientAddrHeader] = []string{addr}
			}
			if f.login != nil {
				// Who is logged in, by the front's word alone: the loop
				// above removed whatever the client sent under these names.
				setForwarded(pr.Out, pr.In.Context())
				dropCookie(pr.Out.Header, f.login.b.CookieName())
			}
		},
		Transport: f.transport,
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Del("Server") // the app's server and Python versions
			return nil
		},
		ErrorHandler: f.upstreamError,
		ErrorLog:     stdlog.New(newErrorLogWriter(f.log), "", 0),
	}
	checked := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !slices.Contains(allowedMethods, r.Method) {
			w.Header().Set("Allow", strings.Join(allowedMethods, ", "))
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if r.ContentLength > f.cfg.maxBody {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		// Before the proxy looks: it would honour Upgrade.
		for name := range r.Header {
			if untrustedHeader(name) {
				delete(r.Header, name)
			}
		}
		ctx := r.Context()
		if f.login != nil {
			who, err := f.login.identify(r)
			switch {
			case errors.Is(err, errNeedsRequestedWith):
				refuse(w, http.StatusForbidden, err.Error())
				return
			case err != nil:
				f.quiet.Error().Err(err).Msg("a session's person cannot be named to the app; request refused")
				refuse(w, http.StatusInternalServerError, "this login cannot be forwarded")
				return
			}
			ctx = withForwarded(ctx, who)
		}
		state := &bodyState{}
		r.Body = cappedBody{ReadCloser: http.MaxBytesReader(w, r.Body, f.cfg.maxBody), state: state}
		proxy.ServeHTTP(w, r.WithContext(context.WithValue(ctx, bodyStateKey{}, state)))
	})
	// The Kingdom menu (pkg/bff) is the front's own: the app behind it has
	// no copy, and the page loads it from this origin like every other app.
	served := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/auth/nav.js" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			// The app sends its own headers with everything it serves
			// (raft/zhen_app.py _security_headers). This is the one response
			// the front writes for a browser: a script the page's policy
			// lets run, so it must be taken as a script and nothing else.
			h := w.Header()
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("Content-Security-Policy", navPolicy)
			bff.ServeNavJS(w, r)
			return
		}
		if isAppProbe(r.URL.Path) {
			refuse(w, http.StatusNotFound, "not_found")
			return
		}
		// The front's own login owns /auth and everything under it,
		// however the path is spelled: none of it is proxied.
		if f.login != nil && ownsPath(r.URL.Path) {
			f.login.serveAuth(w, r)
			return
		}
		// The app's own login. Asked here and not of the app: what tells of
		// the proxy is taken off before the app sees the request.
		if f.login == nil && changesLogin(r) {
			if from := svchttp.ClientAddr(r, f.proxies); from.ThroughUnknownProxy() {
				f.quiet.Warn().Str("source", from.Peer).EmbedObject(from).EmbedObject(svchttp.Answer(http.StatusForbidden)).
					Msg("sign-in refused: it came through a proxy that is not in " + svchttp.EnvTrustedProxies)
				w.Header().Set("X-Content-Type-Options", "nosniff")
				svchttp.WriteJSON(w, http.StatusForbidden, map[string]string{"error": "unknown_proxy", "message": svchttp.UnknownProxyMessage})
				return
			}
		}
		checked.ServeHTTP(w, r)
	})
	// The mux is only the label source: one pattern each, so one path series.
	mux := http.NewServeMux()
	mux.HandleFunc("GET /auth/nav.js", bff.ServeNavJS)
	if f.login != nil {
		mux.Handle("/auth/", checked)
	}
	mux.Handle("/", checked)
	return svchttp.NewServiceMetrics(serviceName).Instrument(mux, served)
}

// changesLogin reports whether r may sign somebody in at the app: anything but
// a read under /auth, however the path is spelled. A logout is always taken.
func changesLogin(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	return ownsPath(r.URL.Path) && path.Clean("/"+r.URL.Path) != "/auth/logout"
}

// refuse answers a request the front will not proxy, in the app's JSON shape.
func refuse(w http.ResponseWriter, status int, msg string) {
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	svchttp.WriteJSON(w, status, map[string]string{"error": msg})
}

// upstreamError answers for a request the app did not. The client learns the
// class of failure and nothing about the host.
func (f *front) upstreamError(w http.ResponseWriter, r *http.Request, err error) {
	reason, status, text := reasonOther, http.StatusBadGateway, "bad gateway"
	var netErr net.Error
	state, _ := r.Context().Value(bodyStateKey{}).(*bodyState)
	switch {
	case state != nil && state.tooLarge.Load():
		reason, status, text = reasonBody, http.StatusRequestEntityTooLarge, "request body too large"
	case errors.Is(err, errSocket):
		reason = reasonSocket
	case errors.Is(err, context.Canceled):
		reason = reasonCanceled
	case errors.As(err, &netErr) && netErr.Timeout(), errors.Is(err, context.DeadlineExceeded):
		reason, status, text = reasonTimeout, http.StatusGatewayTimeout, "gateway timeout"
	default:
		var opErr *net.OpError
		if errors.As(err, &opErr) && opErr.Op == "dial" {
			reason = reasonDial
		}
	}
	f.m.upstreamErrors.WithLabelValues(reason).Inc()
	came := svchttp.Answer(status)
	f.quiet.WithLevel(came.Level()).Err(err).Str("reason", reason).EmbedObject(came).Msg("the app did not answer")
	http.Error(w, text, status)
}

// countHello records what each ClientHello offers, so a refused classical
// client shows on a graph instead of only as a handshake error.
func (f *front) countHello(hello *tls.ClientHelloInfo) (*tls.Config, error) {
	kex := kexClassical
	if slices.ContainsFunc(hello.SupportedCurves, pqtls.IsHybrid) {
		kex = kexHybrid
	}
	f.m.hellos.WithLabelValues(kex).Inc()
	return nil, nil
}

// server is the TLS listener's http.Server: HTTP/1.1 only, a deadline on
// every phase.
func (f *front) server(tlsCfg *tls.Config) *http.Server {
	cfg := tlsCfg.Clone()
	cfg.GetConfigForClient = f.countHello
	h1 := new(http.Protocols)
	h1.SetHTTP1(true)
	return &http.Server{
		Handler:           f.handler(),
		TLSConfig:         cfg,
		Protocols:         h1,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      f.cfg.timeout + writeSlack,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		ErrorLog:          stdlog.New(newErrorLogWriter(f.log), "", 0),
	}
}

// limit caps the connections served at once at --max-conns, across every
// listener. Past it, clients wait in the kernel's queue.
func (f *front) limit(ln net.Listener) net.Listener {
	return &limitListener{Listener: ln, front: f, done: make(chan struct{})}
}

type limitListener struct {
	net.Listener
	front *front
	done  chan struct{}
	once  sync.Once
}

func (l *limitListener) Accept() (net.Conn, error) {
	select {
	case l.front.slots <- struct{}{}:
	case <-l.done:
		return nil, net.ErrClosed
	}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.front.slots
		return nil, err
	}
	l.front.m.connections.Inc()
	return &limitConn{Conn: c, release: sync.OnceFunc(func() {
		<-l.front.slots
		l.front.m.connections.Dec()
	})}, nil
}

func (l *limitListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return l.Listener.Close()
}

type limitConn struct {
	net.Conn
	release func()
}

func (c *limitConn) Close() error {
	err := c.Conn.Close()
	c.release()
	return err
}

// errorLogWriter turns net/http's log lines into structured ones, at most
// errorLogBurst a minute: a scanner must not be able to fill the journal.
type errorLogWriter struct{ log zerolog.Logger }

func newErrorLogWriter(log zerolog.Logger) io.Writer {
	return errorLogWriter{log: log.Sample(&zerolog.BurstSampler{Burst: errorLogBurst, Period: time.Minute})}
}

func (w errorLogWriter) Write(p []byte) (int, error) {
	// Cut: a failed handshake's line holds text of the caller's certificate.
	w.log.Warn().Str("source", "net/http").Msg(strings.TrimRight(string(p[:min(len(p), 4096)]), "\n"))
	return len(p), nil
}

// ready reports whether the app's socket is one the front will use and
// something accepts on it. It sends the app nothing.
func (f *front) ready(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	conn, err := f.dialApp(ctx, "", "")
	if err != nil {
		return err
	}
	return conn.Close()
}

// opsHandler is the loopback listener: health, readiness and metrics, the
// front's own and, under /app/, the app's. Nothing else of the app is here.
func (f *front) opsHandler() http.Handler {
	answer := func(w http.ResponseWriter, status int, state string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, "{\"status\":%q}\n", state)
	}
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", metrics.HandlerFor(f.m.reg, metrics.DefaultRegistry))
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, http.StatusOK, "healthy")
	})
	mux.HandleFunc("GET /ready", func(w http.ResponseWriter, r *http.Request) {
		if err := f.ready(r.Context()); err != nil {
			answer(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		answer(w, http.StatusOK, "ready")
	})
	mux.Handle("GET /app/ready", f.appProbe("/ready", "application/json", http.StatusOK, http.StatusServiceUnavailable))
	mux.Handle("GET /app/metrics", f.appProbe("/metrics", "text/plain; version=0.0.4; charset=utf-8", http.StatusOK))
	return mux
}

// serveOps keeps the loopback listener up. A failure here is logged and
// retried, never fatal: the UI matters more than the graph of it.
func (f *front) serveOps(ctx context.Context) {
	srv := &http.Server{
		Handler:           f.opsHandler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 16,
	}
	stop := context.AfterFunc(ctx, func() { _ = srv.Close() })
	defer stop()
	for {
		l, err := new(net.ListenConfig).Listen(ctx, "tcp", f.cfg.metrics.String())
		if err == nil {
			err = srv.Serve(l)
		}
		if ctx.Err() != nil || errors.Is(err, http.ErrServerClosed) {
			return
		}
		f.log.Error().Err(err).Stringer("addr", f.cfg.metrics).Msg("metrics listener down; retrying")
		select {
		case <-ctx.Done():
			return
		case <-time.After(opsRetry):
		}
	}
}

func run(ctx context.Context, cfg config, log zerolog.Logger) error {
	tlsCfg, err := loadTLS(os.Getenv)
	if err != nil {
		return err
	}
	// Before any listener: a front that came up without the login it was
	// told to do would hand every request to an app that expects it to.
	lg, err := loginFromEnv()
	if err != nil {
		return fmt.Errorf("login: %w", err)
	}
	defer lg.close()
	f := newFront(cfg, log)
	f.login = lg
	if f.proxies, err = svchttp.ProxiesFromEnv(); err != nil {
		return err
	}
	if lg != nil {
		lg.warn = func(err error) {
			f.quiet.Warn().Err(err).Msg("zhen-agentd has not confirmed that it takes this front's word for a person; nobody is logged in or named to the app")
		}
		lg.proof.late = func(err error, until time.Time) {
			f.quiet.Warn().Err(err).Time("until", until).Msg("zhen-agentd does not say again that it takes this front's word for a person; its last yes holds until then")
		}
	}
	var lns []net.Listener
	for _, a := range cfg.listens {
		ln, err := listenFront(ctx, a)
		if err != nil {
			for _, open := range lns {
				_ = open.Close()
			}
			return fmt.Errorf("listen %s: %w", a, err)
		}
		if !a.Addr().IsLoopback() && !onThisHost(a.Addr()) {
			log.Warn().Stringer("addr", a).
				Msg("listen address is not on this host yet; bound with FREEBIND, it serves when the address arrives")
		}
		lns = append(lns, f.limit(ln))
	}
	if err := f.checkSocket(); err != nil {
		log.Warn().Err(err).Msg("the app's socket is not usable yet; requests get 502 until it is")
	}
	srv := f.server(tlsCfg)
	go f.serveOps(ctx)
	failed := make(chan error, len(lns))
	for _, ln := range lns {
		go func() { failed <- pqtls.Serve(srv, ln) }() // this package's listener: a 1024-capable client gets a 1024 group
	}
	log.Info().Str("version", frontSpec.VersionString()).Strs("listen", addrStrings(cfg.listens)).
		Str("socket", cfg.socket).Stringer("metrics", cfg.metrics).Bool("login", lg != nil).
		Msg("serving TLS 1.3, post-quantum key exchange only")
	switch {
	case lg == nil:
		log.Info().Msg("no AUTH_ISSUER_URL: this front logs nobody in; the Python app behind one does it itself, zhen-app has no login and answers 401")
	case lg.unconfirmed != nil:
		log.Warn().Err(lg.unconfirmed).Str("whoami", lg.proof.whoami).
			Msg("zhen-agentd has not confirmed that it takes this front's word for a person; nobody is logged in until it does (asked again on the next request)")
	default:
		log.Info().Str("whoami", lg.proof.whoami).Str("asked_as", proofSubject).
			Msg("zhen-agentd confirms it takes this front's word for a person")
	}

	select {
	case <-ctx.Done():
	case err := <-failed:
		if !errors.Is(err, http.ErrServerClosed) {
			_ = srv.Close()
			return err
		}
	}
	stopCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if err := srv.Shutdown(stopCtx); err != nil {
		_ = srv.Close()
	}
	f.transport.CloseIdleConnections()
	return nil
}

// listenFront binds one --listen address. An address past loopback is bound
// with FREEBIND: a LAN or overlay address can arrive after the unit starts (a
// drop-in adds it, or the link is late at boot), and one missing address must
// not take the loopback listener down with it. The socket then answers from
// the moment the address exists, with no restart. Loopback is bound plainly,
// so a loopback address that cannot be bound still fails the start. FREEBIND
// needs no capability, and SocketBindAllow in the unit is by port and still
// holds.
func listenFront(ctx context.Context, a netip.AddrPort) (net.Listener, error) {
	lc := new(net.ListenConfig)
	if !a.Addr().IsLoopback() {
		v6 := a.Addr().Is6() && !a.Addr().Is4In6()
		lc.Control = func(_, _ string, c syscall.RawConn) error {
			var optErr error
			err := c.Control(func(fd uintptr) {
				if fd > maxFD {
					optErr = fmt.Errorf("file descriptor %d out of range", fd)
					return
				}
				if v6 {
					optErr = unix.SetsockoptInt(int(fd), unix.IPPROTO_IPV6, unix.IPV6_FREEBIND, 1)
				} else {
					optErr = unix.SetsockoptInt(int(fd), unix.IPPROTO_IP, unix.IP_FREEBIND, 1)
				}
			})
			if err != nil {
				return err
			}
			return optErr
		}
	}
	return lc.Listen(ctx, "tcp", a.String())
}

// maxFD bounds the descriptor before it is narrowed to the int setsockopt takes.
const maxFD = 1<<31 - 1

// onThisHost reports whether an interface carries the address. When the
// interfaces cannot be read it answers true: no warning is better than a
// wrong one.
func onThisHost(a netip.Addr) bool {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return true
	}
	a = a.Unmap()
	for _, ia := range addrs {
		p, err := netip.ParsePrefix(ia.String())
		if err == nil && p.Addr().Unmap() == a {
			return true
		}
	}
	return false
}

func addrStrings(addrs []netip.AddrPort) []string {
	out := make([]string, 0, len(addrs))
	for _, a := range addrs {
		out = append(out, a.String())
	}
	return out
}

func main() {
	logger.MustStart(serviceName)
	cfg, err := parseFlags(os.Args[1:], os.Stdout, os.Stderr)
	var exit *cmdline.ExitError
	if errors.As(err, &exit) {
		os.Exit(exit.Code)
	}
	if err != nil {
		os.Exit(cmdline.ReportUsageError(os.Stderr, frontSpec, "%v", err))
	}
	log := zerolog.New(os.Stderr).With().Timestamp().Str("service", serviceName).Logger()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, cfg, log); err != nil {
		log.Error().Err(err).Msg("front stopped")
		os.Exit(1)
	}
}
