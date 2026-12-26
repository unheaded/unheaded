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
	//
	// BeatPlannedMax (beat.planned_max): a host whose warden said goodbye at a
	// shutdown is away and not silent for this long; absent is 24h.
	BeatSilentAfter time.Duration
	BeatPlannedMax  time.Duration
	BeatImmediate   bool
	StandbyDelay    time.Duration
	// ImmediatePastCap (mailer.immediate_past_cap): how many mails of the
	// immediate list may go past a spent cap in one day. An intrusion page
	// does not wait behind a cap that other mail spent; this is its own
	// bound, counted apart. Absent in the policy is 4; 0 is none.
	ImmediatePastCap int
}

// digestOnly reports whether the digest is the only mail.
func (s Settings) digestOnly() bool { return s.Delivery == "digest" }

// OutboxEntry records what was mailed, or would have been, or was held back.
type OutboxEntry struct {
	Time    time.Time `json:"time"`
	Urgency string    `json:"urgency"`
	Outcome string    `json:"outcome"` // sent, dry-run, capped, capped-hour, failed, unconfirmed (the relay was given the whole mail and did not answer), unknown (tries at a digest that left no outcome), unchanged (not mailed: nothing new), digest (a page kept for the day's digest), yielded (the primary gave the day's digest up to the standby), standby-held (the standby cannot tell whether the primary sent)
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
	// What is owed (review of 2026-12-25). RefusedSince: since when the relay
	// has refused mail that is still owed; zero once a mail is taken, or once
	// nothing is left to say. OwedPages: pages that go at once and have not
	// gone (the relay refused, or the caps and the allowance were spent), by
	// ticket key; the alerts are kept among the tickets as urgent, so the
	// day is not quiet while one is owed. ImmediateOverCap: mails of the
	// immediate list sent past a spent cap today. DigestTry: tries at the
	// day's digest that left no outcome (the process ended inside the send).
	RefusedSince     time.Time           `json:"refused_since"`
	OwedPages        map[string]owedPage `json:"owed_pages,omitempty"`
	PipelineOwed     bool                `json:"pipeline_owed,omitempty"` // the mail at once for a silent pipeline was refused and is tried again
	ImmediateOverCap int                 `json:"immediate_over_cap,omitempty"`
	DigestTry        digestTry           `json:"digest_try"`
	Unconfirmed      unconfirmedMail     `json:"unconfirmed"` // the last mail the relay was given whole and did not answer
}

// unconfirmedMail counts the copies of one mail the relay never answered.
type unconfirmedMail struct {
	Subject string `json:"subject,omitempty"`
	N       int    `json:"n,omitempty"`
	Held    bool   `json:"held,omitempty"` // one is held as sent with no answer, and no mail was taken since
}

// unconfirmedMax is how many copies of a mail the relay does not answer are
// handed to it before the mail is held as sent.
const unconfirmedMax = 2

// owedPage is one alert whose page at once has not gone.
type owedPage struct {
	Since time.Time `json:"since"`
	Why   string    `json:"why"` // refused (by the relay), capped, or window (mailed under immediate_key_window ago)
}

// digestTry counts the tries at one day's digest that began and left no
// outcome.
type digestTry struct {
	Day string `json:"day,omitempty"`
	N   int    `json:"n,omitempty"`
}

// digestTriesMax is how many tries at a day's digest may end with no outcome
// written down before the day is left alone: the first may have been taken
// by the relay, so every further one is a copy.
const digestTriesMax = 2

// Mailer turns Alertmanager webhooks into at most Settings.MaxPerDay mails a
// day: pages at once, tickets in one digest at Settings.DigestH:DigestM.
type Mailer struct {
	mu        sync.Mutex
	cfg       Settings
	send      Sender
	now       func() time.Time
	statePath string
	absent    map[string]int // open tickets Alertmanager did not have at the last looks, by how many in a row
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
	ticked       bool         // a tick has ended with the state written
	lastTick     atomic.Int64 // when the last tick ended, Unix nanoseconds: a main loop that stops is seen
	saveFailed   bool         // the last write of the state did not hold: the next tick tries again
	noSync       bool         // tests: the state is written without waiting for the disk
	conflictSaid bool         // the role conflict is in the log
}

// Gauges is what /metrics shows of the mailer's state.
type Gauges struct {
	SentToday    int
	MaxPerDay    int
	OpenTickets  int
	PipelineLast time.Time
	LastDigest   string    // the last day whose digest was dealt with
	RefusedSince time.Time // since when the relay refuses mail that is owed
	OwedAtOnce   int       // pages that go at once and have not gone
}

// publish copies the gauges out of the state. Called with m.mu held, last in
// every method that changes the state.
func (m *Mailer) publish() {
	m.rollDay()
	maxDay, _ := m.caps()
	m.gauges.Store(&Gauges{SentToday: m.st.Sent, MaxPerDay: maxDay, OpenTickets: len(m.st.Tickets), PipelineLast: m.st.PipelineLast, LastDigest: m.st.LastDigest,
		RefusedSince: m.st.RefusedSince, OwedAtOnce: m.owedAtOnce()})
}

// owedAtOnce is how many mails that go at once have not gone: pages, the
// mail that says the alert pipeline is silent, and the mails for a host's
// beats. The day's digest is not among them: it goes by the day's rule.
func (m *Mailer) owedAtOnce() int {
	n := len(m.st.OwedPages)
	if m.st.PipelineOwed {
		n++
	}
	for _, f := range m.st.BeatOpen {
		if f.Owed {
			n++
		}
	}
	return n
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
		m.st.Day, m.st.Sent, m.st.Held, m.st.PipelineOverCap, m.st.ImmediateOverCap = d, 0, 0, 0, 0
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
	return m.deliverCapped(msg, nil)
}

// allowance lets a kind of mail go past a spent cap, a bounded number of
// times a day, counted apart from every other kind.
type allowance struct {
	used *int
	max  int
	why  string // the last words of the mail's own note
}

// pipelineAllowance is for the alert-pipeline mails. Nothing retries them
// (Alertmanager is the thing that is down), and a cap spent by the
// incident's own pages would lose the one mail that says no alert can reach
// you (review 2026-11-15, REV-1): pipelineOverCapPerDay a day.
func (m *Mailer) pipelineAllowance() *allowance {
	return &allowance{&m.st.PipelineOverCap, pipelineOverCapPerDay, "the alert path itself is the news"}
}

// intrusionAllowance is for the mails of the immediate list: an intrusion
// page does not wait behind a cap that other mail spent (review 2026-12-25,
// M1), Settings.ImmediatePastCap a day.
func (m *Mailer) intrusionAllowance() *allowance {
	return &allowance{&m.st.ImmediateOverCap, m.cfg.ImmediatePastCap, "an alert that mails at once is not held behind other mail"}
}

// deliverPipeline is deliver with the pipeline's allowance. Called with
// m.mu held.
func (m *Mailer) deliverPipeline(msg Message) (string, error) {
	return m.deliverCapped(msg, m.pipelineAllowance())
}

// wouldHold reports whether a cap would hold a mail back now, the allowance
// (nil: none) counted in. It sends and counts nothing.
func (m *Mailer) wouldHold(a *allowance) bool {
	m.rollDay()
	m.rollHour()
	maxDay, maxHour := m.caps()
	over := (maxHour > 0 && m.st.HourSent >= maxHour) || m.st.Sent >= maxDay
	return over && (a == nil || *a.used >= a.max)
}

// deliverCapped is deliver; with an allowance that is not spent the mail
// goes even when a cap is.
func (m *Mailer) deliverCapped(msg Message, a *allowance) (string, error) {
	m.rollDay()
	m.rollHour()
	maxDay, maxHour := m.caps()
	overHour := maxHour > 0 && m.st.HourSent >= maxHour
	overDay := m.st.Sent >= maxDay
	pastCap := a != nil && *a.used < a.max
	if (overHour || overDay) && !pastCap {
		outcome := "capped"
		if overHour {
			outcome = "capped-hour"
		}
		m.st.Held++
		m.st.HeldSinceDigest++
		m.record(msg, outcome)
		// Held is an outcome, not a failure: a state that cannot be written
		// must not make the caller hold the same mail again every minute.
		if err := m.save(); err != nil {
			log.Error().Err(err).Str("subject", msg.Subject).Msg("mail held by a cap, state not written")
		}
		return outcome, nil
	}
	over := overHour || overDay
	n := m.st.Sent + 1
	if over {
		msg.Body += fmt.Sprintf("\n--\nMail %d today, past the cap of %d (%s): %s.", n, maxDay, m.cfg.Mode, a.why)
	} else {
		msg.Body += fmt.Sprintf("\n--\nMail %d of at most %d today (%s).", n, maxDay, m.cfg.Mode)
		if n == maxDay {
			msg.Body += " This is the last one: anything else today is held back and counted in the next digest."
		}
	}
	// Counted and written before it is sent, and taken back when the relay
	// refuses: a process that ends between the relay's yes and the write finds
	// the mail counted at its next start, so whatever sends again after a crash
	// is bounded by the caps.
	m.st.Sent = n
	m.st.HourSent++
	if over {
		*a.used++
	}
	outcome := "dry-run"
	if m.cfg.Mode == "send" {
		if err := m.save(); err != nil {
			log.Error().Err(err).Msg("the mail about to be sent is not counted on the disk")
		}
		err := m.send.Send(msg)
		m.ready.set(readySend, err == nil)
		if err == nil {
			m.ready.set(readyRelay, true) // a mail it took is better word than a greeting
		}
		if err != nil {
			// Not taken: said to the warden as what it is, with since when
			// (beatAnswer), until a mail is taken or nothing is owed.
			if m.st.RefusedSince.IsZero() {
				m.st.RefusedSince = m.now()
			}
			if errors.Is(err, errUnconfirmed) {
				return m.unconfirmed(msg, err)
			}
			m.st.Sent--
			m.st.HourSent--
			if over {
				*a.used--
			}
			m.record(msg, "failed")
			_ = m.save()
			return "failed", err
		}
		outcome = "sent"
	}
	m.st.RefusedSince = time.Time{}
	m.st.Unconfirmed = unconfirmedMail{}
	m.record(msg, outcome)
	// The mail is out. A state that cannot be written is no failed mail: told
	// it is, the caller sends the same mail again until the cap is spent, and
	// the cap then holds back the next real one.
	if err := m.save(); err != nil {
		log.Error().Err(err).Str("subject", msg.Subject).Msg("mail handed over, state not written: a restart before it is may repeat it")
	}
	return outcome, nil
}

// unconfirmed is a mail the relay was given whole and never answered. It
// stays counted against the caps. The same mail is tried once more, by the
// error; after unconfirmedMax of them it is held as sent, with no error: two
// copies at most, never one a minute. Called with m.mu held.
func (m *Mailer) unconfirmed(msg Message, err error) (string, error) {
	if m.st.Unconfirmed.Subject != msg.Subject {
		m.st.Unconfirmed = unconfirmedMail{Subject: msg.Subject, Held: m.st.Unconfirmed.Held}
	}
	m.st.Unconfirmed.N++
	m.record(msg, "unconfirmed")
	enough := m.st.Unconfirmed.N >= unconfirmedMax
	if enough {
		m.st.Unconfirmed = unconfirmedMail{Held: true}
		log.Error().Str("subject", msg.Subject).Int("copies", unconfirmedMax).Msg("the relay was given the mail and did not answer, more than once: it is held as sent and not sent again")
	}
	if serr := m.save(); serr != nil {
		log.Error().Err(serr).Str("subject", msg.Subject).Msg("mail handed over, state not written")
	}
	if enough {
		return "unconfirmed", nil
	}
	return "unconfirmed", err
}

// Page mails an Alertmanager page notification only when it says something
// new: an SLO starts burning, or everything has stopped. Tier changes and
// partial recoveries are recorded as "unchanged", not mailed; a page still
// burning after Settings.Reminder is mailed again. One incident: two mails.
//
// A page that was tried and did not go (the relay refused it, or the caps
// and its allowance were spent) is owed: its alerts are kept, the next tick
// tries again, and the digest leads with it while it waits.
func (m *Mailer) Page(w Webhook) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	defer m.publish()
	return m.page(w, false)
}

// page is Page's work. Called with m.mu held. retry is the mailer's own try
// at the pages it owes: Alertmanager's notification names every page that
// fires, this one only the owed ones, so what it mails is added to the names
// a person was told and does not replace them.
func (m *Mailer) page(w Webhook, retry bool) error {
	m.settleOwed(w.Alerts)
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
	// A key that fires again inside its window is not mailed now, and is not
	// told as fired either: it is owed, and goes when the window ends if it
	// still fires.
	newSLO := false
	var waits []Alert
	began := m.pageBegan(firing)
	for _, n := range names {
		// Told already, and still the same one: all of it began before the last
		// mail. One that began since is another, even when nobody was told that
		// the one before had ended: the all-clear was held by a cap, refused by
		// the relay, or never came because the host went off for the night.
		if contains(m.st.PageFiring, n) && !began[n].After(m.st.PageMailedAt) {
			continue
		}
		if !m.keyMailedRecently(n, now) {
			newSLO = true
			continue
		}
		for _, a := range firing {
			if m.pageKey(a) == n {
				waits = append(waits, a)
			}
		}
	}
	switch {
	case len(firing) == 0 && len(m.st.PageFiring) == 0:
		return m.save() // a resolution nobody was told about; what was owed for it is a line in the digest
	case len(firing) == 0:
		subject = "[resolved] " + strings.Join(m.st.PageFiring, ", ")
	case newSLO:
	case now.Sub(m.st.PageMailedAt) >= m.cfg.Reminder:
		subject = "[still burning] " + strings.Join(names, ", ")
	case len(waits) > 0:
		if m.owedAs(waits, "window") {
			return nil // said once
		}
		m.owe(waits, "window", now)
		m.record(Message{Urgency: "page", Subject: subject}, "unchanged")
		return m.save()
	default:
		m.st.PageFiring = told(m.st.PageFiring, names, retry)
		m.paid(firing) // no news: nothing is owed for it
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
	// A mail that names an alert of the immediate list has the intrusion
	// allowance past a spent cap; any other page is held by the caps.
	var allow *allowance
	for _, a := range firing {
		if m.cfg.Immediate[a.Labels["alertname"]] {
			allow = m.intrusionAllowance()
		}
	}
	if len(firing) > 0 && m.wouldHold(allow) && m.owedAs(firing, "capped") {
		return nil // owed, said once, and the cap is still spent: nothing to count again
	}
	outcome, err := m.deliverCapped(Message{Urgency: "page", Subject: subject, Body: b.String()}, allow)
	switch {
	case err != nil:
		m.owe(firing, "refused", now)
		_ = m.save()
		return err
	case held(outcome):
		m.owe(firing, "capped", now)
		return m.save()
	}
	m.st.PageFiring, m.st.PageMailedAt = told(m.st.PageFiring, names, retry), now
	if newSLO {
		m.markKeysMailed(names, now)
	}
	m.paid(firing)
	return m.save()
}

// told is the names a person has been told are firing after a mail that
// named names: those, and on the mailer's own retry the earlier ones too.
func told(before, names []string, retry bool) []string {
	if !retry {
		return names
	}
	out := append([]string{}, before...)
	for _, n := range names {
		if !contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// owe keeps the alerts of a page that did not go. Called with m.mu held.
func (m *Mailer) owe(firing []Alert, why string, now time.Time) {
	for _, a := range firing {
		key := ticketKey(a)
		o, known := m.st.OwedPages[key]
		if !known {
			o.Since = now
		}
		o.Why = why
		if m.st.OwedPages == nil {
			m.st.OwedPages = map[string]owedPage{}
		}
		m.st.OwedPages[key] = o
	}
	m.keep(firing, true)
}

// owedAs reports whether every one of the alerts is already owed for why.
func (m *Mailer) owedAs(firing []Alert, why string) bool {
	for _, a := range firing {
		if o, ok := m.st.OwedPages[ticketKey(a)]; !ok || o.Why != why {
			return false
		}
	}
	return true
}

// paid forgets the owed pages a mail has now carried: they were kept among
// the tickets only because they were owed.
func (m *Mailer) paid(firing []Alert) {
	for _, a := range firing {
		key := ticketKey(a)
		if _, owed := m.st.OwedPages[key]; owed {
			delete(m.st.OwedPages, key)
			delete(m.st.Tickets, key)
			delete(m.st.Urgent, key)
		}
	}
}

// settleOwed takes an owed page whose alert has ended out of what is owed:
// the page for it never went, and the next digest says so by name.
func (m *Mailer) settleOwed(alerts []Alert) {
	for _, a := range alerts {
		key := ticketKey(a)
		o, owed := m.st.OwedPages[key]
		if !owed || a.Status != "resolved" {
			continue
		}
		delete(m.st.OwedPages, key)
		delete(m.st.Tickets, key)
		delete(m.st.Urgent, key)
		why := "the relay refused it"
		switch o.Why {
		case "capped":
			why = "the caps held it"
		case "window":
			why = "the last page for it was under " + m.cfg.ImmediateKeyWindow.String() + " old"
		}
		m.st.Resolved = append(m.st.Resolved, fmt.Sprintf("%s: fired %s and has ended; the page for it was never mailed (%s)",
			m.pageKey(a), o.Since.In(m.cfg.Loc).Format("Jan 2 15:04"), why))
	}
}

// owedCheck tries the owed pages again, in one mail. Called with m.mu held,
// from the tick.
func (m *Mailer) owedCheck() error {
	if len(m.st.OwedPages) == 0 {
		return nil
	}
	var alerts []Alert
	for key := range m.st.OwedPages {
		if a, open := m.st.Tickets[key]; open {
			alerts = append(alerts, a)
		} else {
			delete(m.st.OwedPages, key)
		}
	}
	if len(alerts) == 0 {
		return m.save()
	}
	sort.Slice(alerts, func(i, j int) bool { return ticketKey(alerts[i]) < ticketKey(alerts[j]) })
	return m.page(Webhook{Alerts: alerts}, true)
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

// reconcileEvery is how often Alertmanager is asked what it holds, and
// endedAfterLooks how many answers in a row must lack a ticket before it is
// taken as ended: an hour. An Alertmanager that has just started holds nothing
// until Prometheus hands it what fires, which is a minute or two. Looks, not
// hours: a host that was off for a night has not looked.
const (
	reconcileEvery  = 5 * time.Minute
	endedAfterLooks = 12
)

// Reconcile closes the tickets of alerts that ended unseen. Alertmanager says
// "resolved" once, to whoever is there; an alert that ends while the stack is
// off is never said to have ended, and its ticket stayed in every digest. held
// is every alert Alertmanager has now, by fingerprint. While the alert path is
// silent its answer proves nothing, and the count starts again.
func (m *Mailer) Reconcile(held map[string]bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	defer m.publish()
	if m.cfg.PipelineSilentAfter > 0 && m.now().Sub(m.st.PipelineLast) > m.cfg.PipelineSilentAfter {
		m.absent = nil
		return nil
	}
	absent := map[string]int{}
	var ended []Alert
	for key, a := range m.st.Tickets {
		if a.Fingerprint == "" || held[a.Fingerprint] {
			continue
		}
		if absent[key] = m.absent[key] + 1; absent[key] < endedAfterLooks {
			continue
		}
		delete(absent, key)
		delete(m.st.Tickets, key)
		delete(m.st.Urgent, key)
		ended = append(ended, a)
	}
	m.absent = absent
	if len(ended) == 0 {
		return nil
	}
	sort.Slice(ended, func(i, j int) bool { return ended[i].StartsAt.Before(ended[j].StartsAt) })
	since := func(a Alert) string { return a.StartsAt.In(m.cfg.Loc).Format("Jan 2 15:04") }
	if len(ended) > 5 {
		m.st.Resolved = append(m.st.Resolved, fmt.Sprintf("%d tickets ended unseen, while the alert path was off; the oldest was open since %s", len(ended), since(ended[0])))
	} else {
		for _, a := range ended {
			m.st.Resolved = append(m.st.Resolved, fmt.Sprintf("%s%s, open since %s, ended unseen while the alert path was off", name(a), tierNote(a), since(a)))
		}
	}
	log.Info().Int("ended", len(ended)).Int("open", len(m.st.Tickets)).Msg("tickets closed: Alertmanager no longer has their alerts")
	return m.save()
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
	if m.st.PipelineOwed {
		// Back before the mail that said it was gone could leave.
		m.st.PipelineOwed = false
		m.st.Resolved = append(m.st.Resolved, "alert pipeline silent, receipts back at "+now.In(m.cfg.Loc).Format("Jan 2 15:04")+
			"; the mail at once for it was never sent (the relay refused it)")
		m.record(Message{Urgency: "page", Subject: "[page] alert pipeline back"}, "digest")
		return m.save()
	}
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
	if m.cfg.digestOnly() && (!m.cfg.BeatImmediate || m.notStartedSinceBoot()) {
		// Not a mail of its own: the digest says it (Tick), and goes out
		// for it even with nothing else open.
		m.record(Message{Urgency: "page", Subject: "[page] alert pipeline silent"}, "digest")
		return m.save()
	}
	// Mailed at once, once an outage: under delivery: immediate as ever, and
	// under delivery: digest when the policy says that the alert path gone
	// is mailed at once (beat.immediate, the plan's Q1): this mailer is the
	// one that still stands, and while this lasts no intrusion mail can
	// leave. The all-clear is a line in the digest (PipelineSeen). A stack that
	// nobody has started since a planned boot is not lost (boot.go).
	last := m.pipelineLastText()
	_, err := m.deliverPipeline(Message{Urgency: "page", Subject: "[page] alert pipeline silent",
		Body: fmt.Sprintf("alert pipeline silent: no heartbeat from Alertmanager since %s; Prometheus, Alertmanager or the route is down.\n"+
			"Until it is back, no alert can reach you.\n  Runbook: runbooks/observe/alert-pipeline-silent.yaml\n\n%s", last, footer)})
	if err != nil {
		m.st.PipelineAlerted = false // the relay refused: the next tick retries
		m.st.PipelineOwed = true     // and until then it is owed, and said to the warden
		_ = m.save()
		return err
	}
	m.st.PipelineOwed = false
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
	m.lastTick.Store(m.now().UnixNano())
	// /ready is 503 until one tick has ended with the state written: a
	// mailer whose state directory is not writable is found at its start.
	if !m.ticked || m.saveFailed {
		serr := m.save()
		m.ticked = m.ticked || serr == nil
		if err == nil {
			err = serr
		}
	}
	if m.ticked {
		m.ready.set(readyTick, true) // and again after a stall the prober saw
	}
	return err
}

// LastTick is when the last tick ended (zero: none yet). It takes no lock.
func (m *Mailer) LastTick() time.Time {
	if n := m.lastTick.Load(); n != 0 {
		return time.Unix(0, n)
	}
	return time.Time{}
}

// tick is Tick's work. Called with m.mu held.
func (m *Mailer) tick() error {
	// A standby takes no alert, so it has no pipeline whose silence it
	// could report.
	// Each leg is tried whatever the one before it did: a mail at once that
	// the relay refuses must not keep the digest's own rules from running.
	var errs []error
	if !m.refusesAlerts() {
		errs = append(errs, m.pipelineCheck())
	}
	errs = append(errs, m.beatCheck(), m.owedCheck())
	errs = append(errs, m.digest())
	err := errors.Join(errs...)
	// "The relay refuses" stands until a mail is taken, or until a tick in
	// which nothing failed finds nothing left to say. A mail held as sent
	// that nobody answered for keeps it standing until one is taken.
	if err == nil && !m.st.RefusedSince.IsZero() && !m.st.Unconfirmed.Held && m.nothingToSay() {
		m.st.RefusedSince = time.Time{}
		err = m.save()
	}
	return err
}

// nothingToSay reports whether no mail is owed and none is in the making.
func (m *Mailer) nothingToSay() bool {
	for _, f := range m.st.BeatOpen {
		if f.Owed {
			return false
		}
	}
	return len(m.st.OwedPages) == 0 && !m.st.PipelineOwed && len(m.st.Tickets) == 0 && len(m.st.Resolved) == 0 && m.st.HeldSinceDigest == 0
}

// digest sends the day's digest once it is due and it is this mailer's
// turn. Called with m.mu held.
func (m *Mailer) digest() error {
	now := m.now().In(m.cfg.Loc)
	due := time.Date(now.Year(), now.Month(), now.Day(), m.cfg.DigestH, m.cfg.DigestM, 0, 0, m.cfg.Loc)
	if now.Before(due) || m.st.LastDigest == m.today() {
		return nil
	}
	// With another mailer named, whose turn the day's digest is (standby.go).
	turn := m.digestTurn(now, due)
	acting, conflict := m.actingRole(m.peerView(now))
	fromStandby := m.role.peer != "" && acting == expectations.RoleStandby
	silent := m.cfg.digestOnly() && (m.st.PipelineAlerted || m.st.PipelineOwed) && !m.refusesAlerts()
	boots := m.pendingBoots()
	beatBits, beatLines := m.beatDigest(now)
	quiet := len(m.st.Tickets) == 0 && len(m.st.Resolved) == 0 && m.st.HeldSinceDigest == 0 && !silent && len(boots.ids) == 0 && len(beatLines) == 0
	// Two mailers set to the same role: the one whose host name sorts first
	// says so every day, the other whenever it writes anyway.
	if conflict && m.role.host < m.role.peer {
		quiet = false
	}
	// A try at today's digest that left no outcome (the process ended inside
	// the send) may have been taken: the day is not the standby's to send.
	if turn == turnYield && m.st.DigestTry.Day == m.today() && m.st.DigestTry.N > 0 {
		return m.digestUnknown("[digest] tried in this mailer's time, no outcome written")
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
	b.WriteString(m.unpairedNote(now))
	if fromStandby {
		subject += ", from the standby on " + m.role.host
		b.WriteString(m.standbyNote(now))
	}
	if len(beatLines) > 0 {
		subject += beatBits
		b.WriteString("Urgent, by the hosts' beats (wiki/Alerting.md#beats):\n\n" + joinLines(beatLines) + "\n")
	}
	b.WriteString(m.awayNote(now))
	if len(boots.ids) > 0 {
		subject += boots.subject()
		for _, l := range boots.lines {
			b.WriteString(l + "\n")
		}
		b.WriteString("\n")
	}
	if n := len(m.st.OwedPages); n > 0 {
		subject += fmt.Sprintf(", %d owed", n)
		fmt.Fprintf(&b, "%d page(s) that go at once have not gone and are among the urgent ones below: the relay refused them, the caps held them, or the last page for the same thing is under the key window old. Each is tried again every minute.\n\n", n)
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
	// A process that ends between the relay's yes and the write sends the
	// digest again at its next start. Once is the price of not knowing; the
	// try is written down before the send, and after digestTriesMax tries
	// that left no outcome the day is left alone.
	if m.st.DigestTry.Day != m.today() {
		m.st.DigestTry = digestTry{Day: m.today()}
	}
	if m.st.DigestTry.N >= digestTriesMax {
		return m.digestUnknown(subject)
	}
	m.st.DigestTry.N++
	if err := m.save(); err != nil {
		log.Error().Err(err).Msg("the try at the digest was not written down")
	}
	outcome, err := m.deliver(Message{Urgency: "ticket", Subject: subject, Body: b.String()})
	m.st.DigestTry.N = 0 // an outcome: sent, held or refused, and written by deliver
	if outcome == "unconfirmed" {
		// The relay may have taken it. A digest is never sent twice, by this
		// mailer or by the standby: the day is dealt with, and what was in it
		// is kept for the next one.
		m.st.LastDigest = m.today()
		m.st.Unconfirmed = unconfirmedMail{Held: true}
		return errors.Join(err, m.save())
	}
	if err != nil {
		_ = m.save()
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

// digestUnknown leaves today's digest alone after tries that left no outcome.
func (m *Mailer) digestUnknown(subject string) error {
	m.record(Message{Urgency: "ticket", Subject: subject}, "unknown")
	log.Error().Int("tries", m.st.DigestTry.N).Msg("the day's digest was tried and each try ended with no outcome written: it is not sent again today; what is open leads tomorrow's")
	m.st.LastDigest, m.st.DigestTry.N = m.today(), 0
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

// pageBegan is when the oldest alert of each page key began. The oldest: a
// second tier that joins a burn already told of is no news.
func (m *Mailer) pageBegan(as []Alert) map[string]time.Time {
	out := map[string]time.Time{}
	for _, a := range as {
		n := m.pageKey(a)
		if t, ok := out[n]; !ok || a.StartsAt.Before(t) {
			out[n] = a.StartsAt
		}
	}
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
