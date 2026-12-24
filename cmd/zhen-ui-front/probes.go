// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"time"
)

// The app answers /ready and /metrics on its socket (cmd/zhen-app). They are
// for this host: the loopback listener serves them as /app/ready and
// /app/metrics, and the TLS listener does not have them.
const (
	appProbeTimeout = 2 * time.Second
	appProbeMaxBody = 4 << 20
)

// isAppProbe reports whether a request path is one of the two, however it is
// spelled.
func isAppProbe(p string) bool {
	c := path.Clean("/" + p)
	return c == "/ready" || c == "/metrics"
}

// appProbe serves the app's answer at probe, one of the statuses given, as
// contentType. Anything else is a 502 that names no host detail. The request
// is the front's own, with nothing of the caller's: it carries no client
// address, which is how the app tells it from a browser's.
func (f *front) appProbe(probe, contentType string, statuses ...int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		status, body, err := f.askApp(r.Context(), probe, statuses)
		if err != nil {
			f.quiet.Warn().Err(err).Str("probe", probe).Msg("the app did not answer a probe")
			refuse(w, http.StatusBadGateway, "the app did not answer")
			return
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(status)
		_, _ = body.WriteTo(w) // JSON or plain text, said above, and nothing sniffs it
	}
}

func (f *front) askApp(ctx context.Context, probe string, statuses []int) (int, *bytes.Reader, error) {
	ctx, cancel := context.WithTimeout(ctx, appProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost"+probe, http.NoBody)
	if err != nil {
		return 0, nil, err
	}
	resp, err := f.probes.RoundTrip(req) // no redirect is followed
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	for _, s := range statuses {
		if resp.StatusCode != s {
			continue
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, appProbeMaxBody+1))
		if err == nil && len(body) > appProbeMaxBody {
			err = errors.New("the answer is longer than a probe's may be")
		}
		return s, bytes.NewReader(body), err
	}
	return 0, nil, fmt.Errorf("HTTP %d", resp.StatusCode)
}
