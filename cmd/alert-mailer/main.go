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
//	GET  /v1/line     the daily line as it would be sent now (line.go)
//	POST /v1/alerts/page, /v1/alerts/ticket   Alertmanager webhooks
//	POST /v1/alerts/pipeline   the pipeline receipt (AlertPipelineHeartbeat
//	                           every 5 minutes); none for pipeline.silent_after
//	                           mails "alert pipeline silent" once
//
// With BOOT_EVENTS_FILE set (boots.jsonl of unheaded-boot-event.service,
// through a read-only mount) each boot of the host is one line in the next
// digest, with the stack's state from HOST_STATE_FILE (host_state.prom,
// believed only as HOST_STATE_UID's, root unless set);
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
//
// With BEAT_HOSTS set it takes the wardens' beats on a third listener, TLS
// with a certificate of its own (-beat-addr, beat.go), and judges a silent
// host by itself; with ALERT_MAILER_PEER it shares the day's digest with the
// mailer on the other host (standby.go):
//
//	POST /v1/beat/{host}     Authorization: Bearer <the warden's service token>
//
// It runs in the compose stack (--in-container) or as a host unit
// (deploy/systemd/unheaded-alert-mailer.service); where it may listen, and
// --check-config, are config.go's. GET /ready says whether it can do its
// work (ready.go). Nothing it serves waits for Wotan, Alertmanager or the
// relay (hang_test.go).
package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // the timezone setting must work in a scratch image

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"gopkg.in/yaml.v3"

	"unheaded/pkg/expectations"
	"unheaded/pkg/httputil"
	"unheaded/pkg/logger"
	"unheaded/pkg/metrics"
)

const maxWebhookBytes = 1 << 20

// policyFileMax bounds the policy file.
const policyFileMax = 4 << 20

// loadSettings reads the mailer: block of the alerting policy.
func loadSettings(path string) (Settings, error) {
	data, err := readBounded(path, policyFileMax)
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
			Standby    string      `yaml:"standby_delay"`
			PastCap    *whole      `yaml:"immediate_past_cap"`
			DailyLine  string      `yaml:"daily_line"`
			GapsOn     string      `yaml:"known_gaps_on"`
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
		Beat struct {
			SilentAfter string `yaml:"silent_after"`
			PlannedMax  string `yaml:"planned_max"`
			Immediate   bool   `yaml:"immediate"`
		} `yaml:"beat"`
		Canary struct {
			Alert     string `yaml:"alert"`
			WindowUTC string `yaml:"window_utc"`
		} `yaml:"canary"`
		Promote []struct {
			Alert string `yaml:"alert"`
		} `yaml:"promote"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return Settings{}, fmt.Errorf("%s: %w", path, err)
	}
	p := doc.Mailer
	s := Settings{AlertStackProject: defaultAlertStackProject, Mode: p.Mode, MaxPerDay: p.MaxPerDay, MaxPerHour: p.MaxPerHour, Unread: unreadKeys(data)}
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
	// beat.silent_after, beat.planned_max, beat.immediate and mailer.standby_delay (beat.go,
	// standby.go): read by the mailer alone, acted on only when the
	// environment names hosts. The same rules are in cmd/alert-policy's
	// validate. A window of nothing is refused: a host that is silent after
	// 0s is silent between any two beats, and a standby that waits 0s writes
	// while the primary does.
	s.BeatSilentAfter, s.BeatPlannedMax, s.StandbyDelay, s.BeatImmediate = defaultBeatSilentAfter, defaultBeatPlannedMax, defaultStandbyDelay, doc.Beat.Immediate
	if v := doc.Beat.SilentAfter; v != "" {
		if s.BeatSilentAfter, err = parseDuration(v); err != nil || s.BeatSilentAfter < minBeatSilentAfter || s.BeatSilentAfter > 24*time.Hour {
			return s, fmt.Errorf("beat.silent_after %q: want a duration from %s to 24h", v, minBeatSilentAfter)
		}
	}
	if v := doc.Beat.PlannedMax; v != "" {
		if s.BeatPlannedMax, err = parseDuration(v); err != nil || s.BeatPlannedMax < minBeatPlannedMax || s.BeatPlannedMax > maxBeatPlannedMax {
			return s, fmt.Errorf("beat.planned_max %q: want a duration from 1h to 7d", v)
		}
	}
	if s.BeatPlannedMax < s.BeatSilentAfter {
		return s, fmt.Errorf("beat.planned_max %s is under beat.silent_after %s: a host that was shut down would read as in order between the two", s.BeatPlannedMax, s.BeatSilentAfter)
	}
	if v := p.Standby; v != "" {
		if s.StandbyDelay, err = parseDuration(v); err != nil || s.StandbyDelay < minStandbyDelay || s.StandbyDelay > 6*time.Hour {
			return s, fmt.Errorf("mailer.standby_delay %q: want a duration from %s to 6h", v, minStandbyDelay)
		}
	}
	// mailer.immediate_past_cap: how many mails of the immediate list may go
	// past a spent cap in a day (review 2026-12-25, M1). The same rule is in
	// cmd/alert-policy's validate.
	s.ImmediatePastCap = defaultImmediatePastCap
	if v := p.PastCap; v != nil {
		if *v < 0 || *v > maxImmediatePastCap {
			return s, fmt.Errorf("mailer.immediate_past_cap %d: want 0 to %d", *v, maxImmediatePastCap)
		}
		s.ImmediatePastCap = int(*v)
	}
	// mailer.daily_line and the canary block (line.go, canary.go): the same
	// rules are in cmd/alert-policy's validate, which also makes the rule.
	switch p.DailyLine {
	case "", lineWhenOpen:
		s.DailyLine = lineWhenOpen
	case lineAlways:
		s.DailyLine = lineAlways
	default:
		return s, fmt.Errorf("mailer.daily_line %q: want %s or %s", p.DailyLine, lineWhenOpen, lineAlways)
	}
	if s.GapsOn = p.GapsOn; s.GapsOn == "" {
		s.GapsOn = defaultGapsOn
	}
	if !validGapsOn(s.GapsOn) {
		return s, fmt.Errorf("mailer.known_gaps_on %q: want a weekday in lower case, or %s", p.GapsOn, lineDaily)
	}
	s.Promoted = map[string]bool{}
	for _, pr := range doc.Promote {
		s.Promoted[pr.Alert] = true
	}
	if c := doc.Canary; c.Alert != "" || c.WindowUTC != "" {
		if !alertNameRE.MatchString(c.Alert) || s.Immediate[c.Alert] {
			return s, fmt.Errorf("canary.alert %q: want an alert name that is not on mailer.immediate", c.Alert)
		}
		if s.CanaryFrom, s.CanaryUntil, err = parseCanaryWindow(c.WindowUTC); err != nil {
			return s, err
		}
		s.Canary = c.Alert
	}
	return s, nil
}

// The intrusion allowance when the policy has none, and its ceiling: it is a
// way past the cap, and stays small.
const (
	defaultImmediatePastCap = 4
	maxImmediatePastCap     = 10
)

// The beats' windows when the policy has none, and their floors.
const (
	defaultBeatSilentAfter = 10 * time.Minute
	defaultBeatPlannedMax  = 24 * time.Hour
	minBeatSilentAfter     = 2 * time.Minute
	minBeatPlannedMax      = time.Hour
	maxBeatPlannedMax      = 7 * 24 * time.Hour
	defaultStandbyDelay    = 30 * time.Minute
	minStandbyDelay        = 10 * time.Minute
)

// whole is a whole number: yaml.v3 puts 2.5 into an int as 2.
type whole int

func (w *whole) UnmarshalYAML(n *yaml.Node) error {
	if n.Tag != "!!int" {
		return fmt.Errorf("line %d: %q is not a whole number", n.Line, n.Value)
	}
	return n.Decode((*int)(w))
}

// policyKeys is every key of the policy's blocks the mailer reads from, those
// only cmd/alert-policy reads included.
var policyKeys = map[string][]string{
	"mailer": {"mode", "max_per_day", "max_per_hour", "digest_at", "timezone", "run_days", "delivery", "immediate", "immediate_group_wait", "immediate_group_interval",
		"immediate_key_labels", "immediate_key_window", "webhook_token_file", "standby_delay", "immediate_past_cap", "daily_line", "known_gaps_on"},
	"page":     {"group_wait", "group_interval", "repeat_interval"},
	"pipeline": {"silent_after"},
	"boot":     {"state_max_age"},
	"beat":     {"silent_after", "planned_max", "immediate"},
	"canary":   {"alert", "window_utc"},
}

// unreadKeys is every key under one of those blocks that is none of them. It
// is said and does not stop the mailer: an older mailer under a newer policy
// must still send. --check-config refuses it.
func unreadKeys(policy []byte) []string {
	var doc map[string]yaml.Node
	if yaml.Unmarshal(policy, &doc) != nil {
		return nil
	}
	var out []string
	for block, known := range policyKeys {
		var keys map[string]yaml.Node
		if n, ok := doc[block]; !ok || n.Decode(&keys) != nil {
			continue
		}
		for k := range keys {
			if !contains(known, k) {
				out = append(out, block+"."+k)
			}
		}
	}
	sort.Strings(out)
	return out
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
	for unit, days := range map[string]time.Duration{"d": 1, "w": 7} {
		if n, ok := strings.CutSuffix(v, unit); ok {
			d, err := strconv.Atoi(n)
			return time.Duration(d) * days * 24 * time.Hour, err
		}
	}
	return time.ParseDuration(v)
}

func main() {
	logger.MustStart("alert-mailer")
	os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

// run is main: 0 after a clean stop, 2 for settings that do not hold, 1 for
// a listener that could not be bound or stopped serving.
func run(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	cfg, code, exit := loadConfig(args, getenv, time.Now, stdout, stderr)
	if exit {
		return code
	}
	if cfg.checkOnly {
		return cfg.report(getenv, stdout, stderr)
	}
	// A readiness interval that cannot be used ends the start with nothing open.
	httputil.RequireReadySettings("alert-mailer")
	zerolog.TimeFieldFormat = zerolog.TimeFormatUnixMs
	log.Logger = log.With().Str("service", "alert-mailer").Logger()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	a, err := newApp(ctx, cfg, getenv, time.Now)
	if err != nil {
		log.Error().Err(err).Msg("not started")
		return exitConfig
	}
	if err := a.start(ctx, getenv); err != nil {
		log.Error().Err(err).Msg("listen failed")
		return 1
	}
	log.Info().Strs("addr", cfg.addrs).Str("mode", cfg.settings.Mode).Int("max_per_day", cfg.settings.MaxPerDay).
		Bool("relay_configured", cfg.sender != nil).Bool("boot_line", cfg.settings.BootEventsFile != "").
		Str("role", cfg.role.role).Bool("beats", cfg.beat != nil).Bool("heartbeat", cfg.hb != nil).Msg("alert-mailer started")

	for _, k := range cfg.settings.Unread {
		log.Error().Str("key", k).Str("policy", cfg.policyPath).Msg("the policy has a key this mailer does not read: misspelt, or of a newer version")
	}
	t := time.NewTicker(tickInterval)
	defer t.Stop()
	return a.loop(ctx, t.C)
}

// loop looks at everything at the start and at each tick. It returns 0 when
// ctx ends and 1 when a listener stopped serving. A stop starts no further
// mail, waits for the one in flight and writes the state; what is owed goes at
// the next start.
func (a *app) loop(ctx context.Context, tick <-chan time.Time) int {
	context.AfterFunc(ctx, a.m.stop)
	defer a.m.settle()
	for {
		if err := a.m.Tick(); err != nil {
			log.Error().Err(err).Msg("tick: a mail was not sent or the state was not written; retrying next minute")
		}
		select {
		case <-a.failed:
			a.ls.shutdown(5 * time.Second)
			return 1
		case <-ctx.Done():
			a.ls.shutdown(5 * time.Second)
			return 0
		case <-tick:
		}
	}
}

// app is the mailer with its listeners, built and not yet bound.
type app struct {
	cfg       *runConfig
	m         *Mailer
	reg       *metrics.Registry
	ready     *readyChecks
	ls        *listeners
	probe     *prober
	failed    chan struct{} // a listener stopped serving
	lookEvery time.Duration // how often Alertmanager is asked what fires (startReconcile)
}

// newApp builds everything a configuration asks for and binds nothing. The
// alerts.critical publisher is started here, beside the listeners and never
// before them: nothing served waits for the bus.
func newApp(ctx context.Context, cfg *runConfig, getenv func(string) string, now func() time.Time) (*app, error) {
	m, err := NewMailer(cfg.settings, cfg.mailSender(), cfg.stateDir, now)
	if err != nil {
		return nil, fmt.Errorf("state: %w", err)
	}
	names, pass := readyNames(cfg)
	a := &app{cfg: cfg, m: m, reg: metrics.NewRegistry(), ready: newReadyChecks(names, pass...), failed: make(chan struct{}, 1), lookEvery: reconcileEvery}
	m.ready, m.role, m.registry = a.ready, cfg.role, cfg.registry

	msgs := metrics.NewCounterVec("unheaded_alert_mailer_messages_total",
		"Mails by urgency and outcome: sent, dry-run, capped (held back by max_per_day), capped-hour (by max_per_hour), failed (relay refused; tried again), unconfirmed (the relay had the whole mail and did not answer), unknown (tries at a digest that left no outcome); alert/standby-refused is a webhook a standby did not take",
		nil, []string{"urgency", "outcome"})
	a.reg.MustRegister(msgs)
	// At 0 from the start: a counter born at 1 after a restart shows
	// Prometheus no rise, and the rules on refused mail and on mail volume
	// would not see the first one.
	for _, u := range []string{"page", "ticket"} {
		for _, o := range []string{"sent", "failed", "unconfirmed", "capped-hour"} {
			msgs.WithLabels(metrics.Labels{"urgency": u, "outcome": o})
		}
	}
	m.count = func(u, o string) { msgs.WithLabels(metrics.Labels{"urgency": u, "outcome": o}).Inc() }
	registerMailerGauges(a.reg, m)
	if cfg.hb != nil {
		a.reg.MustRegister(cfg.hb.Gauge())
	}

	// Kingdom audit 2026-12-02 (KA-05): Alertmanager's token on every /v1/
	// route. Unset is open and said so; loadConfig refuses that on an address
	// of the host that is not loopback.
	authOn := 0.0
	if cfg.webhookSum != nil {
		authOn = 1
	} else {
		log.Warn().Msg("WEBHOOK_TOKEN_FILE is not set: anyone who reaches this port can page, ticket, mark the pipeline seen and move alerts.critical")
	}
	a.reg.MustRegister(metrics.NewFuncGauge("unheaded_alert_mailer_webhook_auth",
		"1 when every /v1/ route needs Alertmanager's bearer token (WEBHOOK_TOKEN_FILE), 0 when they are open", nil,
		func() float64 { return authOn }))

	a.ls = &listeners{retry: cfg.bindRetry, ready: a.ready, fatal: func(what string, err error) {
		log.Error().Err(err).Str("listener", what).Msg("listener stopped")
		select {
		case a.failed <- struct{}{}:
		default:
		}
	}}
	// alerts.critical on Wotan (ADR-147 Phase 8): off without WOTAN_ADDR, and
	// on a standby, which takes no alert.
	var crit critObserver
	if !m.refusesAlerts() {
		crit = startCrit(ctx, getenv, a.reg, snapshotEvery)
	}
	web := &http.Server{
		Handler:           handler(m, a.reg, crit, cfg.webhookSum, a.ready),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	for _, addr := range cfg.addrs {
		a.ls.endpoints = append(a.ls.endpoints, &endpoint{what: "webhooks", addr: addr, srv: web})
	}
	if cfg.hb != nil {
		a.ls.endpoints = append(a.ls.endpoints, &endpoint{what: "heartbeat", addr: cfg.hbAddr, srv: &http.Server{
			Handler:           cfg.hb.Handler(),
			ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout:       10 * time.Second,
			WriteTimeout:      10 * time.Second,
			IdleTimeout:       60 * time.Second,
			MaxHeaderBytes:    8 << 10,
		}})
	}
	if cfg.beat != nil {
		beats := newBeats(cfg.beat, cfg.settings.beatWindows(), cfg.stateDir, now)
		beats.saved = func(ok bool) { a.ready.set(readyBeats, ok) }
		m.beats = beats
		for _, c := range beats.collectors() {
			a.reg.MustRegister(c)
		}
		registerRoleGauges(a.reg, m)
		h, err := beats.handler(m.beatAnswer)
		if err != nil {
			return nil, fmt.Errorf("beats: %w", err)
		}
		srv, err := beats.server(h)
		if err != nil {
			return nil, fmt.Errorf("beats: the listener's certificate: %w", err)
		}
		for _, addr := range cfg.beatAddrs {
			a.ls.endpoints = append(a.ls.endpoints, &endpoint{what: "beat", addr: addr, srv: srv, tls: true,
				limit: cfg.beat.maxConns, perSource: cfg.beat.maxPerSrc, turnedAway: beats.turnedAway.Inc})
		}
	}
	a.probe = &prober{ready: a.ready, stateDir: cfg.stateDir, policyPath: cfg.policyPath, relayWait: cfg.relayProbeWait, dial: (&net.Dialer{}).DialContext,
		now: now, lastTick: m.LastTick, tickStale: tickStaleTicks * tickInterval}
	if cfg.beat != nil {
		a.probe.certFrom, a.probe.certUntil = cfg.beat.certFrom, cfg.beat.certUntil
	}
	if cfg.settings.Mode == "send" {
		a.probe.sender = cfg.sender
	}
	return a, nil
}

// start binds every listener and starts the checks /ready reads.
func (a *app) start(ctx context.Context, getenv func(string) string) error {
	if err := a.ls.start(ctx); err != nil {
		return err
	}
	go a.probe.run(ctx, a.cfg.probeEvery, a.cfg.relayProbeEvery)
	if !a.m.refusesAlerts() { // a standby takes no alert and has none to close
		startReconcile(ctx, getenv, a.lookEvery, a.m)
	}
	return nil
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

// tickInterval is the mailer's pace: the digest, the beats' judgement and
// every owed mail are looked at once a tick. /ready's tick check fails when
// the last tick ended more than tickStaleTicks of them ago.
const (
	tickInterval   = time.Minute
	tickStaleTicks = 5
)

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
	reg.MustRegister(metrics.NewFuncGauge("unheaded_alert_mailer_last_tick_timestamp_seconds",
		"Unix time the mailer's last tick ended (0: none since start); a main loop that stopped shows as a time that ages", nil,
		func() float64 {
			if t := m.LastTick(); !t.IsZero() {
				return float64(t.UnixNano()) / 1e9
			}
			return 0
		}))
	reg.MustRegister(metrics.NewFuncGauge("unheaded_alert_mailer_last_delivery_timestamp_seconds",
		"Unix time the relay last accepted a day's digest, from the delivery receipts (0: no receipt)", nil,
		func() float64 {
			if t := m.Gauges().LastDelivery; !t.IsZero() {
				return float64(t.Unix())
			}
			return 0
		}))
	reg.MustRegister(metrics.NewFuncGauge("unheaded_alert_mailer_relay_refused_since_timestamp_seconds",
		"Unix time since which the relay has refused mail that is still owed, or not answered for it (0: the last mail was taken, or nothing is owed)", nil,
		func() float64 {
			if t := m.Gauges().RefusedSince; !t.IsZero() {
				return float64(t.UnixNano()) / 1e9
			}
			return 0
		}))
	reg.MustRegister(metrics.NewFuncGauge("unheaded_alert_mailer_relay_unanswered_mails", "Mails in a row the relay was given whole and did not answer; from two on it counts as broken", nil,
		func() float64 { return float64(m.Gauges().Unanswered) }))
	reg.MustRegister(metrics.NewFuncGauge("unheaded_alert_mailer_owed_pages", "Mails that go at once and have not gone: the relay refused them or did not answer, or the caps or a key's window held them", nil,
		func() float64 { return float64(m.Gauges().OwedAtOnce) }))
}

// registerRoleGauges says which role the mailer acts in for the day's
// digest, and whether both mailers are set to the same one (standby.go).
func registerRoleGauges(reg *metrics.Registry, m *Mailer) {
	for _, role := range []string{expectations.RolePrimary, expectations.RoleStandby} {
		reg.MustRegister(metrics.NewFuncGauge("unheaded_alert_mailer_role",
			"1 on the role this mailer acts in for the day's digest: primary or standby", metrics.Labels{"role": role},
			func() float64 {
				if acting, _ := m.roleGauges(); acting == role {
					return 1
				}
				return 0
			}))
	}
	reg.MustRegister(metrics.NewFuncGauge("unheaded_alert_mailer_role_conflict",
		"1 while both mailers say they have the same role (ALERT_MAILER_ROLE on both hosts): the host whose name sorts first acts as the primary", nil,
		func() float64 {
			if _, conflict := m.roleGauges(); conflict {
				return 1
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

// handler is the webhooks' listener. ready is where /ready reads its answer;
// nil answers as /health does (a Mailer with no checks, in tests).
func handler(m *Mailer, reg *metrics.Registry, crit critObserver, tokenSum *[32]byte, ready *readyChecks) http.Handler {
	mux := http.NewServeMux()
	ok := httputil.ProbeMethods(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"status":"ok","service":"alert-mailer"}`)
	})
	mux.HandleFunc("/health", ok)
	if ready != nil {
		mux.HandleFunc("/ready", ready.handler())
	} else {
		mux.HandleFunc("/ready", ok)
	}
	mux.Handle("/metrics", metrics.HandlerFor(reg, metrics.DefaultRegistry))
	mux.Handle("GET /v1/status", bearerFunc(tokenSum, func(w http.ResponseWriter, _ *http.Request) {
		httputil.WriteJSON(w, http.StatusOK, m.Status(false))
	}))
	mux.Handle("GET /v1/outbox", bearerFunc(tokenSum, func(w http.ResponseWriter, _ *http.Request) {
		httputil.WriteJSON(w, http.StatusOK, m.Status(true).Outbox)
	}))
	mux.Handle("GET /v1/line", bearerFunc(tokenSum, func(w http.ResponseWriter, _ *http.Request) {
		httputil.WriteJSON(w, http.StatusOK, m.Line())
	}))
	hook := func(f func(Webhook) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if m.refusesAlerts() {
				// 503, not 4xx: Alertmanager counts it as a failed
				// notification and its own rule says so.
				m.count("alert", "standby-refused")
				httputil.WriteError(w, http.StatusServiceUnavailable, "standby", "this mailer is the standby: it takes no alert")
				return
			}
			var wh Webhook
			if err := httputil.DecodeJSONBody(r, maxWebhookBytes, &wh); err != nil {
				httputil.HandleRequestError(w, err)
				return
			}
			err := f(wh)
			// After the mail decision, never before it and never blocking
			// it: the bus gets the critical alerts (ADR-147 Phase 8), mailed
			// or not.
			if crit != nil {
				crit.ObserveAsync(wh)
			}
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
