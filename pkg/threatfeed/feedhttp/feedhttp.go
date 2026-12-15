// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package feedhttp is the HTTP client the threat-feed pollers share for
// reaching outside sources (CISA's KEV catalog, OSV's dumps): https only, a
// TLS 1.2 floor because the far end is a public CDN and not a Kingdom
// service (1.3 whenever it offers it), and no redirect off the scheme.
package feedhttp

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	pqtls "unheaded/pkg/tls"
)

// NewClient checks rawURL and returns a client for it. Only https is
// accepted, unless allowHTTP is set (tests against httptest servers).
func NewClient(rawURL string, timeout time.Duration, allowHTTP bool) (*url.URL, *http.Client, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, nil, fmt.Errorf("feed URL: %w", err)
	}
	httpOK := allowHTTP && u.Scheme == "http"
	if u.Host == "" || (u.Scheme != "https" && !httpOK) {
		return nil, nil, fmt.Errorf("feed URL %q: want an https URL with a host", rawURL)
	}
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, nil, errors.New("http.DefaultTransport is not an *http.Transport")
	}
	tr := base.Clone()
	tr.TLSClientConfig = pqtls.ApplyOutbound(&tls.Config{MinVersion: tls.VersionTLS12})
	return u, &http.Client{
		Timeout:   timeout,
		Transport: tr,
		// A redirect off https would defeat the scheme check above.
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			if req.URL.Scheme != u.Scheme {
				return fmt.Errorf("redirect to %s refused", req.URL.Scheme)
			}
			return nil
		},
	}, nil
}
