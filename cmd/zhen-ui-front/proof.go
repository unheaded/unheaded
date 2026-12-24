// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"unheaded/pkg/auth"
	"unheaded/pkg/ports"
	pqtls "unheaded/pkg/tls"
)

// Before the front names a person to the app, zhen-agentd must have said
// that it takes this front's word for one (review H1 of 2026-12-24).
//
// The token the front forwards is its own service token with the person in
// act. A daemon that names this front in ZHEN_UI_FRONTS takes a call with
// it as the person's. A daemon that does not, and lets the front in, is the
// state to keep out of: one built before the gate serves the call as the
// front itself (role service, one principal for every person), and nothing
// on the page shows it. The front cannot see the daemon's settings, so it
// asks: GET /api/v1/whoami with a token that names a probe person. Only the
// answer "that person" counts.
//
//   - At start: an answer that is not the person stops the front, with one
//     line that says what to set. No answer at all (the daemon is not up
//     yet) does not: the front serves, and logs nobody in.
//   - While it runs: nobody is logged in and nobody is named to the app
//     unless the daemon has confirmed within proofTTL. The question is
//     asked again when that has run out, so a daemon swapped for an older
//     one, or one whose list lost the front, is noticed within a minute. A
//     failed answer is not asked again for proofRetry.
const (
	// envAgentdURL names zhen-agentd, as the app's own unit does.
	envAgentdURL = "ZHEN_AGENTD_URL"
	// proofSubject is the person the question names. It is nobody: no
	// account, no session, and whoami changes nothing.
	proofSubject = "zhen-ui-front-probe"
	proofTTL     = time.Minute
	proofRetry   = 5 * time.Second
	proofTimeout = 5 * time.Second
	maxWhoami    = 16 << 10
)

// defaultAgentdURL is zhen-agentd on this host.
func defaultAgentdURL() string {
	return "http://" + netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), ports.ZhenAgentd).String()
}

// errNotThePerson is zhen-agentd answering, and not with the person the
// front named: waiting cures it no more than it cures a wrong password.
type errNotThePerson struct {
	status  int
	subject string
}

func (e errNotThePerson) Error() string {
	if e.status != http.StatusOK {
		return fmt.Sprintf("zhen-agentd answered %d to a call of this front that names a person", e.status)
	}
	return fmt.Sprintf("zhen-agentd took a call of this front that names a person as %q, not as the person", e.subject)
}

// howToFix is what an operator sets when the answer is not the person.
const howToFix = "name this front there: ZHEN_UI_FRONTS=" + serviceName + " and " + serviceName +
	" in AUTH_ALLOW_CALLERS (/etc/zhen-agentd.env), its .pub in the daemon's trust directory, and a zhen-agentd that knows ZHEN_UI_FRONTS"

// daemonProof asks zhen-agentd whose call a person-naming token of this
// front is, and remembers a yes for proofTTL.
type daemonProof struct {
	whoami string
	client *http.Client
	minter *auth.ServiceTokenMinter
	now    func() time.Time

	mu        sync.Mutex
	goodUntil time.Time
	badUntil  time.Time
	lastErr   error
}

// agentdBase checks ZHEN_AGENTD_URL: https, or plain http to loopback
// alone, since the question carries a token.
func agentdBase(raw string) (*url.URL, error) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	if raw == "" {
		raw = defaultAgentdURL()
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.User != nil || u.Fragment != "" {
		return nil, fmt.Errorf("%s %q: want http(s)://host:port", envAgentdURL, raw)
	}
	switch u.Scheme {
	case "https":
	case "http":
		host := u.Hostname()
		ip, perr := netip.ParseAddr(host)
		if host != "localhost" && (perr != nil || !ip.IsLoopback()) {
			return nil, fmt.Errorf("%s %q: plain http carries the front's token only to loopback; use https", envAgentdURL, raw)
		}
	default:
		return nil, fmt.Errorf("%s %q: want http(s)://host:port", envAgentdURL, raw)
	}
	return u, nil
}

func newDaemonProof(agentdURL string, m *auth.ServiceTokenMinter, now func() time.Time) (*daemonProof, error) {
	u, err := agentdBase(agentdURL)
	if err != nil {
		return nil, err
	}
	// The deployment CA when the daemon is reached over TLS; never the
	// environment's proxy, and never a redirect followed with the token.
	tr, err := pqtls.TransportTrustingDeploymentCA()
	if err != nil {
		return nil, err
	}
	tr.Proxy = nil
	if now == nil {
		now = time.Now
	}
	return &daemonProof{
		whoami: u.String() + "/api/v1/whoami",
		client: &http.Client{Timeout: proofTimeout, Transport: tr,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		minter: m,
		now:    now,
	}, nil
}

// ask puts the question once. Nil: the daemon takes this front's word. An
// errNotThePerson: it answered otherwise. Any other error: no usable answer.
func (p *daemonProof) ask(ctx context.Context) error {
	tok, err := p.minter.Mint(actTarget, auth.WithActor(proofSubject), auth.WithActorFactors([]string{auth.RoleViewer}, nil), auth.Fresh())
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, proofTimeout)
	defer cancel()
	// #nosec G704 -- whoami is ZHEN_AGENTD_URL from the host's settings, checked by agentdBase (https, or http to loopback) before this exists; no part of it comes from a request
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.whoami, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := p.client.Do(req) // #nosec G704 -- see the request above
	if err != nil {
		var ne net.Error
		if errors.As(err, &ne) || errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("zhen-agentd does not answer: %w", err)
		}
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusOK:
	case resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests:
		return fmt.Errorf("zhen-agentd is not ready (%d)", resp.StatusCode)
	default:
		return errNotThePerson{status: resp.StatusCode}
	}
	var who struct {
		Subject string `json:"subject"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxWhoami)).Decode(&who); err != nil {
		return errNotThePerson{status: resp.StatusCode, subject: "(an answer that is no JSON)"}
	}
	if who.Subject != proofSubject {
		return errNotThePerson{status: resp.StatusCode, subject: who.Subject}
	}
	return nil
}

// confirmed reports whether the daemon has said, within proofTTL, that it
// takes this front's word; it asks when it does not know. An error means
// nobody is logged in and nobody is named to the app.
func (p *daemonProof) confirmed(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	if now.Before(p.goodUntil) {
		return nil
	}
	if now.Before(p.badUntil) {
		return p.lastErr
	}
	// Not the request's to cut short: one answer serves every request
	// waiting behind this lock.
	err := p.ask(context.WithoutCancel(ctx))
	now = p.now()
	if err != nil {
		p.goodUntil, p.badUntil, p.lastErr = time.Time{}, now.Add(proofRetry), err
		return err
	}
	p.goodUntil, p.badUntil, p.lastErr = now.Add(proofTTL), time.Time{}, nil
	return nil
}
