// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// Command timeguru (this directory's main) is the older, smaller timeguru: it
// loads TIMELINE_PATH, serves it on /api/v1/timeline and /timeline with
// /health, /ready and /metrics, and takes updates from the Wotan topic
// timeline.updates. The binary that is built and deployed is
// services/timeguru/cmd/timeguru (make build-timeguru).
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"unheaded/pkg/auth"
	"unheaded/pkg/httputil"
	"unheaded/pkg/logger"
	"unheaded/pkg/metrics"
	"unheaded/pkg/ports"
	"unheaded/pkg/transport"
	wotanClient "unheaded/pkg/wotan-client"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"gopkg.in/yaml.v3"
)

type Timeline struct {
	Title  string  `json:"title"`
	Phases []Phase `json:"phases"`
}

type Phase struct {
	Name  string `json:"name"`
	Tasks []Task `json:"tasks"`
}

type Task struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

var (
	timeline Timeline
)

func main() {
	listenAddress := os.Getenv("LISTEN_ADDRESS")
	if listenAddress == "" {
		listenAddress = ports.DefaultAddr(ports.Timeguru)
	}

	wotanAddress := os.Getenv("WOTAN_ADDRESS")
	if wotanAddress == "" {
		wotanAddress = "localhost:18000"
	}

	timelinePath := os.Getenv("TIMELINE_PATH")
	if timelinePath == "" {
		timelinePath = "/opt/unheaded/references/timeline.md"
	}

	// Configure zerolog
	logger.MustStart("timeguru")
	log.Logger = log.Output(zerolog.ConsoleWriter{Out: os.Stderr, TimeFormat: time.RFC3339})

	// Load the timeline
	if err := loadTimeline(timelinePath); err != nil {
		log.Warn().Err(err).Str("path", timelinePath).Msg("failed to load timeline, starting with empty timeline")
	}

	// Connect to Wotan
	// gRPC for the timeline stream, HTTP polling only while gRPC is down
	// (ADR-147 Phase 6); WOTAN_GRPC_ADDR, else the WOTAN_ADDRESS host on 18001.
	client, err := wotanClient.NewClientWithGRPC(wotanAddress, transport.WotanGRPCAddr(wotanAddress, os.Getenv("WOTAN_GRPC_ADDR")))
	if err != nil {
		log.Warn().Err(err).Msg("failed to create wotan client, running without pub/sub")
	}

	// Start HTTP server (REST API)
	router := newRouter()

	// Auth middleware (activated via AUTH_ENABLED=true)
	authCfg := auth.LoadServiceAuthConfig("timeguru")
	var srvHandler http.Handler = router
	srvHandler = auth.WrapHandler(srvHandler, auth.SetupMiddleware(authCfg))

	httpServer := &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		Addr:              listenAddress,
		Handler:           srvHandler,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20, // 1 MB
	}

	go func() {
		log.Info().Str("addr", listenAddress).Msg("timeguru starting")
		if err := httpServer.ListenAndServe(); err != http.ErrServerClosed {
			log.Fatal().Err(err).Msg("HTTP server failed")
		}
	}()

	// Subscribe to timeline updates via Wotan, retrying in the background
	// until Wotan answers (it used to try once and give up for good).
	subCtx, subCancel := context.WithCancel(context.Background())
	defer subCancel()
	if client != nil {
		go streamTimelineUpdates(subCtx, client)
	}

	// Handle graceful shutdown
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop

	log.Info().Msg("shutdown signal received")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := httpServer.Shutdown(ctx); err != nil {
		log.Error().Err(err).Msg("HTTP server shutdown error")
	}

	if client != nil {
		_ = client.Close()
	}

	log.Info().Msg("timeguru stopped gracefully")
}

func loadTimeline(path string) error {
	// path is operator-controlled (config-supplied or default
	// references/timeline.md), not user-supplied per request.
	data, err := os.ReadFile(path) // #nosec G703,G304 -- operator-controlled config path
	if err != nil {
		return err
	}
	if err := yaml.Unmarshal(data, &timeline); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func streamTimelineUpdates(ctx context.Context, client *wotanClient.Client) {
	_ = client.SubscribeWithRetry(ctx, "timeline.updates", "timeguru", func(msg *wotanClient.Message) {
		updateTimeline([]byte(msg.Payload))
	})
}

func healthHandler(w http.ResponseWriter, r *http.Request) {
	httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "healthy"})
}

func readyHandler(w http.ResponseWriter, r *http.Request) {
	httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

// metricsHandler serves the default registry: go_*, process_* and what
// linked libraries register at load. Until ADR-094 step 5 it answered 200
// with an empty body, so every scrape of the Nix-deployed timeguru (built
// from this package by nix/packages/timeguru.nix) succeeded and reported
// nothing.
var metricsHandler = metrics.HandlerFor(metrics.DefaultRegistry).ServeHTTP

func timelineHandler(w http.ResponseWriter, r *http.Request) {
	data, err := json.Marshal(map[string]interface{}{
		"timeline": timeline,
	})
	if err != nil {
		http.Error(w, "Failed to marshal timeline", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data)
}

func updateTimeline(data []byte) {
	var newTimeline Timeline
	if err := json.Unmarshal(data, &newTimeline); err != nil {
		log.Error().Err(err).Msg("failed to unmarshal timeline update")
		return
	}
	timeline = newTimeline
	log.Info().Msg("timeline updated")
}

// newRouter is timeguru's routes on the standard ServeMux (Go 1.22
// method patterns; gorilla/mux removed, S-LOW-FRUIT Phase 10). A wrong
// method gets 405 with an Allow header from the mux itself.
func newRouter() *http.ServeMux {
	m := http.NewServeMux()
	m.HandleFunc("GET /health", healthHandler)
	m.HandleFunc("GET /ready", readyHandler)
	m.HandleFunc("GET /metrics", metricsHandler)
	m.HandleFunc("GET /api/v1/timeline", timelineHandler)
	m.HandleFunc("GET /timeline", timelineHandler)
	return m
}
