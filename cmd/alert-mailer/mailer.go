// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"

	"unheaded/pkg/expectations"
)

// Alert is one alert in an Alertmanager webhook (payload version 4).
type Alert struct {
	Status      string            `json:"status"`
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	StartsAt    time.Time         `json:"startsAt"`
	EndsAt      time.Time         `json:"endsAt"`
	Fingerprint string            `json:"fingerprint"`
}

// Webhook is Alertmanager's webhook body; only the fields used here.
type Webhook struct {
	Version string  `json:"version"`
	Status  string  `json:"status"`
	Alerts  []Alert `json:"alerts"`
}

// Message is one mail.
type Message struct {
	Urgency string // page, ticket (the digest)
	Subject string
	Body    string
}

// Sender delivers one message. nil in dry-run.
type Sender interface {
	Send(Message) error
}

// Settings is the mailer: block of observability/alerting/policy.yaml.
type Settings struct {
	Mode       string // dry-run or send
	MaxPerDay  int
	MaxPerHour int           // 0: no hourly cap
	Reminder   time.Duration // re-mail a page still burning after this long
	DigestH    int
	DigestM    int
	Loc        *time.Location
	// Run days (ADR-147 decision 2, mailer.run_days): on a listed date
	// (YYYY-MM-DD in Loc) these caps replace MaxPerDay and MaxPerHour.
	RunDayMaxPerDay  int
	RunDayMaxPerHour int
	RunDates         map[string]bool
	// PipelineSilentAfter (pipeline.silent_after): with no pipeline receipt
	// from Alertmanager for this long, mail once that the alert path is
	// silent (ADR-116 R4, ADR-147 stage 1). 0 turns it off.
	PipelineSilentAfter time.Duration
	// Delivery (mailer.delivery; Stevie, 2026-11-17: "one digest email per
	// day"). "digest": the digest is the only mail; a page is recorded and
	// leads it, and a silent alert path is its first line. "" or
	// "immediate": pages are mailed at once, tickets wait for the digest.
	Delivery string
	// Immediate (mailer.immediate): alerts mailed at once whatever Delivery
	// says: an intrusion, an indicator of compromise.
	Immediate map[string]bool
	// ImmediateKeyLabels (mailer.immediate_key_labels; ADR-154 D8, Kingdom
	// audit KA-10, Stevie 2026-12-07): an immediate page is told apart by
	// these labels as well as its name, so a second decoy touched, or the
	// canary shown to a second service, while the first still fires is
	// news and mailed. Empty: by name only, as before.
	ImmediateKeyLabels []string
	// ImmediateKeyWindow (mailer.immediate_key_window): a key mailed less
	// than this long ago is not news again when it fires again: one page
	// per decoy and source an hour. 0: news whenever it starts firing.
	ImmediateKeyWindow time.Duration
	// Boots in the digest (boot.go; decision pack 2026-11-18 row 22).
	// BootEventsFile (BOOT_EVENTS_FILE) is boots.jsonl from
	// scripts/monitoring/boot-event.sh; "" turns the boot line off.
	// HostStateFile (HOST_STATE_FILE) is host_state.prom, for the stack's
	// state now; "" leaves the line with what the boot recorded.
	// BootStateMaxAge (boot.state_max_age) is how old host_state.prom may be
	// and still be "now"; 0 is the default, 5m.
	BootEventsFile  string
	HostStateFile   string
	BootStateMaxAge time.Duration
	// Beats (beat.go, standby.go). BeatSilentAfter (beat.silent_after): a
	// host whose warden has sent no beat for this long is silent; absent is
	// 10m. BeatImmediate (beat.immediate): the standby mails at once, once an
	// outage, when the primary's host is silent or says its alert path is
	// down; absent is false, and then the next digest says it. StandbyDelay
	// (mailer.standby_delay): the standby's digest waits this long after
	// digest_at, and the primary gives the day up after half of it; absent is
	// 30m. None is read unless the environment names hosts (BEAT_HOSTS).
	BeatSilentAfter time.Duration
	BeatImmediate   bool
	StandbyDelay    time.Duration
}

// digestOnly reports whether the digest is the only mail.
func (s Settings) digestOnly() bool { return s.Delivery == "digest" }

// OutboxEntry records what was mailed, or would have been, or was held back.
type OutboxEntry struct {
	Time    time.Time `json:"time"`
	Urgency string    `json:"urgency"`
	Outcome string    `json:"outcome"` // sent, dry-run, capped, capped-hour, failed, unchanged (not mailed: nothing new), digest (a page kept for the day's digest), yielded (the primary gave the day's digest up to the standby), standby-held (the standby cannot tell whether the primary sent)
	Subject string    `json:"subject"`
	Body    string    `json:"body"`
}

const outboxKeep = 50

// stateFileMax bounds state.json: fifty mails in the outbox and the open
// tickets are far under it.
const stateFileMax = 16 << 20

// pipelineOverCapPerDay bounds the alert-pipeline mails (silent, back) that
// may go past a spent cap in one day: two outages, each mailed and answered.
const pipelineOverCapPerDay = 4

// state survives restarts (state.json in the state dir): a restart must not
// reset the daily cap or forget the open tickets.
type state struct {
	Day             string               `json:"day"`               // YYYY-MM-DD in Settings.Loc
	Sent            int                  `json:"sent"`              // mails counted against today's cap
	Hour            string               `json:"hour"`              // YYYY-MM-DDTHH in Settings.Loc
	HourSent        int                  `json:"hour_sent"`         // mails counted against this hour's cap
	Held            int                  `json:"held"`              // mails the cap held back today
	HeldSinceDigest int                  `json:"held_since_digest"` // reported, then reset, by the digest
	LastDigest      string               `json:"last_digest"`       // day the digest last ran
	Tickets         map[string]Alert     `json:"tickets"`           // open tickets by fingerprint
	Urgent          map[string]bool      `json:"urgent,omitempty"`  // open entries that came as pages (delivery: digest): they lead the digest
	Resolved        []string             `json:"resolved"`          // tickets resolved since the last digest
	Outbox          []OutboxEntry        `json:"outbox"`
	PageFiring      []string             `json:"page_firing"`               // SLOs the last page mail reported burning
	PageMailedAt    time.Time            `json:"page_mailed_at"`            // when
	PageKeyMailed   map[string]time.Time `json:"page_key_mailed,omitempty"` // keyed immediate pages: when each was last mailed as news
	PipelineLast    time.Time            `json:"pipeline_last"`             // last pipeline receipt from Alertmanager
	PipelineAlerted bool                 `json:"pipeline_alerted"`          // the silent mail went out; the back mail is owed
	PipelineOverCap int                  `json:"pipeline_over_cap"`         // pipeline mails sent past a spent cap today
	BootsReported   []string             `json:"boots_reported,omitempty"`  // boot ids a delivered digest carried (boot.go)
	// Two mailers (standby.go). DigestYielded: the day whose digest this
	// primary gave up to the standby. DigestHeld: the day the standby wrote
	// down, once, that it cannot tell whether the primary sent.
	DigestYielded string                 `json:"digest_yielded,omitempty"`
	DigestHeld    string                 `json:"digest_held,omitempty"`
	BeatOpen      map[string]beatFinding `json:"beat_open,omitempty"`   // hosts held as silent or with their alert path down
	BeatMailed    map[string]time.Time   `json:"beat_mailed,omitempty"` // when the mail at once for a host last went out
}

// Mailer turns Alertmanager webhooks into at most Settings.MaxPerDay mails a
// day: pages at once, tickets in one digest at Settings.DigestH:DigestM.
type Mailer struct {
	mu        sync.Mutex
	cfg       Settings
	send      Sender
	now       func() time.Time
	statePath string
	st        state
	count     func(urgency, outcome string)
	started   time.Time // the pipeline's grace runs from here after a start
	gauges    atomic.Pointer[Gauges]
	// Set once before the first Tick, by main: the beats this mailer takes
	// (nil: none), who it is among the hosts, and where it says whether it
	// can do its work (nil: nowhere).
	beats        *Beats
	role         roleConfig
	ready        *readyChecks
	ticked       bool // a tick has ended with the state written
	saveFailed   bool // the last write of the state did not hold: the next tick tries again
	noSync       bool // tests: the state is written without waiting for the disk
	conflictSaid bool // the role conflict is in the log
}

// Gauges is what /metrics shows of the mailer's state.
type Gauges struct {
	SentToday    int
	MaxPerDay    int
	OpenTickets  int
	PipelineLast time.Time
	LastDigest   string // the last day whose digest was dealt with
}

// publish copies the gauges out of the state. Called with m.mu held, last in
// every method that changes the state.
func (m *Mailer) publish() {
	m.rollDay()
	maxDay, _ := m.caps()
	m.gauges.Store(&Gauges{SentToday: m.st.Sent, MaxPerDay: maxDay, OpenTickets: len(m.st.Tickets), PipelineLast: m.st.PipelineLast, LastDigest: m.st.LastDigest})
}

// Gauges never waits for a mail in flight. Page and Tick hold m.mu across the
// whole conversation with the relay, which is up to a minute when the relay
// does not answer and longer while Alertmanager retries; a scrape that waited
// made the mailer look down exactly then. With the lock free the copy is
// refreshed first (the day may have turned with no webhook in between); with
// it held the last copy is returned, which is the state before that mail.
func (m *Mailer) Gauges() Gauges {
	if m.mu.TryLock() {
		m.publish()
		m.mu.Unlock()
	}
	return *m.gauges.Load()
}

// NewMailer loads state from dir (an empty state when there is none).
func NewMailer(cfg Settings, send Sender, dir string, now func() time.Time) (*Mailer, error) {
	if cfg.Mode == "send" && send == nil {
		return nil, errors.New("mode send needs an SMTP sender")
	}
	m := &Mailer{cfg: cfg, send: send, now: now, statePath: filepath.Join(dir, "state.json"), count: func(string, string) {}, started: now(),
		role: roleConfig{role: expectations.RolePrimary}}
	data, err := readBounded(m.statePath, stateFileMax)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(data, &m.st); err != nil {
			return nil, fmt.Errorf("%s: %w", m.statePath, err)
		}
	}
	if m.st.Tickets == nil {
		m.st.Tickets = map[string]Alert{}
	}
	m.publish()
	return m, nil
}

func (m *Mailer) today() string { return m.now().In(m.cfg.Loc).Format("2006-01-02") }

// rollDay resets the cap at local midnight.
func (m *Mailer) rollDay() {
	if d := m.today(); d != m.st.Day {
		m.st.Day, m.st.Sent, m.st.Held, m.st.PipelineOverCap = d, 0, 0, 0
	}
}

// rollHour resets the hourly count when the hour in Settings.Loc changes.
func (m *Mailer) rollHour() {
	if h := m.now().In(m.cfg.Loc).Format("2006-01-02T15"); h != m.st.Hour {
		m.st.Hour, m.st.HourSent = h, 0
	}
}

// caps returns today's daily and hourly caps: the run-day caps on a listed
// run day, the normal ones otherwise. A run-day cap never lowers a cap.
func (m *Mailer) caps() (day, hour int) {
	day, hour = m.cfg.MaxPerDay, m.cfg.MaxPerHour
	if m.cfg.RunDates[m.today()] {
		day, hour = max(day, m.cfg.RunDayMaxPerDay), max(hour, m.cfg.RunDayMaxPerHour)
	}
	return day, hour
}

// held reports whether a cap kept the mail back.
func held(o string) bool { return o == "capped" || o == "capped-hour" }

// save writes the state, and tells /ready whether it could: a mailer that
// cannot remember a mail counts it twice, or not at all, after a restart.
func (m *Mailer) save() error {
	err := m.write()
	m.saveFailed = err != nil
	m.ready.set(readyState, err == nil)
	return err
}

func (m *Mailer) write() error {
	data, err := json.MarshalIndent(m.st, "", "  ")
	if err != nil {
		return err
	}
	return replaceFile(m.statePath, data, 0o600, !m.noSync)
}

func (m *Mailer) record(msg Message, outcome string) {
	log.Info().Str("urgency", msg.Urgency).Str("outcome", outcome).Str("subject", msg.Subject).Msg("alert-mail")
	m.st.Outbox = append(m.st.Outbox, OutboxEntry{Time: m.now().UTC(), Urgency: msg.Urgency, Outcome: outcome, Subject: msg.Subject, Body: msg.Body})
	if n := len(m.st.Outbox); n > outboxKeep {
		m.st.Outbox = m.st.Outbox[n-outboxKeep:]
	}
	m.count(msg.Urgency, outcome)
}

// deliver applies the cap, then sends (or, in dry-run, only records), and
// returns the outcome. A send error is returned, uncounted, so Alertmanager
// retries the webhook. Called with m.mu held.
func (m *Mailer) deliver(msg Message) (string, error) {
	return m.deliverCapped(msg, false)
}

// deliverPipeline is deliver for the alert-pipeline mails. Nothing retries
// them (Alertmanager is the thing that is down), and a cap spent by the
// incident's own pages would lose the one mail that says no alert can reach
// you (review 2026-11-15, REV-1). They go past a spent cap, still counted,
// at most pipelineOverCapPerDay a day. Called with m.mu held.
func (m *Mailer) deliverPipeline(msg Message) (string, error) {
	m.rollDay()
	return m.deliverCapped(msg, m.st.PipelineOverCap < pipelineOverCapPerDay)
}

// deliverCapped is deliver; pastCap sends even when a cap is spent.
func (m *Mailer) deliverCapped(msg Message, pastCap bool) (string, error) {
	m.rollDay()
	m.rollHour()
	maxDay, maxHour := m.caps()
	overHour := maxHour > 0 && m.st.HourSent >= maxHour
	overDay := m.st.Sent >= maxDay
	if overHour && !pastCap {
		m.st.Held++
		m.st.HeldSinceDigest++
		m.record(msg, "capped-hour")
		return "capped-hour", m.save()
	}
	if overDay && !pastCap {
		m.st.Held++
		m.st.HeldSinceDigest++
		m.record(msg, "capped")
		return "capped", m.save()
	}
	over := overHour || overDay
	n := m.st.Sent + 1
	if over {
		msg.Body += fmt.Sprintf("\n--\nMail %d today, past the cap of %d (%s): the alert path itself is the news.", n, maxDay, m.cfg.Mode)
	} else {
		msg.Body += fmt.Sprintf("\n--\nMail %d of at most %d today (%s).", n, maxDay, m.cfg.Mode)
		if n == maxDay {
			msg.Body += " This is the last one: anything else today is held back and counted in the next digest."
		}
	}
	outcome := "dry-run"
	if m.cfg.Mode == "send" {
		err := m.send.Send(msg)
		m.ready.set(readySend, err == nil)
		if err == nil {
			m.ready.set(readyRelay, true) // a mail it took is better word than a greeting
		}
		if err != nil {
			m.record(msg, "failed")
			_ = m.save()
			return "failed", err
		}
		outcome = "sent"
	}
	m.st.Sent = n
	m.st.HourSent++
	if over {
		m.st.PipelineOverCap++
	}
	m.record(msg, outcome)
	// The mail is out. A state that cannot be written is no failed mail: told
	// it is, the caller sends the same mail again until the cap is spent, and
	// the cap then holds back the next real one.
	if err := m.save(); err != nil {
		log.Error().Err(err).Str("subject", msg.Subject).Msg("mail handed over, state not written: a restart before it is may repeat it")
	}
	return outcome, nil
}

// Page mails an Alertmanager page notification only when it says something
// new: an SLO starts burning, or everything has stopped. Tier changes and
// partial recoveries are recorded as "unchanged", not mailed; a page still
// burning after Settings.Reminder is mailed again. One incident: two mails.
func (m *Mailer) Page(w Webhook) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	defer m.publish()
	if m.cfg.digestOnly() {
		// Only the alerts on the immediate list are mailed now; the rest
		// are kept, as tickets are, and lead the digest.
		var now, later []Alert
		for _, a := range w.Alerts {
			if m.cfg.Immediate[a.Labels["alertname"]] {
				now = append(now, a)
			} else {
				later = append(later, a)
			}
		}
		for _, a := range later {
			if _, open := m.st.Tickets[ticketKey(a)]; !open && a.Status != "resolved" {
				m.record(Message{Urgency: "page", Subject: "[page] " + name(a) + ": firing"}, "digest")
			}
		}
		m.keep(later, true)
		if len(now) == 0 {
			return m.save()
		}
		w.Alerts = now
	}
	firing, resolved := split(w.Alerts)
	if len(firing)+len(resolved) == 0 {
		return nil
	}
	now := m.now()
	names := m.pageNames(firing)
	// An SLO page says its budget is burning; a promoted cause alert (no slo
	// label, e.g. HeartbeatMissing) only that it fires.
	what := ": firing"
	for _, a := range firing {
		if a.Labels["slo"] != "" {
			what = ": error budget burning"
		}
	}
	subject := "[page] " + strings.Join(names, ", ") + what
	newSLO := false
	for _, n := range names {
		newSLO = newSLO || (!contains(m.st.PageFiring, n) && !m.keyMailedRecently(n, now))
	}
	switch {
	case len(firing) == 0 && len(m.st.PageFiring) == 0:
		return nil // a resolution nobody was told about
	case len(firing) == 0:
		subject = "[resolved] " + strings.Join(m.st.PageFiring, ", ")
	case newSLO:
	case now.Sub(m.st.PageMailedAt) >= m.cfg.Reminder:
		subject = "[still burning] " + strings.Join(names, ", ")
	default:
		m.st.PageFiring = names
		m.record(Message{Urgency: "page", Subject: subject}, "unchanged")
		return m.save()
	}
	var b strings.Builder
	if len(firing) > 0 {
		b.WriteString("Burning now:\n\n")
		for _, a := range firing {
			writeAlert(&b, a)
		}
	}
	if len(resolved) > 0 {
		b.WriteString("Resolved:\n\n")
		for _, a := range resolved {
			fmt.Fprintf(&b, "- %s%s, since %s\n", name(a), tierNote(a), a.StartsAt.In(m.cfg.Loc).Format("Jan 2 15:04"))
		}
		b.WriteString("\n")
	}
	b.WriteString(footer)
	outcome, err := m.deliver(Message{Urgency: "page", Subject: subject, Body: b.String()})
	if err == nil && !held(outcome) {
		m.st.PageFiring, m.st.PageMailedAt = names, now
		if newSLO {
			m.markKeysMailed(names, now)
		}
		err = m.save()
	}
	return err
}

// Ticket keeps the open-ticket list current; nothing is mailed until the digest.
func (m *Mailer) Ticket(w Webhook) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	defer m.publish()
	m.keep(w.Alerts, false)
	return m.save()
}

// ticketKey names one alert in the open list.
func ticketKey(a Alert) string {
	if a.Fingerprint != "" {
		return a.Fingerprint
	}
	return a.Labels["slo"] + "/" + a.Labels["tier"] + "/" + a.Labels["alertname"]
}

// keep opens, refreshes or resolves alerts in the list the digest reports.
// Called with m.mu held; the caller saves.
func (m *Mailer) keep(alerts []Alert, urgent bool) {
	for _, a := range alerts {
		key := ticketKey(a)
		if a.Status == "resolved" {
			if _, open := m.st.Tickets[key]; open {
				delete(m.st.Tickets, key)
				delete(m.st.Urgent, key)
				m.st.Resolved = append(m.st.Resolved, fmt.Sprintf("%s%s, open since %s",
					name(a), tierNote(a), a.StartsAt.In(m.cfg.Loc).Format("Jan 2 15:04")))
			}
			continue
		}
		m.st.Tickets[key] = a
		if urgent {
			if m.st.Urgent == nil {
				m.st.Urgent = map[string]bool{}
			}
			m.st.Urgent[key] = true
		}
	}
}

// PipelineSeen records a pipeline receipt: Alertmanager handed over its
// AlertPipelineHeartbeat, so Prometheus evaluates, Alertmanager routes and
// the route reaches here. After a silent mail it mails, once, that receipts
// are back.
func (m *Mailer) PipelineSeen() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	defer m.publish()
	now := m.now()
	m.st.PipelineLast = now
	if m.st.PipelineAlerted && m.cfg.digestOnly() {
		m.st.PipelineAlerted = false
		m.st.Resolved = append(m.st.Resolved, "alert pipeline silent, receipts back at "+now.In(m.cfg.Loc).Format("Jan 2 15:04"))
		m.record(Message{Urgency: "page", Subject: "[page] alert pipeline back"}, "digest")
		return m.save()
	}
	if m.st.PipelineAlerted {
		m.st.PipelineAlerted = false
		if _, err := m.deliverPipeline(Message{Urgency: "page", Subject: "[page] alert pipeline back",
			Body: fmt.Sprintf("alert pipeline back: receipts from Alertmanager resumed at %s.\n\n%s",
				now.In(m.cfg.Loc).Format("Jan 2 15:04 MST"), footer)}); err != nil {
			m.st.PipelineAlerted = true // owed again: the next receipt retries
			_ = m.save()
			return err
		}
	}
	return m.save()
}

// PipelineLast is the time of the last pipeline receipt (zero: none yet).
func (m *Mailer) PipelineLast() time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.st.PipelineLast
}

// pipelineCheck mails once when no receipt has come for
// PipelineSilentAfter, counted from the last receipt or from this start,
// whichever is later. A rule cannot report that its own evaluator is down;
// the mailer can. Called with m.mu held.
func (m *Mailer) pipelineCheck() error {
	if m.cfg.PipelineSilentAfter <= 0 || m.st.PipelineAlerted {
		return nil
	}
	since := m.st.PipelineLast
	if m.started.After(since) {
		since = m.started
	}
	if m.now().Sub(since) <= m.cfg.PipelineSilentAfter {
		return nil
	}
	m.st.PipelineAlerted = true
	if m.cfg.digestOnly() {
		// Not a mail of its own: the digest says it (Tick), and goes out
		// for it even with nothing else open.
		m.record(Message{Urgency: "page", Subject: "[page] alert pipeline silent"}, "digest")
		return m.save()
	}
	last := m.pipelineLastText()
	_, err := m.deliverPipeline(Message{Urgency: "page", Subject: "[page] alert pipeline silent",
		Body: fmt.Sprintf("alert pipeline silent: no heartbeat from Alertmanager since %s; Prometheus, Alertmanager or the route is down.\n"+
			"Until it is back, no alert can reach you.\n  Runbook: runbooks/observe/alert-pipeline-silent.yaml\n\n%s", last, footer)})
	if err != nil {
		m.st.PipelineAlerted = false // the relay refused: the next tick retries
		_ = m.save()
		return err
	}
	return m.save()
}

// pipelineLastText is when the last pipeline receipt came, for a person.
func (m *Mailer) pipelineLastText() string {
	if m.st.PipelineLast.IsZero() {
		return "never since this start"
	}
	return m.st.PipelineLast.In(m.cfg.Loc).Format("Jan 2 15:04 MST")
}

// Tick checks the alert pipeline, then sends the day's digest once it is
// due. Nothing open, nothing resolved, nothing held back and no boot to
// report means no digest. Under delivery: digest the pages lead it and a
// silent alert path is its first line. A boot of the host not yet reported
// is one plain line after that, under either delivery (boot.go).
func (m *Mailer) Tick() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	defer m.publish()
	err := m.tick()
	// /ready is 503 until one tick has ended with the state written: a
	// mailer whose state directory is not writable is found at its start.
	if !m.ticked || m.saveFailed {
		serr := m.save()
		if serr == nil && !m.ticked {
			m.ticked = true
			m.ready.set(readyTick, true)
		}
		if err == nil {
			err = serr
		}
	}
	return err
}

// tick is Tick's work. Called with m.mu held.
func (m *Mailer) tick() error {
	// A standby takes no alert, so it has no pipeline whose silence it
	// could report.
	if !m.refusesAlerts() {
		if err := m.pipelineCheck(); err != nil {
			return err
		}
	}
	if err := m.beatCheck(); err != nil {
		return err
	}
	now := m.now().In(m.cfg.Loc)
	due := time.Date(now.Year(), now.Month(), now.Day(), m.cfg.DigestH, m.cfg.DigestM, 0, 0, m.cfg.Loc)
	if now.Before(due) || m.st.LastDigest == m.today() {
		return nil
	}
	// With another mailer named, whose turn the day's digest is (standby.go).
	turn := m.digestTurn(now, due)
	acting, conflict := m.actingRole(m.peerView(now))
	fromStandby := m.role.peer != "" && acting == expectations.RoleStandby
	silent := m.cfg.digestOnly() && m.st.PipelineAlerted && !m.refusesAlerts()
	boots := m.pendingBoots()
	beatBits, beatLines := m.beatDigest(now)
	quiet := len(m.st.Tickets) == 0 && len(m.st.Resolved) == 0 && m.st.HeldSinceDigest == 0 && !silent && len(boots.ids) == 0 && len(beatLines) == 0
	// Two mailers set to the same role: the one whose host name sorts first
	// says so every day, the other whenever it writes anyway.
	if conflict && m.role.host < m.role.peer {
		quiet = false
	}
	switch {
	case turn == turnWait:
		return nil
	case turn == turnDone:
		// The other mailer dealt with today. What is open here stays open
		// and leads the next digest this mailer sends.
		m.st.LastDigest = m.today()
		return m.save()
	case quiet && !fromStandby:
		// Nothing to say is dealt with whenever it is found, inside the
		// primary's time or after it: no mail is owed, so none can be
		// doubled, and the standby must not read a quiet day as a primary
		// that failed.
		m.st.LastDigest = m.today()
		return m.save()
	case turn == turnYield:
		if m.st.DigestYielded == m.today() {
			return nil
		}
		m.st.DigestYielded = m.today()
		m.record(Message{Urgency: "ticket", Subject: "[digest] not sent inside this mailer's time: the day is the standby's on " + m.role.peer}, "yielded")
		return m.save()
	case turn == turnHeldBack:
		if m.st.DigestHeld == m.today() {
			return nil
		}
		m.st.DigestHeld = m.today()
		m.record(Message{Urgency: "ticket", Subject: "[digest] held by the standby: no word from " + m.role.peer + " on whether it sent today's"}, "standby-held")
		return m.save()
	}
	// Kept pages (delivery: digest) lead; tickets follow.
	var urgent, open []Alert
	for key, a := range m.st.Tickets {
		if m.st.Urgent[key] {
			urgent = append(urgent, a)
		} else {
			open = append(open, a)
		}
	}
	for _, l := range [][]Alert{urgent, open} {
		sort.Slice(l, func(i, j int) bool {
			return name(l[i])+l[i].Labels["tier"] < name(l[j])+l[j].Labels["tier"]
		})
	}
	var b strings.Builder
	subject := fmt.Sprintf("[digest] %d open", len(urgent)+len(open))
	if len(urgent) > 0 {
		subject += fmt.Sprintf(" (%d urgent)", len(urgent))
	}
	if silent {
		subject += ", alert pipeline silent"
		fmt.Fprintf(&b, "Alert pipeline silent: no heartbeat from Alertmanager since %s; Prometheus, Alertmanager or the route is down.\n"+
			"Until it is back, no alert can reach you.\n  Runbook: runbooks/observe/alert-pipeline-silent.yaml\n\n", m.pipelineLastText())
	}
	if conflict {
		subject += ", both mailers set " + m.role.role
		b.WriteString(m.conflictNote())
	}
	if fromStandby {
		subject += ", from the standby on " + m.role.host
		b.WriteString(m.standbyNote(now))
	}
	if len(beatLines) > 0 {
		subject += beatBits
		b.WriteString("Urgent, by the hosts' beats (wiki/Alerting.md#beats):\n\n" + joinLines(beatLines) + "\n")
	}
	if len(boots.ids) > 0 {
		subject += boots.subject()
		for _, l := range boots.lines {
			b.WriteString(l + "\n")
		}
		b.WriteString("\n")
	}
	if len(urgent) > 0 {
		b.WriteString("Urgent (a page: mailed at once under delivery: immediate):\n\n")
		for _, a := range urgent {
			writeAlert(&b, a)
		}
	}
	if len(open) > 0 {
		b.WriteString("Open (worth a look this week):\n\n")
		for _, a := range open {
			writeAlert(&b, a)
		}
	}
	if len(m.st.Resolved) > 0 {
		subject += fmt.Sprintf(", %d resolved", len(m.st.Resolved))
		b.WriteString("Resolved since the last digest:\n\n")
		for _, r := range m.st.Resolved {
			b.WriteString("- " + r + "\n")
		}
		b.WriteString("\n")
	}
	if h := m.st.HeldSinceDigest; h > 0 {
		subject += fmt.Sprintf(", %d held back", h)
		fmt.Fprintf(&b, "%d mail(s) were held back by a cap since the last digest; see /v1/outbox.\n\n", h)
	}
	b.WriteString(footer)
	outcome, err := m.deliver(Message{Urgency: "ticket", Subject: subject, Body: b.String()})
	if err != nil {
		return err
	}
	// A capped digest keeps its news for the next one, boots included.
	if !held(outcome) {
		m.st.Resolved = nil
		m.st.HeldSinceDigest = 0
		m.bootsReported(boots)
	}
	m.st.LastDigest = m.today()
	return m.save()
}

// Status is a summary for /v1/status.
type Status struct {
	Mode        string        `json:"mode"`
	Delivery    string        `json:"delivery"` // digest or immediate
	Day         string        `json:"day"`
	SentToday   int           `json:"sent_today"`
	MaxPerDay   int           `json:"max_per_day"`
	HeldToday   int           `json:"held_today"`
	OpenTickets int           `json:"open_tickets"`
	LastDigest  string        `json:"last_digest"`
	Outbox      []OutboxEntry `json:"outbox,omitempty"`
	// With beats (beat.go, standby.go): the role this mailer acts in for
	// the day's digest, and the state it holds each expected host in.
	Role  string            `json:"role,omitempty"`
	Hosts map[string]string `json:"hosts,omitempty"`
}

func (m *Mailer) Status(withOutbox bool) Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rollDay()
	maxDay, _ := m.caps()
	delivery := "immediate"
	if m.cfg.digestOnly() {
		delivery = "digest"
	}
	s := Status{Mode: m.cfg.Mode, Delivery: delivery, Day: m.st.Day, SentToday: m.st.Sent, MaxPerDay: maxDay, HeldToday: m.st.Held,
		OpenTickets: len(m.st.Tickets), LastDigest: m.st.LastDigest}
	if withOutbox {
		s.Outbox = append([]OutboxEntry(nil), m.st.Outbox...)
	}
	if m.beats != nil {
		now := m.now()
		s.Role, _ = m.actingRole(m.peerView(now))
		s.Hosts = map[string]string{}
		for _, v := range m.beats.views(now) {
			s.Hosts[v.Host] = v.State
		}
	}
	return s
}

const footer = `What is firing: Alertmanager on west, :9093.
Working on it, or a planned outage: scripts/monitoring/maintenance.sh 1h "why".
Tune what notifies: observability/alerting/policy.yaml.
`

func split(as []Alert) (firing, resolved []Alert) {
	for _, a := range as {
		if a.Status == "resolved" {
			resolved = append(resolved, a)
		} else {
			firing = append(firing, a)
		}
	}
	return firing, resolved
}

func name(a Alert) string {
	if s := a.Labels["slo"]; s != "" {
		return s
	}
	return a.Labels["alertname"]
}

// pageKey is name(a), and for an immediate alert with any of
// Settings.ImmediateKeyLabels also those labels' values:
// DecoyBaitRead{decoy=web,host=east}. Labels are taken in the configured
// order, an absent one is left out.
func (m *Mailer) pageKey(a Alert) string {
	n := name(a)
	if len(m.cfg.ImmediateKeyLabels) == 0 || !m.cfg.Immediate[a.Labels["alertname"]] {
		return n
	}
	var parts []string
	for _, l := range m.cfg.ImmediateKeyLabels {
		if v := a.Labels[l]; v != "" {
			parts = append(parts, l+"="+v)
		}
	}
	if len(parts) == 0 {
		return n
	}
	return n + "{" + strings.Join(parts, ",") + "}"
}

// keyed reports whether a page name carries labels (pageKey).
func keyed(n string) bool { return strings.HasSuffix(n, "}") }

// keyMailedRecently reports whether a keyed page was mailed as news less
// than Settings.ImmediateKeyWindow ago.
func (m *Mailer) keyMailedRecently(n string, now time.Time) bool {
	if m.cfg.ImmediateKeyWindow <= 0 || !keyed(n) {
		return false
	}
	t, ok := m.st.PageKeyMailed[n]
	return ok && now.Sub(t) < m.cfg.ImmediateKeyWindow
}

// markKeysMailed records when each keyed page was mailed as news, and
// forgets the ones whose window has passed so the map stays small.
func (m *Mailer) markKeysMailed(names []string, now time.Time) {
	if m.cfg.ImmediateKeyWindow <= 0 {
		return
	}
	for k, t := range m.st.PageKeyMailed {
		if now.Sub(t) >= m.cfg.ImmediateKeyWindow {
			delete(m.st.PageKeyMailed, k)
		}
	}
	for _, n := range names {
		if !keyed(n) || m.keyMailedRecently(n, now) {
			continue
		}
		if m.st.PageKeyMailed == nil {
			m.st.PageKeyMailed = map[string]time.Time{}
		}
		m.st.PageKeyMailed[n] = now
	}
}

// pageNames lists the distinct page keys (pageKey), sorted.
func (m *Mailer) pageNames(as []Alert) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, a := range as {
		if n := m.pageKey(a); !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// tierNote is " (fast tier)" for an SLO alert and "" for one without a tier.
func tierNote(a Alert) string {
	if t := a.Labels["tier"]; t != "" {
		return " (" + t + " tier)"
	}
	return ""
}

func writeAlert(b *strings.Builder, a Alert) {
	fmt.Fprintf(b, "- %s%s\n", a.Annotations["summary"], tierNote(a))
	if d := a.Annotations["description"]; d != "" {
		fmt.Fprintf(b, "  %s\n", d)
	}
	if r := a.Annotations["runbook_url"]; r != "" {
		fmt.Fprintf(b, "  Runbook: %s\n", r)
	}
	b.WriteString("\n")
}
