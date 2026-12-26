// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// alert-mailer is the only thing in the Kingdom that sends alert mail
// (ADR-100). Alertmanager posts page and ticket alerts here; the mailer
//
//   - mails pages at once, all pages firing together in one mail,
//   - collects tickets and mails them as one digest a day,
//   - never sends more than mailer.max_per_day mails a calendar day, nor
//     more than mailer.max_per_hour in one clock hour, and
//   - in mailer.mode dry-run sends nothing, and records what it would have.
//
// Settings come from the mailer: block of observability/alerting/policy.yaml;
// the relay from the environment (SMTP_SMARTHOST, SMTP_USERNAME,
// SMTP_PASSWORD_FILE, ALERT_MAIL_FROM, ALERT_MAIL_TO, SMTP_STARTTLS).
//
//	GET  /v1/status   cap, counts, open tickets
//	GET  /v1/outbox   the last 50 mails: sent, dry-run, capped or failed
//	POST /v1/alerts/page, /v1/alerts/ticket   Alertmanager webhooks
//	POST /v1/alerts/pipeline   the pipeline receipt (AlertPipelineHeartbeat
//	                           every 5 minutes); none for pipeline.silent_after
//	                           mails "alert pipeline silent" once
//
// With BOOT_EVENTS_FILE set (boots.jsonl of unheaded-boot-event.service,
// through a read-only mount) each boot of the host is one line in the next
// digest, with the stack's state from HOST_STATE_FILE (host_state.prom);
// nothing is mailed for a boot on its own (boot.go).
//
// With WOTAN_ADDR set it also publishes each critical alert, and a snapshot
// of what fires every 5 minutes, on the Wotan topic alerts.critical, signed
// (critical.go): AUTH_KEY_FILE is its service key (identity alert-mailer),
// ALERTS_SIGNING_KEY_FILE the ML-DSA private key, and the link to Wotan is TLS
// from UNHEADED_TLS_ENABLED, UNHEADED_TLS_CA_CERT and WOTAN_TLS_SERVER_NAME.
// Those are the Wotan client's: the listeners here stay plain HTTP.
//
// With HEARTBEAT_HOSTS set it also runs the dead-man's switch on its own
// listener (-heartbeat-addr, heartbeat.go):
//
//	POST /heartbeat/{host}   X-Heartbeat-Token: <HEARTBEAT_TOKEN_FILE>
package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // the timezone setting must work in a scratch image

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"gopkg.in/yaml.v3"

	"unheaded/pkg/cmdline"
	"unheaded/pkg/httputil"
	"unheaded/pkg/metrics"
	"unheaded/pkg/ports"
)

const maxWebhookBytes = 1 << 20

// loadSettings reads the mailer: block of the alerting policy.
func loadSettings(path string) (Settings, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- operator-supplied policy path
	if err != nil {
		return Settings{}, err
	}
	var doc struct {
		Mailer struct {
			Mode       string      `yaml:"mode"`
			MaxPerDay  int         `yaml:"max_per_day"`
			MaxPerHour int         `yaml:"max_per_hour"`
			DigestAt   string      `yaml:"digest_at"`
			Timezone   string      `yaml:"timezone"`
			RunDays    *runDaysDoc `yaml:"run_days"`
			Delivery   string      `yaml:"delivery"`
			Immediate  []string    `yaml:"immediate"`
			KeyLabels  []string    `yaml:"immediate_key_labels"`
			KeyWindow  string      `yaml:"immediate_key_window"`
		} `yaml:"mailer"`
		Page struct {
			RepeatInterval string `yaml:"repeat_interval"`
		} `yaml:"page"`
		Pipeline struct {
			SilentAfter string `yaml:"silent_after"`
		} `yaml:"pipeline"`
		Boot struct {
			StateMaxAge string `yaml:"state_max_age"`
		} `yaml:"boot"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return Settings{}, fmt.Errorf("%s: %w", path, err)
	}
	p := doc.Mailer
	s := Settings{Mode: p.Mode, MaxPerDay: p.MaxPerDay, MaxPerHour: p.MaxPerHour}
	if s.Mode != "dry-run" && s.Mode != "send" {
		return s, fmt.Errorf("mailer.mode %q: want dry-run or send", s.Mode)
	}
	if s.MaxPerDay < 1 || s.MaxPerDay > 50 {
		return s, fmt.Errorf("mailer.max_per_day %d: want 1..50", s.MaxPerDay)
	}
	if s.MaxPerHour < 1 || s.MaxPerHour > s.MaxPerDay {
		return s, fmt.Errorf("mailer.max_per_hour %d: want 1..max_per_day", s.MaxPerHour)
	}
	if err := loadRunDays(&s, p.RunDays); err != nil {
		return s, err
	}
	// mailer.delivery: absent is immediate. The same rules are in
	// cmd/alert-policy's validate, which also checks that an immediate
	// alert is a promoted page.
	switch p.Delivery {
	case "", "immediate":
		s.Delivery = "immediate"
	case "digest":
		s.Delivery = "digest"
	default:
		return s, fmt.Errorf("mailer.delivery %q: want digest or immediate", p.Delivery)
	}
	s.Immediate = map[string]bool{}
	for _, n := range p.Immediate {
		if !alertNameRE.MatchString(n) {
			return s, fmt.Errorf("mailer.immediate %q: want an alert name", n)
		}
		s.Immediate[n] = true
	}
	// mailer.immediate_key_labels and immediate_key_window (ADR-154 D8,
	// KA-10): the same rules are in cmd/alert-policy's validate.
	for _, l := range p.KeyLabels {
		if !alertNameRE.MatchString(l) || l == "alertname" {
			return s, fmt.Errorf("mailer.immediate_key_labels %q: want a label name other than alertname", l)
		}
	}
	s.ImmediateKeyLabels = p.KeyLabels
	if v := p.KeyWindow; v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < time.Minute || d > 24*time.Hour {
			return s, fmt.Errorf("mailer.immediate_key_window %q: want 1m to 24h", v)
		}
		s.ImmediateKeyWindow = d
	}
	t, err := time.Parse("15:04", p.DigestAt)
	if err != nil {
		return s, fmt.Errorf("mailer.digest_at %q: want HH:MM", p.DigestAt)
	}
	s.DigestH, s.DigestM = t.Hour(), t.Minute()
	if s.Reminder, err = parseDuration(doc.Page.RepeatInterval); err != nil || s.Reminder < time.Hour {
		return s, fmt.Errorf("page.repeat_interval %q: want at least 1h", doc.Page.RepeatInterval)
	}
	if s.Loc, err = time.LoadLocation(p.Timezone); err != nil || p.Timezone == "" {
		return s, fmt.Errorf("mailer.timezone %q: not an IANA zone", p.Timezone)
	}
	// pipeline.silent_after: absent turns the pipeline mail off; present, at
	// least 10m (two of Alertmanager's 5-minute repeats can be missed).
	if v := doc.Pipeline.SilentAfter; v != "" {
		if s.PipelineSilentAfter, err = parseDuration(v); err != nil || s.PipelineSilentAfter < 10*time.Minute {
			return s, fmt.Errorf("pipeline.silent_after %q: want a duration of at least 10m", v)
		}
	}
	// boot.state_max_age: how old host_state.prom may be and still give the
	// boot line the stack's state now (boot.go). Absent is 5m; at least 1m
	// (the file is written every 30 s). The same rule is in
	// cmd/alert-policy's validate.
	s.BootStateMaxAge = defaultBootStateMaxAge
	if v := doc.Boot.StateMaxAge; v != "" {
		if s.BootStateMaxAge, err = parseDuration(v); err != nil || s.BootStateMaxAge < time.Minute {
			return s, fmt.Errorf("boot.state_max_age %q: want a duration of at least 1m", v)
		}
	}
	return s, nil
}

// runDaysDoc is mailer.run_days in the policy.
type runDaysDoc struct {
	MaxPerDay  int      `yaml:"max_per_day"`
	MaxPerHour int      `yaml:"max_per_hour"`
	Dates      []string `yaml:"dates"`
}

// loadRunDays checks mailer.run_days (ADR-147 decision 2) into s. With no
// block the run-day caps equal the normal ones and no date is listed. The
// same rules are in cmd/alert-policy's validate.
func loadRunDays(s *Settings, rd *runDaysDoc) error {
	s.RunDayMaxPerDay, s.RunDayMaxPerHour, s.RunDates = s.MaxPerDay, s.MaxPerHour, map[string]bool{}
	if rd == nil {
		return nil
	}
	if rd.MaxPerDay < 1 || rd.MaxPerDay > 50 {
		return fmt.Errorf("mailer.run_days.max_per_day %d: want 1..50", rd.MaxPerDay)
	}
	if rd.MaxPerDay < s.MaxPerDay {
		return fmt.Errorf("mailer.run_days.max_per_day %d: want at least mailer.max_per_day (%d)", rd.MaxPerDay, s.MaxPerDay)
	}
	if rd.MaxPerHour < 1 || rd.MaxPerHour > rd.MaxPerDay {
		return fmt.Errorf("mailer.run_days.max_per_hour %d: want 1..run_days.max_per_day", rd.MaxPerHour)
	}
	if rd.MaxPerHour < s.MaxPerHour {
		return fmt.Errorf("mailer.run_days.max_per_hour %d: want at least mailer.max_per_hour (%d)", rd.MaxPerHour, s.MaxPerHour)
	}
	for _, d := range rd.Dates {
		if _, err := time.Parse("2006-01-02", d); err != nil {
			return fmt.Errorf("mailer.run_days.dates %q: want YYYY-MM-DD", d)
		}
		s.RunDates[d] = true
	}
	s.RunDayMaxPerDay, s.RunDayMaxPerHour = rd.MaxPerDay, rd.MaxPerHour
	return nil
}

// parseDuration accepts Go durations and Prometheus-style days ("2d").
func parseDuration(v string) (time.Duration, error) {
	if n, ok := strings.CutSuffix(v, "d"); ok {
		d, err := strconv.Atoi(n)
		return time.Duration(d) * 24 * time.Hour, err
	}
	return time.ParseDuration(v)
}

func main() {
	addr := flag.String("addr", ":"+strconv.Itoa(ports.AlertMailer), "listen address")
	policy := flag.String("policy", "/etc/alert-mailer/policy.yaml", "observability/alerting/policy.yaml")
	stateDir := flag.String("state-dir", "/var/lib/alert-mailer", "where state.json lives (cap, tickets, outbox)")
	hbAddr := flag.String("heartbeat-addr", ":"+strconv.Itoa(ports.AlertMailerHeartbeat), "heartbeat listen address (used only when HEARTBEAT_HOSTS is set)")
	cmdline.Parse(cmdline.Spec{
		Name:     "alert-mailer",
		Purpose:  "Send alert mail for Alertmanager page and ticket routes; the only mailer in the Kingdom (ADR-100).",
		Examples: []string{"alert-mailer --policy observability/alerting/policy.yaml"},
		Details:  "Relay settings come from the environment: SMTP_SMARTHOST, SMTP_USERNAME, SMTP_PASSWORD.",
	})
	zerolog.TimeFieldFormat = zerolog.TimeFormatUnixMs
	log.Logger = log.With().Str("service", "alert-mailer").Logger()

	cfg, err := loadSettings(*policy)
	if err != nil {
		log.Fatal().Err(err).Msg("alert policy")
	}
	bootFilesFromEnv(&cfg, os.Getenv)
	var sender Sender
	smtpCfg, smtpErr := smtpFromEnv(os.Getenv)
	switch {
	case cfg.Mode == "send" && smtpErr != nil:
		log.Fatal().Err(smtpErr).Msg("mode send needs the relay settings")
	case smtpErr == nil:
		sender = smtpCfg
	}
	m, err := NewMailer(cfg, sender, *stateDir, time.Now)
	if err != nil {
		log.Fatal().Err(err).Msg("state")
	}
	hb, err := heartbeatFromEnv(os.Getenv, time.Now)
	if err != nil {
		log.Fatal().Err(err).Msg("heartbeat")
	}

	reg := metrics.NewRegistry()
	msgs := metrics.NewCounterVec("unheaded_alert_mailer_messages_total",
		"Mails by urgency and outcome: sent, dry-run, capped (held back by max_per_day), capped-hour (by max_per_hour), failed (relay refused; Alertmanager retries)",
		nil, []string{"urgency", "outcome"})
	reg.MustRegister(msgs)
	m.count = func(u, o string) { msgs.WithLabels(metrics.Labels{"urgency": u, "outcome": o}).Inc() }
	registerMailerGauges(reg, m)
	if hb != nil {
		reg.MustRegister(hb.Gauge())
	}

	// alerts.critical on Wotan (ADR-147 Phase 8): off without WOTAN_ADDR.
	crit, err := critFromEnv(os.Getenv, reg)
	if err != nil {
		log.Error().Err(err).Msg("alerts.critical: not published; mail is unaffected")
	}

	// Kingdom audit 2026-12-02 (KA-05): Alertmanager's token on every /v1/
	// route; unset is open, as before, and said so.
	webhookSum, err := webhookTokenFromEnv(os.Getenv)
	if err != nil {
		log.Fatal().Err(err).Msg("WEBHOOK_TOKEN_FILE")
	}
	authOn := 0.0
	if webhookSum != nil {
		authOn = 1
	} else {
		log.Warn().Msg("WEBHOOK_TOKEN_FILE is not set: anyone who reaches this port can page, ticket, mark the pipeline seen and move alerts.critical")
	}
	reg.MustRegister(metrics.NewFuncGauge("unheaded_alert_mailer_webhook_auth",
		"1 when every /v1/ route needs Alertmanager's bearer token (WEBHOOK_TOKEN_FILE), 0 when they are open", nil,
		func() float64 { return authOn }))

	srv := &http.Server{
		Addr:              *addr,
		Handler:           handler(m, reg, crit, webhookSum),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal().Err(err).Msg("HTTP listen failed")
		}
	}()
	var hbSrv *http.Server
	if hb != nil {
		hbSrv = &http.Server{
			Addr:              *hbAddr,
			Handler:           hb.Handler(),
			ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout:       10 * time.Second,
			WriteTimeout:      10 * time.Second,
			IdleTimeout:       60 * time.Second,
			MaxHeaderBytes:    8 << 10,
		}
		go func() {
			if err := hbSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Fatal().Err(err).Msg("heartbeat listen failed")
			}
		}()
		log.Info().Str("addr", *hbAddr).Str("hosts", os.Getenv("HEARTBEAT_HOSTS")).Msg("heartbeat listener started")
	}
	log.Info().Str("addr", *addr).Str("mode", cfg.Mode).Int("max_per_day", cfg.MaxPerDay).
		Bool("relay_configured", sender != nil).Bool("boot_line", cfg.BootEventsFile != "").Msg("alert-mailer started")

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if crit != nil {
		snap := time.NewTicker(snapshotEvery)
		defer snap.Stop()
		go crit.run(ctx, snap.C)
	}
	// Tickets of alerts that ended while the stack was off (Reconcile).
	if am, err := alertmanagerFromEnv(os.Getenv); err != nil {
		log.Error().Err(err).Msg("open tickets are not held against Alertmanager")
	} else {
		look := time.NewTicker(reconcileEvery)
		defer look.Stop()
		go reconcileLoop(ctx, look.C, am, m)
	}
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		if err := m.Tick(); err != nil {
			log.Error().Err(err).Msg("digest not sent; retrying next minute")
		}
		select {
		case <-ctx.Done():
			sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = srv.Shutdown(sctx)
			if hbSrv != nil {
				_ = hbSrv.Shutdown(sctx)
			}
			cancel()
			return
		case <-t.C:
		}
	}
}

// webhookTokenFromEnv reads WEBHOOK_TOKEN_FILE under the heartbeat token's
// rules (not readable by others, 32 bytes at least) and returns its
// SHA-256; nil when unset.
func webhookTokenFromEnv(getenv func(string) string) (*[32]byte, error) {
	path := strings.TrimSpace(getenv("WEBHOOK_TOKEN_FILE"))
	if path == "" {
		return nil, nil
	}
	tok, err := readHeartbeatToken(path)
	if err != nil {
		return nil, fmt.Errorf("webhook token: %w", err)
	}
	sum := sha256.Sum256(tok)
	return &sum, nil
}

// registerMailerGauges puts the mailer's state on /metrics. Every gauge reads
// Mailer.Gauges, which does not wait for a mail in flight.
func registerMailerGauges(reg *metrics.Registry, m *Mailer) {
	reg.MustRegister(metrics.NewFuncGauge("unheaded_alert_mailer_sent_today", "Mails counted against today's cap", nil,
		func() float64 { return float64(m.Gauges().SentToday) }))
	reg.MustRegister(metrics.NewFuncGauge("unheaded_alert_mailer_max_per_day", "Today's daily cap (mailer.max_per_day, or mailer.run_days.max_per_day on a listed run day)", nil,
		func() float64 { return float64(m.Gauges().MaxPerDay) }))
	reg.MustRegister(metrics.NewFuncGauge("unheaded_alert_mailer_open_tickets", "Tickets waiting for the next digest", nil,
		func() float64 { return float64(m.Gauges().OpenTickets) }))
	reg.MustRegister(metrics.NewFuncGauge("unheaded_alert_mailer_pipeline_last_seen_timestamp_seconds",
		"Unix time of the last AlertPipelineHeartbeat Alertmanager handed over (0: none since start of state)", nil,
		func() float64 {
			if t := m.Gauges().PipelineLast; !t.IsZero() {
				return float64(t.UnixNano()) / 1e9
			}
			return 0
		}))
}

// bearer refuses a request whose "Authorization: Bearer" token does not hash
// to sum; with sum nil it lets everything through.
func bearer(sum *[32]byte, next http.Handler) http.Handler {
	if sum == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		got := sha256.Sum256([]byte(tok))
		if !ok || subtle.ConstantTimeCompare(got[:], sum[:]) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="alert-mailer"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func bearerFunc(sum *[32]byte, f http.HandlerFunc) http.Handler { return bearer(sum, f) }

func handler(m *Mailer, reg *metrics.Registry, crit *critPublisher, tokenSum *[32]byte) http.Handler {
	mux := http.NewServeMux()
	ok := httputil.ProbeMethods(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"status":"ok","service":"alert-mailer"}`)
	})
	mux.HandleFunc("/health", ok)
	mux.HandleFunc("/ready", ok)
	mux.Handle("/metrics", metrics.HandlerFor(reg, metrics.DefaultRegistry))
	mux.Handle("GET /v1/status", bearerFunc(tokenSum, func(w http.ResponseWriter, _ *http.Request) {
		httputil.WriteJSON(w, http.StatusOK, m.Status(false))
	}))
	mux.Handle("GET /v1/outbox", bearerFunc(tokenSum, func(w http.ResponseWriter, _ *http.Request) {
		httputil.WriteJSON(w, http.StatusOK, m.Status(true).Outbox)
	}))
	hook := func(f func(Webhook) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var wh Webhook
			if err := httputil.DecodeJSONBody(r, maxWebhookBytes, &wh); err != nil {
				httputil.HandleRequestError(w, err)
				return
			}
			err := f(wh)
			// After the mail decision, never before it and never blocking
			// it: the bus gets the critical alerts (ADR-147 Phase 8), mailed
			// or not.
			go crit.Observe(wh)
			if err != nil {
				// Not counted against the cap; Alertmanager retries.
				log.Error().Err(err).Str("path", r.URL.Path).Msg("mail not sent")
				httputil.WriteError(w, http.StatusServiceUnavailable, "send_failed", "relay refused the mail; retry")
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}
	}
	mux.Handle("POST /v1/alerts/page", bearerFunc(tokenSum, hook(m.Page)))
	mux.Handle("POST /v1/alerts/ticket", bearerFunc(tokenSum, hook(m.Ticket)))
	// The pipeline receipt: the body is read through the same limit and only
	// its arrival counts (pipeline.silent_after, ADR-116 R4).
	mux.Handle("POST /v1/alerts/pipeline", bearerFunc(tokenSum, hook(func(Webhook) error { return m.PipelineSeen() })))
	return httputil.SecurityHeaders(httputil.NewServiceMetrics("alert-mailer").Instrument(mux, mux))
}
