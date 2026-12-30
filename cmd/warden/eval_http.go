// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"unheaded/pkg/expectations"
	utls "unheaded/pkg/tls"
)

// What is read of an answer.
const (
	readNothing = iota // a page: the status is all
	readWhy            // /ready: a few bytes of a refusal, for the reason
	readMetrics        // /metrics: the body, up to the cap
)

// fetch is one GET of a cycle. Rows that ask the same thing share it.
type fetch struct {
	url, tlsName string
	read         int
}

// httpAnswer is what came back. Nothing of it reaches a reason unreduced, and
// no body outlives its request: of a /metrics only the series a row reads
// are kept, so a cycle holds no more than --probes bodies at a time.
type httpAnswer struct {
	status   int
	why      []byte   // /ready: the first bytes of a refusal
	samples  []sample // /metrics: the series asked for
	rejected int      // /metrics: lines that are no samples
	over     bool     // /metrics: the body is longer than the cap, or did not end under it
	err      string   // no usable answer: one of the warden's own sentences
	cut      bool     // not asked, or not answered before the cycle's time was spent
}

// The bounds of an answer that are not a host's to tune: a status line and
// headers past 64 KiB are no answer, and a refusal's first kilobyte holds
// its reason.
const (
	maxHeader = 64 << 10
	maxWhy    = 1 << 10
	maxBody   = 64 // characters of a refusal that reach a reason
)

// fetcher makes the warden's requests: to its own host only, with the
// deployment CA only, without a credential but the warden's own certificate,
// and without following anyone.
type fetcher struct {
	cfg  config
	pool *x509.CertPool
	cert []tls.Certificate // what the warden shows a listener that asks: at most one

	mu         sync.Mutex
	transports map[string]*http.Transport
}

var errNotLocal = errors.New("the address is not this host's")

// newFetcher reads the deployment CA, if one is set.
func newFetcher(cfg config) (*fetcher, error) {
	f := &fetcher{cfg: cfg, transports: map[string]*http.Transport{}}
	if cfg.caFile == "" {
		return f, nil
	}
	pool, err := loadCA(cfg.caFile)
	if err != nil {
		return nil, err
	}
	f.pool = pool
	cert, err := loadPair(cfg)
	if err != nil {
		return nil, err
	}
	if cert != nil {
		f.cert = []tls.Certificate{*cert}
	}
	return f, nil
}

// loadPair reads the warden's own certificate, which our listeners ask a program
// for (ADR-168 D8); nil when no setting names one.
func loadPair(cfg config) (*tls.Certificate, error) {
	if cfg.certFile == "" {
		return nil, nil
	}
	c, err := tls.LoadX509KeyPair(cfg.certFile, cfg.keyFile)
	if err != nil {
		return nil, fmt.Errorf("the warden's certificate (--cert, --key): %w", err)
	}
	return &c, nil
}

// loadCA reads the deployment CA.
func loadCA(file string) (*x509.CertPool, error) {
	pem, _, err := readFollow(filepath.Dir(file), filepath.Base(file), 1<<20)
	if err != nil {
		return nil, fmt.Errorf("the deployment CA %s: %w", file, err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("the deployment CA %s holds no certificate", file)
	}
	return pool, nil
}

// transport is the one for a certificate name ("" for the address itself).
// The dialer looks at the address once more, where the connection is made:
// whatever a row or a server says, no socket is opened to another host.
func (f *fetcher) transport(tlsName string) *http.Transport {
	f.mu.Lock()
	defer f.mu.Unlock()
	if t, ok := f.transports[tlsName]; ok {
		return t
	}
	pool := f.pool
	if pool == nil {
		pool = x509.NewCertPool() // no CA set: trust nobody, never the system's roots
	}
	dialer := &net.Dialer{
		Timeout: f.cfg.httpTimeout,
		Control: func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil || !f.cfg.local(ap.Addr()) {
				return errNotLocal
			}
			return nil
		},
	}
	t := &http.Transport{
		Proxy:                  nil, // never through a proxy, whatever the environment says
		DialContext:            dialer.DialContext,
		TLSClientConfig:        utls.ApplyStrict(&tls.Config{MinVersion: tls.VersionTLS13, RootCAs: pool, Certificates: f.cert, ServerName: tlsName}),
		TLSHandshakeTimeout:    f.cfg.httpTimeout,
		ResponseHeaderTimeout:  f.cfg.httpTimeout,
		DisableKeepAlives:      true, // a new connection each time: an old one proves nothing about now
		MaxResponseHeaderBytes: maxHeader,
		ForceAttemptHTTP2:      false,
	}
	f.transports[tlsName] = t
	return t
}

// get makes one request and never takes longer than the timeout, body
// included. want names the series to keep of a /metrics.
func (f *fetcher) get(parent context.Context, q fetch, want map[string]bool) httpAnswer {
	ctx, cancel := context.WithTimeout(parent, f.cfg.httpTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, q.url, nil)
	if err != nil {
		return httpAnswer{err: "the address is no address"}
	}
	req.Header.Set("User-Agent", "unheaded-warden")
	client := &http.Client{
		Transport:     f.transport(q.tlsName),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		// The cycle's time, not this request's: with it spent nothing is sent
		// at all, and a request it cuts short was not answered "no".
		if parent.Err() != nil {
			return httpAnswer{cut: true}
		}
		return httpAnswer{err: f.why(err)}
	}
	defer func() { _ = resp.Body.Close() }()
	a := httpAnswer{status: resp.StatusCode}
	switch {
	case q.read == readWhy && resp.StatusCode != http.StatusOK:
		a.why, _ = io.ReadAll(io.LimitReader(resp.Body, maxWhy))
	case q.read == readMetrics && resp.StatusCode == http.StatusOK:
		body, err := io.ReadAll(io.LimitReader(resp.Body, f.cfg.maxMetrics+1))
		switch {
		case int64(len(body)) > f.cfg.maxMetrics:
			a.over = true
		case err != nil && parent.Err() != nil:
			return httpAnswer{cut: true}
		case err != nil:
			return httpAnswer{err: fmt.Sprintf("the answer did not end within %s", f.cfg.httpTimeout)}
		default:
			a.samples, a.rejected = parseProm(body, want)
		}
	}
	return a
}

// why turns a failed request into one of the warden's own sentences. The
// error's text holds what the other side said and is not passed on.
func (f *fetcher) why(err error) string {
	var certErr *tls.CertificateVerificationError
	var unknownCA x509.UnknownAuthorityError
	var wrongName x509.HostnameError
	var invalid x509.CertificateInvalidError
	switch {
	case errors.Is(err, errNotLocal):
		return "refused: the address is not this host's"
	case errors.As(err, &certErr), errors.As(err, &unknownCA), errors.As(err, &wrongName), errors.As(err, &invalid):
		return "its certificate is not one the deployment CA signed for it"
	case errors.Is(err, context.DeadlineExceeded) || os.IsTimeout(err):
		return fmt.Sprintf("no answer within %s", f.cfg.httpTimeout)
	case errors.Is(err, syscall.ECONNREFUSED):
		return "nothing listens there"
	}
	return "no answer"
}

// fetchOf is the request a row needs in this cycle, if it needs one, and
// the series it reads of the answer.
func (w *warden) fetchOf(wd *world, it item) (fetch, []string, bool) {
	r := it.row
	switch it.via {
	case viaReady:
		if r.DependsOn != "" && w.waits(wd, r) == 1 {
			return fetch{}, nil, false // nobody started it: there is nothing to ask
		}
		return fetch{r.URL, r.TLSName, readWhy}, nil, true
	case viaPage:
		return fetch{r.URL, r.TLSName, readNothing}, nil, true
	case viaScrape:
		return fetch{r.URL, r.TLSName, readMetrics}, nil, true
	case viaJob:
		return fetch{r.URL, r.TLSName, readMetrics}, []string{seriesName(r.Series), seriesName(r.Refused)}, true
	case viaRelay:
		return fetch{w.cfg.relayMetrics, "", readMetrics}, []string{seriesRelayLastSeen}, true
	}
	return fetch{}, nil, false
}

// notAsked is the reason of a row whose address the cycle had no time for.
const notAsked = "not asked: the cycle's time was spent before it"

// ready judges a /ready: 200 is present. Any other answer, or none, counts
// towards notReadyAfter in a row; until then the row is not known to be
// either. A row that hangs on a unit nobody started waits for that hand.
func (w *warden) ready(wd *world, r expectations.Row, rec *record) verdict {
	hand := 0
	if r.DependsOn != "" {
		if hand = w.waits(wd, r); hand == 1 {
			rec.Streak = 0
			return manual("its unit is started by hand, and is not started")
		}
	}
	a := wd.answers[fetch{r.URL, r.TLSName, readWhy}]
	switch {
	case a.cut:
		return unknownf("%s", notAsked)
	case a.err == "" && a.status == http.StatusOK:
		rec.Streak = 0
		return present("")
	}
	why := a.err
	if why == "" {
		why = fmt.Sprintf("answers %d: %s", a.status, reduce(string(a.why), maxBody))
	}
	if hand == -1 {
		return unknownf("not ready, and whether its unit is started is not known: %s", why)
	}
	rec.Streak = min(rec.Streak+1, w.cfg.notReadyAfter)
	if rec.Streak < w.cfg.notReadyAfter {
		return unknownf("not ready, %d of %d in a row: %s", rec.Streak, w.cfg.notReadyAfter, why)
	}
	return missingf("not ready: %s", why)
}

// page judges a front's page. A page, a redirect to the login and a 401 are
// a page; 502, 503, 504 and no answer are a front with nothing behind it. No
// credential is sent and the body is not read.
func (w *warden) page(wd *world, r expectations.Row) verdict {
	a := wd.answers[fetch{r.URL, r.TLSName, readNothing}]
	switch s := a.status; {
	case a.cut:
		return unknownf("%s", notAsked)
	case a.err != "":
		return missingf("the front does not answer: %s", a.err)
	case s == http.StatusOK, s >= 300 && s < 400, s == http.StatusUnauthorized, slices.Contains(r.ExpectStatus, s):
		return present("")
	case s == http.StatusBadGateway, s == http.StatusServiceUnavailable, s == http.StatusGatewayTimeout:
		if r.Behind != "" {
			switch w.waits(wd, r) {
			case 1:
				return manual(fmt.Sprintf("the front answers %d: what is behind it is started by hand, and is not started", s))
			case -1:
				return unknownf("the front answers %d, and whether the unit behind it is started is not known", s)
			}
		}
		return missingf("answers %d: the front answers and nothing is behind it", s)
	}
	return missingf("answers %d", a.status)
}

// scrape judges a /metrics on this host: it is present on 200 with a body
// that is the text format, whole and under the cap, inside the timeout.
// Nothing else is an answer a scrape could use: not a refusal, not a
// redirect (it is not followed), not a body past the cap, of which nobody
// knows whether it ends.
func (w *warden) scrape(wd *world, r expectations.Row) verdict {
	a := wd.answers[fetch{r.URL, r.TLSName, readMetrics}]
	switch {
	case a.cut:
		return unknownf("%s", notAsked)
	case a.err != "":
		return missingf("metrics: %s", a.err)
	case a.status != http.StatusOK:
		return missingf("metrics answers %d", a.status)
	case a.over:
		return missingf("metrics: longer than the cap of %d bytes: whether it ends is not known", w.cfg.maxMetrics)
	case a.rejected > 0:
		return missingf("metrics: %d lines of the answer are no samples", a.rejected)
	}
	return present("")
}

// metrics returns the samples kept of a /metrics read in this cycle, or why
// they cannot be trusted.
func metrics(a httpAnswer) ([]sample, string) {
	switch {
	case a.cut:
		return nil, notAsked
	case a.err != "":
		return nil, a.err
	case a.status != http.StatusOK:
		return nil, fmt.Sprintf("answers %d", a.status)
	case a.over:
		return nil, "its answer is longer than the cap"
	case a.rejected > 0:
		return nil, fmt.Sprintf("its answer has %d lines that are no samples", a.rejected)
	}
	return a.samples, ""
}

// seriesRelayLastSeen is the syslog relay's own gauge of when it last wrote
// a line for a source; its label is the source's id in sources.yaml.
const seriesRelayLastSeen = "syslog_relay_source_last_seen_timestamp_seconds"

// relay judges a source that ships through this host's syslog relay, by the
// relay's own gauge. A source the relay has never seen has no series: the
// hours up are counted from the warden's first look, so it is missing after
// its window and not quiet for ever.
func (w *warden) relay(wd *world, r expectations.Row, rec *record) verdict {
	if wd.bootErr != "" {
		return unknownf("%s", wd.bootErr)
	}
	samples, why := metrics(wd.answers[fetch{w.cfg.relayMetrics, "", readMetrics}])
	if why != "" {
		return unknownf("the relay's metrics: %s", why)
	}
	run := int64(0)
	for _, s := range find(samples, seriesRelayLastSeen, "source", r.LogID) {
		run = max(run, asTime(s.value))
	}
	late, ahead := w.late(wd, r, rec, run)
	switch {
	case ahead:
		return unknownf("the relay's last line of it lies in time to come, or is no time: not believed")
	case !rec.Named && !late:
		return unknownf("never seen by the relay: counted from the first look, %s ago", ago(wd.now-rec.Seen.Last))
	case !late:
		return present("")
	}
	s := *rec.Seen
	if r.Clock == expectations.ClockHostUp {
		return missingf("no line for %s of host up, %s by the clock; it may be silent for %s", ago(s.Up), ago(wd.now-s.Last), r.MaxSilence)
	}
	return missingf("no line for %s; it may be silent for %s", ago(wd.now-s.Last), r.MaxSilence)
}

// job judges every job a running scheduler has, from its own /metrics: one
// that is refused is missing at once, and so is one whose last success is
// older than the window. No job at all is no finding.
func (w *warden) job(wd *world, r expectations.Row) verdict {
	series, refused := seriesName(r.Series), seriesName(r.Refused)
	samples, why := metrics(wd.answers[fetch{r.URL, r.TLSName, readMetrics}])
	if why != "" {
		return unknownf("the scheduler's metrics: %s", why)
	}
	var held, old, ahead int
	for _, s := range find(samples, refused) {
		if s.value != 0 {
			held++
		}
	}
	window := int64(r.MaxSilence.Duration() / time.Second)
	for _, s := range find(samples, series) {
		switch age := float64(wd.now) - s.value; {
		case age < -w.cfg.clockSkew.Seconds(): // it would be young until its time has come
			ahead++
		case !(age <= float64(window)): // written so that NaN is old
			old++
		}
	}
	switch {
	case held > 0 && old > 0:
		return missingf("%d jobs refused, %d with no success for %s", held, old, r.MaxSilence)
	case held > 0:
		return missingf("%d jobs refused: their runbook is not approved or cannot be read", held)
	case old > 0:
		return missingf("%d jobs with no success for %s", old, r.MaxSilence)
	case ahead > 0:
		return unknownf("%d jobs with a last success in time to come: not believed", ahead)
	}
	return present("")
}
