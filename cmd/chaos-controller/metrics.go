// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"unheaded/pkg/httputil"
	"unheaded/pkg/logger"
	"unheaded/pkg/metrics"
)

// The host's firewall keeps the API's port (19012) from containers, and the
// scraper runs in one. CHAOS_METRICS_ADDR names addresses that serve GET
// /metrics and nothing else, so the figures can be read where no experiment
// can be started. Unset, there is no such listener.

// metricsRebind is how often an address the host does not hold yet (the
// overlay early in a boot) is tried.
var metricsRebind = 5 * time.Second

func metricsHandler(reg *metrics.Registry) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_ = metrics.GatherAll(w, reg, metrics.DefaultRegistry)
	}
}

// serveMetrics serves /metrics on every address of list (comma-separated)
// until ctx ends. A taken port or a malformed address is an error, an address
// that is not on this host yet is waited for. It returns what it could bind.
func serveMetrics(ctx context.Context, list string, reg *metrics.Registry, log *logger.Logger) ([]net.Listener, error) {
	addrs := httputil.ListenAddrs(list)
	if len(addrs) == 0 {
		return nil, nil
	}
	lns, pending, err := httputil.ListenAvailable(addrs)
	if err != nil {
		return nil, fmt.Errorf("CHAOS_METRICS_ADDR: %w", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /metrics", metricsHandler(reg))
	srv := &http.Server{
		Handler:           httputil.SecurityHeaders(mux),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 16,
	}
	context.AfterFunc(ctx, func() { _ = srv.Close() })
	serve := func(ln net.Listener) {
		log.Info().Str("addr", ln.Addr().String()).Msg("chaos-controller metrics listening")
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error().Err(err).Msg("metrics listener lost; experiments and reverts go on")
		}
	}
	for _, ln := range lns {
		go serve(ln)
	}
	every := metricsRebind
	for _, addr := range pending {
		log.Warn().Str("addr", addr).Dur("retry", every).Msg("metrics address not on this host yet")
		go func() {
			ln, err := httputil.AwaitAddr(addr, every, httputil.ListenTCP, ctx.Done())
			if err != nil {
				log.Error().Err(err).Msg("metrics listener not opened; experiments and reverts go on")
			} else if ln != nil {
				serve(ln)
			}
		}()
	}
	return lns, nil
}
