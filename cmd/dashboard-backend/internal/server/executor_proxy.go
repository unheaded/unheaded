// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package server

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"unheaded/pkg/auth"
	"unheaded/pkg/bff"
	pqtls "unheaded/pkg/tls"
)

// The executor's API revert through the dashboard (ADR-157 section 3;
// S-KEY-GATE Step 139 [DECIDE]: no front proxied to zhen-agentd, so this
// one carries the two calls). An admin only, refused here before anything
// is sent; the call goes on with this front's service token, whose act
// claim carries the person, their roles and amr (bff.AuthorizeOutgoing).
// zhen-agentd decides the rest: it must name this front in
// ZHEN_REVERT_FRONTS, and asks the issuer for the key touch.
//
// ZHEN_AGENTD_URL (https) names zhen-agentd; unset, both calls answer 503.
// The list of executor writes (Step 139) is not built: the page asks for an
// action id, which the executor's log and `zhen-claude confirm` show.

const (
	envZhenAgentdURL  = "ZHEN_AGENTD_URL"
	executorPrefix    = "/api/v1/executor/actions/"
	maxExecutorBody   = 16 << 10
	maxExecutorAnswer = 64 << 10
)

type executorProxy struct {
	baseURL *url.URL
	client  *http.Client
	minter  *auth.ServiceTokenMinter
}

// executorProxyFromEnv is nil when ZHEN_AGENTD_URL is unset, and an error
// for a URL or key it cannot use.
func executorProxyFromEnv(cfg auth.ServiceAuthConfig) (*executorProxy, error) {
	raw := strings.TrimRight(os.Getenv(envZhenAgentdURL), "/")
	if raw == "" {
		return nil, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Path != "" || u.RawQuery != "" {
		return nil, fmt.Errorf("%s %q: want https://host:port", envZhenAgentdURL, raw)
	}
	m, err := auth.LoadServiceTokenMinter(cfg.ServiceName, cfg.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("%s needs this front's own key (AUTH_KEY_FILE): %w", envZhenAgentdURL, err)
	}
	tr, err := pqtls.TransportTrustingDeploymentCA()
	if err != nil {
		return nil, err
	}
	return &executorProxy{baseURL: u, client: &http.Client{Timeout: 30 * time.Second, Transport: tr}, minter: m}, nil
}

func executorAnswer(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_, _ = fmt.Fprintf(w, "{\"error\":%q}\n", msg)
}

// handle is both calls: GET .../{id}/revert-challenge, POST .../{id}/revert.
func (p *executorProxy) handle(w http.ResponseWriter, r *http.Request) {
	id := auth.IdentityFromContext(r.Context())
	if id == nil || !slices.Contains(id.Roles, auth.RoleAdmin) || id.Extra["auth_method"] != "session" {
		executorAnswer(w, http.StatusForbidden, "an admin logged in at this dashboard only")
		return
	}
	if p == nil {
		executorAnswer(w, http.StatusServiceUnavailable, envZhenAgentdURL+" is not set")
		return
	}
	n, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || n <= 0 {
		executorAnswer(w, http.StatusBadRequest, "action id must be a positive integer")
		return
	}
	var body io.Reader
	if r.Method == http.MethodPost {
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxExecutorBody))
		if err != nil {
			executorAnswer(w, http.StatusRequestEntityTooLarge, "body too large")
			return
		}
		body = bytes.NewReader(b)
	}
	// The outgoing call is built from constants, the configured base and
	// the parsed number: nothing of the request's own URL or method.
	method, tail := http.MethodGet, "/revert-challenge"
	if r.Method == http.MethodPost {
		method, tail = http.MethodPost, "/revert"
	}
	target := *p.baseURL
	target.Path = executorPrefix + strconv.FormatInt(n, 10) + tail
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 30*time.Second)
	defer cancel()
	out, err := http.NewRequestWithContext(ctx, method, target.String(), body)
	if err != nil {
		executorAnswer(w, http.StatusInternalServerError, "request")
		return
	}
	if body != nil {
		out.Header.Set("Content-Type", "application/json")
	}
	if err := bff.AuthorizeOutgoing(out, r, p.minter, "zhen-agentd"); err != nil {
		executorAnswer(w, http.StatusInternalServerError, "service token")
		return
	}
	resp, err := p.client.Do(out)
	if err != nil {
		executorAnswer(w, http.StatusBadGateway, "zhen-agentd unreachable")
		return
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxExecutorAnswer+1))
	if err != nil || len(b) > maxExecutorAnswer {
		executorAnswer(w, http.StatusBadGateway, "zhen-agentd answer unreadable")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(b)
}
