// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package oidcrp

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
	"net/url"
	"strings"
	"syscall"
	"time"

	pqtls "unheaded/pkg/tls"
)

// The fetcher every call to a provider goes through (S-FEDERATE Step 9:
// feedhttp has no per-call cap and no pinned CA, so this carries its own,
// with the same rules). https only, system roots plus an optional pinned
// CA, TLS 1.2 at least (a public provider is not a Kingdom service), no
// redirect at all, a body cap per call, a timeout, and no connection to a
// loopback, private or link-local address unless the provider's entry
// says allow_private (a self-hosted provider on the LAN). The address is
// checked when the socket connects, so a DNS answer cannot swap it.

// DefaultTimeout bounds one call to a provider.
const DefaultTimeout = 10 * time.Second

// ErrNotAllowed is a URL or an address the fetcher refuses.
var ErrNotAllowed = errors.New("oidcrp: refused URL or address")

// FetchConfig configures a fetcher.
type FetchConfig struct {
	// PinnedCAPEM, when set, is one or more PEM certificates trusted beside
	// the system roots.
	PinnedCAPEM []byte
	// AllowPrivate admits loopback, private and link-local addresses.
	AllowPrivate bool
	// Timeout bounds one call; zero is DefaultTimeout.
	Timeout time.Duration
}

// Fetcher talks to one provider.
type Fetcher struct {
	client *http.Client
}

// NewFetcher builds a fetcher.
func NewFetcher(c FetchConfig) (*Fetcher, error) {
	roots, err := x509.SystemCertPool()
	if err != nil || roots == nil {
		roots = x509.NewCertPool()
	}
	if len(c.PinnedCAPEM) > 0 && !roots.AppendCertsFromPEM(c.PinnedCAPEM) {
		return nil, errors.New("oidcrp: the pinned CA holds no PEM certificate")
	}
	if c.Timeout <= 0 {
		c.Timeout = DefaultTimeout
	}
	dialer := &net.Dialer{Timeout: c.Timeout, Control: func(_, address string, _ syscall.RawConn) error {
		return checkAddr(address, c.AllowPrivate)
	}}
	tr := &http.Transport{
		DialContext:           dialer.DialContext,
		TLSClientConfig:       pqtls.ApplyOutbound(&tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}),
		TLSHandshakeTimeout:   c.Timeout,
		ResponseHeaderTimeout: c.Timeout,
		MaxIdleConns:          4,
		IdleConnTimeout:       90 * time.Second,
		ForceAttemptHTTP2:     true,
	}
	return &Fetcher{client: &http.Client{
		Timeout:   c.Timeout,
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return fmt.Errorf("%w: a provider redirected", ErrNotAllowed)
		},
	}}, nil
}

// checkAddr refuses an address the provider entry does not admit.
func checkAddr(address string, allowPrivate bool) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrNotAllowed, address)
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrNotAllowed, address)
	}
	ip = ip.Unmap()
	if ip.IsUnspecified() || ip.IsMulticast() || ip.IsInterfaceLocalMulticast() {
		return fmt.Errorf("%w: %s", ErrNotAllowed, address)
	}
	if allowPrivate {
		return nil
	}
	// An IPv4 address carried inside IPv6 (NAT64, 6to4) is judged as itself.
	if inner, ok := embeddedV4(ip); ok {
		ip = inner
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return fmt.Errorf("%w: %s is not a public address (allow_private)", ErrNotAllowed, address)
	}
	for _, p := range nonPublic {
		if p.Contains(ip) {
			return fmt.Errorf("%w: %s is not a public address (allow_private)", ErrNotAllowed, address)
		}
	}
	return nil
}

// nonPublic are the ranges beside loopback, private and link-local that
// are not a provider on the internet (review F12).
var nonPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("fec0::/10"),
	netip.MustParsePrefix("2001:db8::/32"),
}

var (
	nat64  = netip.MustParsePrefix("64:ff9b::/96")
	sixTo4 = netip.MustParsePrefix("2002::/16")
)

// embeddedV4 is the IPv4 address a NAT64 or 6to4 address carries.
func embeddedV4(ip netip.Addr) (netip.Addr, bool) {
	b := ip.As16()
	switch {
	case ip.Is6() && nat64.Contains(ip):
		return netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}), true
	case ip.Is6() && sixTo4.Contains(ip):
		return netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}), true
	}
	return ip, false
}

// CheckURL accepts an absolute https URL with a host, no credentials and
// no fragment.
func CheckURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || raw == "" {
		return nil, fmt.Errorf("%w: %q", ErrNotAllowed, raw)
	}
	if u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" || strings.Contains(raw, "#") {
		return nil, fmt.Errorf("%w: %q is not an https URL", ErrNotAllowed, raw)
	}
	return u, nil
}

// get fetches an https URL with a body cap.
func (f *Fetcher) get(ctx context.Context, raw string, limit int64) ([]byte, error) {
	if _, err := CheckURL(raw); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	return f.do(req, limit)
}

// do runs a request and returns its body, refusing a non-200 answer and a
// body past limit.
func (f *Fetcher) do(req *http.Request, limit int64) ([]byte, error) {
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("oidcrp: %s answered more than %d bytes", req.URL.Host, limit)
	}
	if resp.StatusCode != http.StatusOK {
		return body, &StatusError{Code: resp.StatusCode}
	}
	return body, nil
}

// StatusError is a provider's non-200 answer.
type StatusError struct{ Code int }

func (e *StatusError) Error() string { return fmt.Sprintf("oidcrp: provider answered %d", e.Code) }
