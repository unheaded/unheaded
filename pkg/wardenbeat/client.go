// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package wardenbeat

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"syscall"
	"time"

	"unheaded/pkg/auth"
	"unheaded/pkg/expectations"
	utls "unheaded/pkg/tls"
)

// Identity is the name a host's warden mints its tokens as: the subject the
// mailers bind to that host (BEAT_HOSTS). Never one name for two hosts.
func Identity(host string) string { return "warden-" + host }

// Audience is what a token for the mailer on a host is minted for: never the
// bare service name, which both mailers would share.
func Audience(host string) string { return "alert-mailer-" + host }

// maxHeader bounds the headers of an answer.
const maxHeader = 16 << 10

// Client posts beats over TLS 1.3 with the strict profile, the deployment CA
// and a service token of its own for each mailer (ADR-103).
type Client struct {
	identity, keyFile string
	timeout           time.Duration
	http              *http.Client
}

// NewClient makes a client that mints as identity with the key in keyFile. The
// key is read once here, so a warden without one does not start, and looked at
// again for each beat, so one that was replaced is used. cert is the certificate
// it shows a mailer that asks for one (ADR-168 D8); nil shows none.
func NewClient(identity, keyFile string, ca *x509.CertPool, cert *tls.Certificate, timeout time.Duration) (*Client, error) {
	if ca == nil {
		return nil, errors.New("a beat goes over TLS, and no deployment CA is set")
	}
	if _, err := auth.LoadServiceTokenMinter(identity, keyFile); err != nil {
		return nil, fmt.Errorf("the key of %s: %w", identity, err)
	}
	var certs []tls.Certificate
	if cert != nil {
		certs = []tls.Certificate{*cert}
	}
	return &Client{identity: identity, keyFile: keyFile, timeout: timeout, http: &http.Client{
		// Nobody is followed, with a token in hand least of all.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			Proxy:                  nil, // whatever the environment says
			DialContext:            (&net.Dialer{Timeout: timeout}).DialContext,
			TLSClientConfig:        utls.ApplyStrict(&tls.Config{MinVersion: tls.VersionTLS13, RootCAs: ca, Certificates: certs}),
			TLSHandshakeTimeout:    timeout,
			ResponseHeaderTimeout:  timeout,
			MaxResponseHeaderBytes: maxHeader,
			DisableKeepAlives:      true, // one beat, one connection
		},
	}}, nil
}

// Post sends one beat, and takes no longer than the client's timeout, the
// answer included.
func (c *Client) Post(parent context.Context, to Target, host string, body []byte) Reply {
	ctx, cancel := context.WithTimeout(parent, c.timeout)
	defer cancel()
	m, err := auth.LoadServiceTokenMinter(c.identity, c.keyFile)
	if err != nil {
		return Reply{Outcome: Refused, Why: "its own key cannot be read"}
	}
	bearer, err := m.AuthorizationHeader(Audience(to.Host))
	if err != nil {
		return Reply{Outcome: Refused, Why: "no token could be made"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+to.Addr+"/v1/beat/"+host, bytes.NewReader(body))
	if err != nil {
		return Reply{Outcome: Refused, Why: "the address is no address"}
	}
	req.Header.Set("Authorization", bearer)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "unheaded-warden")
	resp, err := c.http.Do(req)
	if err != nil {
		return failed(parent, err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusNoContent:
		return Reply{Outcome: Taken}
	case http.StatusOK:
	default:
		return Reply{Outcome: Refused, Why: fmt.Sprintf("status %d", resp.StatusCode)}
	}
	a, err := expectations.DecodeBeatAnswer(io.LimitReader(resp.Body, expectations.MaxBeatAnswerBytes+1))
	if err != nil {
		if parent.Err() != nil {
			return Reply{Outcome: Canceled}
		}
		return Reply{Outcome: Refused, Why: "its answer is none"}
	}
	return Reply{Outcome: Taken, Answer: &a}
}

// failed says what a request that brought no answer means. Only a refused
// connection and a time that ran out are silence; everything else had
// something at the other end (a certificate that does not verify, a line that
// was closed), and that is not known to be a mailer that is gone.
func failed(parent context.Context, err error) Reply {
	var certErr *tls.CertificateVerificationError
	var timeout net.Error
	switch {
	case parent.Err() != nil:
		return Reply{Outcome: Canceled}
	case errors.As(err, &certErr):
		return Reply{Outcome: Refused, Why: "its certificate is not one the deployment CA signed for that address"}
	case errors.Is(err, syscall.ECONNREFUSED):
		return Reply{Outcome: Silent, Why: "nothing listens there"}
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		return Reply{Outcome: Silent, Why: "no reply in time"}
	}
	return Reply{Outcome: Refused, Why: "the connection failed"}
}
