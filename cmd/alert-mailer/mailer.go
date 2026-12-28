// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
	// Truncated: how many more Alertmanager cut from this hand-over
	// (max_alerts); it counts them as told.
	Truncated int `json:"truncatedAlerts"`
}

// Message is one mail.
type Message struct {
	Urgency string // page, ticket (the digest)
	Subject string
	Body    string
	ID      string // the first part of its Message-ID; "" lets the sender make one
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
	// HostStateUID (HOST_STATE_UID) is the account that writes
	// host_state.prom; 0 is root. A file of any other account is refused.
	BootEventsFile  string
	HostStateFile   string
	HostStateUID    uint32
	BootStateMaxAge time.Duration
	// AlertStackProject (ALERT_STACK_PROJECT): the compose project Prometheus
	// and Alertmanager run in, to tell a stack that was started after a boot
	// and is broken from one nobody has started.
	AlertStackProject string
	// Unread is what the policy says under a block of the mailer's that no
	// key of it is: a word misspelt on a host, or a key of a newer version.
	Unread []string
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
	// DailyLine (mailer.daily_line, line.go): lineWhenOpen or lineAlways;
	// absent is lineWhenOpen, and the zero value reads the same.
	DailyLine string
	// Canary (canary.alert) is the delivery canary's alert name, "" for none;
	// CanaryFrom and CanaryUntil (canary.window_utc) are its window in the
	// UTC day (canary.go).
	Canary                  string
	CanaryFrom, CanaryUntil time.Duration
	// GapsOn (mailer.known_gaps_on, line.go) is the weekday, in lower case,
	// whose digest names the logs known not to arrive cause by cause; lineDaily
	// for every one; absent is monday.
	GapsOn string
	// Promoted is every alert under the policy's promote: with an urgency that
	// reaches this mailer: a rule of any other name mails nobody.
	Promoted map[string]bool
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
	Times   int       `json:"times,omitempty"` // a mail tried again and again is one entry: how often, the last time in Time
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
	PageMailedAt    time.Time            `json:"page_mailed_at"`           // when the last page mail went: the reminder counts from it
	Told            map[string]toldAlert `json:"told,omitempty"`           // what a page mail has told of, by ticket key (owed.go)
	PipelineLast    time.Time            `json:"pipeline_last"`            // last pipeline receipt from Alertmanager
	PipelineAlerted bool                 `json:"pipeline_alerted"`         // the silent mail went out; the back mail is owed
	PipelineOverCap int                  `json:"pipeline_over_cap"`        // pipeline mails sent past a spent cap today
	BootsReported   []string             `json:"boots_reported,omitempty"` // boot ids a delivered digest carried (boot.go)
	// Two mailers (standby.go). DigestYielded: the day whose digest this
	// primary gave up to the standby. DigestHeld: the day the standby wrote
	// down, once, that it cannot tell whether the primary sent.
	DigestYielded string                 `json:"digest_yielded,omitempty"`
	DigestHeld    string                 `json:"digest_held,omitempty"`
	BeatOpen      map[string]beatFinding `json:"beat_open,omitempty"`   // hosts held as silent or with their alert path down
	BeatMailed    map[string]time.Time   `json:"beat_mailed,omitempty"` // when the mail at once for a host last went out
	// What is owed (review of 2026-12-25). RefusedSince: since when the relay
	// has refused mail that is still owed; zero once a mail is taken, or once
	// nothing is left to say. Unanswered: mails in a row that the relay was
	// given whole and did not answer. OwedPages (owed.go): pages that go at
	// once and have not gone, by ticket key. ImmediateOverCap: mails of the immediate list
	// sent past a spent cap today; ImmediateHourly: when the last one past
	// that allowance went. DigestTry: tries at the day's digest that left no
	// outcome (the process ended inside the send). DigestUnanswered: the last
	// day whose digest the relay did not answer.
	RefusedSince     time.Time           `json:"refused_since"`
	Unanswered       int                 `json:"unanswered,omitempty"`
	OwedPages        map[string]owedPage `json:"owed_pages,omitempty"`
	ImmediateOverCap int                 `json:"immediate_over_cap,omitempty"`
	ImmediateHourly  time.Time           `json:"immediate_hourly"`
	DigestTry        digestTry           `json:"digest_try"`
	DigestUnanswered string              `json:"digest_unanswered,omitempty"`
	StillDown        []string            `json:"still_down,omitempty"` // what was still wrong when its host was shut down, for the next digest
	// The mail at once for a silent pipeline. PipelineOwed: it has not gone
	// and is tried again (PipelineWhy, PipelineTries). PipelineExcused: the
	// silence is only the digest's, because nobody has started the stack since
	// a planned boot; looked at again every tick. StackSeen: when the stack was
	// first seen started since that boot.
	PipelineOwed    bool      `json:"pipeline_owed,omitempty"`
	PipelineWhy     string    `json:"pipeline_why,omitempty"`
	PipelineTries   tries     `json:"pipeline_tries,omitzero"`
	PipelineExcused bool      `json:"pipeline_excused,omitempty"`
	StackSeen       time.Time `json:"stack_seen"`
	// The delivery canary (canary.go): when the last one's rule fired and when
	// it came, since when the pipeline's heartbeat has come without a gap, and
	// when a canary was last owed and had not come.
	CanaryFired   time.Time `json:"canary_fired"`
	CanarySeen    time.Time `json:"canary_seen"`
	PipelineSince time.Time `json:"pipeline_since"`
	CanaryMissed  time.Time `json:"canary_missed"`
	// CanaryFrom is the first digest since the canary was set: one that never
	// comes is counted from it.
	CanaryFrom time.Time `json:"canary_from"`
	// GapsNamed is the day a digest last named the known log gaps in full.
	GapsNamed string `json:"gaps_named,omitempty"`
	// HandBoots is, by host, the boot whose manual starts a digest has named.
	HandBoots map[string]string `json:"hand_boots,omitempty"`
	// FilesRefused is the host's files that were there and were not read, by
	// name, until a digest has told of them (hostfiles.go).
	FilesRefused map[string]refusedFile `json:"files_refused,omitempty"`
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
	stopping     atomic.Bool  // the process was told to stop: no further mail is started
	saveFailed   bool         // the last write of the state did not hold: the next tick tries again
	noSync       bool         // tests: the state is written without waiting for the disk
	conflictSaid bool         // the role conflict is in the log
	registry     registryFiles
	look         *hostLook              // the host's files as read before the lock was taken; nil outside a tick
	receipts     []expectations.Receipt // of the digests the relay accepted, the newest last
}

// Gauges is what /metrics shows of the mailer's state.
type Gauges struct {
	SentToday    int
	MaxPerDay    int
	OpenTickets  int
	PipelineLast time.Time
	LastDigest   string    // the last day whose digest was dealt with
	RefusedSince time.Time // since when the relay refuses mail that is owed, or does not answer
	Unanswered   int       // mails in a row it took whole and did not answer
	OwedAtOnce   int       // mails that go at once and have not gone
	OwedPages    int       // the pages among them
	LastDelivery time.Time // when the relay last accepted a day's digest
}

// publish copies the gauges out of the state. Called with m.mu held, last in
// every method that changes the state.
func (m *Mailer) publish() {
	m.rollDay()
	maxDay, _ := m.caps()
	m.gauges.Store(&Gauges{SentToday: m.st.Sent, MaxPerDay: maxDay, OpenTickets: len(m.st.Tickets), PipelineLast: m.st.PipelineLast, LastDigest: m.st.LastDigest,
		RefusedSince: m.st.RefusedSince, Unanswered: m.st.Unanswered, OwedAtOnce: m.owedAtOnce(), OwedPages: len(m.st.OwedPages), LastDelivery: m.lastDelivery()})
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
		m.migrateTold(data)
	}
	if m.st.Tickets == nil {
		m.st.Tickets = map[string]Alert{}
	}
	for key, a := range m.st.Tickets {
		if m.cfg.Canary != "" && a.Labels["alertname"] == m.cfg.Canary {
			delete(m.st.Tickets, key) // a version that did not know it took it for a ticket
		}
	}
	for i, l := range m.st.Resolved {
		m.st.Resolved[i] = oneLine(l, annotationMax) // a version that kept an alert's text as it came
	}
	m.loadReceipts()
	m.publish()
	return m, nil
}

// migrateTold takes over what the version before 2026-12-26 wrote of the pages
// a person was told of: names, without the alerts under them.
func (m *Mailer) migrateTold(data []byte) {
	var old struct {
		Firing []string             `json:"page_firing"`
		Mailed map[string]time.Time `json:"page_key_mailed"`
	}
	if m.st.Told != nil || json.Unmarshal(data, &old) != nil {
		return
	}
	m.st.Told = map[string]toldAlert{}
	for n, at := range old.Mailed {
		n = oneLine(n, labelValueMax)
		m.st.Told[toldByName+n] = toldAlert{Key: n, At: at}
	}
	for _, n := range old.Firing {
		n = oneLine(n, labelValueMax)
		m.st.Told[toldByName+n] = toldAlert{Key: n, At: m.st.PageMailedAt, Fires: true}
	}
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
	msg.Subject = oneLine(msg.Subject, subjectMax)
	log.Info().Str("urgency", msg.Urgency).Str("outcome", outcome).Str("subject", msg.Subject).Msg("alert-mail")
	m.count(msg.Urgency, outcome)
	// The same mail failing the same way every minute is one entry: fifty of
	// them would push out what the digest sends a reader here for.
	if outcome == "failed" || outcome == "unconfirmed" {
		for i := len(m.st.Outbox) - 1; i >= 0 && !m.st.RefusedSince.IsZero(); i-- {
			e := &m.st.Outbox[i]
			if e.Time.Before(m.st.RefusedSince) {
				break
			}
			if e.Outcome == outcome && e.Urgency == msg.Urgency && e.Subject == msg.Subject {
				e.Times, e.Time = max(1, e.Times)+1, m.now().UTC()
				return
			}
		}
	}
	m.st.Outbox = append(m.st.Outbox, OutboxEntry{Time: m.now().UTC(), Urgency: msg.Urgency, Outcome: outcome, Subject: msg.Subject, Body: msg.Body})
	if n := len(m.st.Outbox); n > outboxKeep {
		m.st.Outbox = m.st.Outbox[n-outboxKeep:]
	}
}

// deliver sends one mail the caps may hold and whose failure is the caller's
// to handle. Called with m.mu held.
func (m *Mailer) deliver(msg Message) (string, error) { return m.hand(parcel{msg: msg}) }

// allowance lets a kind of mail go past a spent cap, a bounded number of
// times a day, counted apart from every other kind; and past that, when last
// is set, once every every.
type allowance struct {
	used  *int
	max   int
	why   string // the last words of the mail's own note
	last  *time.Time
	every time.Duration
}

// pipelineAllowance is for the alert-pipeline mails. Nothing retries them
// (Alertmanager is the thing that is down), and a cap spent by the
// incident's own pages would lose the one mail that says no alert can reach
// you (review 2026-11-15, REV-1): pipelineOverCapPerDay a day.
func (m *Mailer) pipelineAllowance() *allowance {
	return &allowance{used: &m.st.PipelineOverCap, max: pipelineOverCapPerDay, why: "the alert path itself is the news"}
}

// intrusionAllowance is for the mails of the immediate list: an intrusion
// page does not wait behind a cap that other mail spent (owed.go).
func (m *Mailer) intrusionAllowance() *allowance {
	return &allowance{used: &m.st.ImmediateOverCap, max: m.cfg.ImmediatePastCap, why: "an alert that mails at once is not held behind other mail",
		last: &m.st.ImmediateHourly, every: m.window()}
}

// The ways a mail may take.
const (
	wayHeld      = iota
	wayCap       // inside the caps
	wayAllowance // past a spent cap, by its kind's allowance
	wayHourly    // past the allowance too: one every allowance.every
)

// way is how a mail may go now, and when it may not, the outcome that says
// which cap holds it. It sends and counts nothing.
func (m *Mailer) way(a *allowance) (way int, outcome string) {
	m.rollDay()
	m.rollHour()
	maxDay, maxHour := m.caps()
	overHour := maxHour > 0 && m.st.HourSent >= maxHour
	switch {
	case !overHour && m.st.Sent < maxDay:
		return wayCap, ""
	case a != nil && *a.used < a.max:
		return wayAllowance, ""
	case a != nil && a.last != nil && (a.last.After(m.now()) || m.now().Sub(*a.last) >= a.every):
		return wayHourly, ""
	case overHour:
		return wayHeld, "capped-hour"
	}
	return wayHeld, "capped"
}

// wouldHold reports whether a cap would hold a mail back now.
func (m *Mailer) wouldHold(a *allowance) bool {
	way, _ := m.way(a)
	return way == wayHeld
}

// parcel is one mail and what its sending does to the state. begin runs
// before the state is written and the relay is spoken to, refused when the
// relay refused, sent when it accepted (or the mode is dry-run), each before
// the state is written again.
type parcel struct {
	msg                  Message
	allow                *allowance // nil: the caps alone
	begin, refused, sent func()
}

// errStopping is a mail not started because the process is told to stop.
var errStopping = errors.New("the mailer is stopping: no mail is started, what is owed goes at the next start")

// hand applies the caps, then sends (or, in dry-run, only records), and
// returns the outcome: held by a cap is an outcome and no error. A refusal is
// returned and counts against nothing. errUnconfirmed is a mail the relay
// was given whole and did not answer: it stays counted, and is not
// delivered as far as anyone knows. Called with m.mu held.
//
// The mail is counted, and what the caller owes is written, before it is
// sent: a process that ends inside the send finds both at its next start, so
// nothing is lost and whatever sends again is bounded.
func (m *Mailer) hand(p parcel) (string, error) {
	run := func(f func()) {
		if f != nil {
			f()
		}
	}
	if m.stopping.Load() {
		return "stopping", errStopping
	}
	msg := p.msg
	msg.Subject = oneLine(msg.Subject, subjectMax)
	way, outcome := m.way(p.allow)
	if way == wayHeld {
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
	maxDay, _ := m.caps()
	m.st.Sent++
	m.st.HourSent++
	n := m.st.Sent
	takeBack := func() { m.st.Sent--; m.st.HourSent-- }
	switch way {
	case wayCap:
		msg.Body += fmt.Sprintf("\n--\nMail %d of at most %d today (%s).", n, maxDay, m.cfg.Mode)
		if n == maxDay {
			msg.Body += " This is the last one: anything else today is held back and counted in the next digest."
		}
	case wayAllowance:
		*p.allow.used++
		takeBack = func() { m.st.Sent--; m.st.HourSent--; *p.allow.used-- }
		msg.Body += fmt.Sprintf("\n--\nMail %d today, past the cap of %d (%s): %s.", n, maxDay, m.cfg.Mode, p.allow.why)
		if *p.allow.used == p.allow.max && p.msg.Urgency == "page" {
			msg.Body += " This is the last one past the cap today"
			if p.allow.last != nil {
				msg.Body += fmt.Sprintf(": from here on one mail every %s names everything since the last", p.allow.every)
			}
			msg.Body += "."
		}
	case wayHourly:
		before := *p.allow.last
		*p.allow.last = m.now()
		takeBack = func() { m.st.Sent--; m.st.HourSent--; *p.allow.last = before }
		msg.Body += fmt.Sprintf("\n--\nMail %d today, past the cap of %d and the %d a day past it (%s): one mail every %s names everything since the last.", n, maxDay, p.allow.max, m.cfg.Mode, p.allow.every)
	}
	run(p.begin)
	outcome = "dry-run"
	if m.cfg.Mode == "send" {
		if err := m.save(); err != nil {
			log.Error().Err(err).Msg("the mail about to be sent is not counted on the disk")
		}
		err := m.send.Send(msg)
		m.ready.set(readySend, err == nil)
		if err != nil {
			// Not taken: said to the warden as what it is, with since when
			// (beatAnswer), until a mail is taken or nothing is owed.
			if m.st.RefusedSince.IsZero() {
				m.st.RefusedSince = m.now()
			}
			if errors.Is(err, errUnconfirmed) {
				// It may be delivered and it may be lost: counted, and held
				// for neither. Two in a row are a relay that is broken.
				if m.st.Unanswered++; m.st.Unanswered == unansweredMax {
					log.Error().Str("subject", msg.Subject).Msg("the relay takes mail and does not answer: what it was given may not have arrived")
				}
				m.ready.set(readyAnswer, m.st.Unanswered < unansweredMax)
				m.record(msg, "unconfirmed")
				_ = m.save()
				return "unconfirmed", err
			}
			takeBack()
			run(p.refused)
			m.st.Unanswered = 0
			m.ready.set(readyAnswer, true)
			m.record(msg, "failed")
			_ = m.save()
			return "failed", err
		}
		m.ready.set(readyRelay, true) // a mail it took is better word than a greeting
		m.ready.set(readyAnswer, true)
		outcome = "sent"
	}
	m.st.RefusedSince, m.st.Unanswered = time.Time{}, 0
	m.relayAnswers()
	run(p.sent)
	m.record(msg, outcome)
	// The mail is out. A state that cannot be written is no failed mail: told
	// it is, the caller sends the same mail again until the cap is spent, and
	// the cap then holds back the next real one.
	if err := m.save(); err != nil {
		log.Error().Err(err).Str("subject", msg.Subject).Msg("mail handed over, state not written: a restart before it is may repeat it")
	}
	return outcome, nil
}

// relayAnswers ends every wait for a relay that did not answer.
func (m *Mailer) relayAnswers() {
	m.st.PipelineTries = tries{}
	for k, o := range m.st.OwedPages {
		o.Tries = tries{}
		m.st.OwedPages[k] = o
	}
	for h, f := range m.st.BeatOpen {
		f.Tries = tries{}
		m.st.BeatOpen[h] = f
	}
}

// stop makes the mailer start no further mail.
func (m *Mailer) stop() { m.stopping.Store(true) }

// settle waits for the mail in flight and writes the state: the last thing a
// stopping mailer does. longestSend bounds the wait, and the unit's
// TimeoutStopSec is longer than that.
func (m *Mailer) settle() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.save(); err != nil {
		log.Error().Err(err).Msg("state not written at the stop")
	}
}

// Ticket keeps the open-ticket list current; nothing is mailed until the digest.
func (m *Mailer) Ticket(w Webhook) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	defer m.publish()
	m.keep(m.takeCanary(w.Alerts), false)
	if w.Truncated > 0 {
		m.cut("tickets", w.Truncated)
	}
	return m.save()
}

// cut writes down for the digest that a hand-over of pages or of tickets was
// cut (max_alerts): Alertmanager counts what it cut as told. One line for each
// kind, of the last one, however often it hands the group over before the digest.
func (m *Mailer) cut(kind string, n int) {
	mark := "Alertmanager cut " + kind + ": "
	m.st.Resolved = slices.DeleteFunc(m.st.Resolved, func(l string) bool { return strings.HasPrefix(l, mark) })
	m.st.Resolved = append(m.st.Resolved, fmt.Sprintf("%s%d left out of a hand-over at %s (max_alerts); they are in its own list and in no mail", mark, n, m.now().In(m.cfg.Loc).Format("Jan 2 15:04")))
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
	// An owed page goes whether or not its alert still stands; it says so.
	now, changed := m.now(), false
	for key, o := range m.st.OwedPages {
		if !o.Ended.IsZero() || o.Alert.Fingerprint == "" || held[o.Alert.Fingerprint] {
			continue
		}
		if absent["owed/"+key] = m.absent["owed/"+key] + 1; absent["owed/"+key] >= endedAfterLooks {
			delete(absent, "owed/"+key)
			o.Ended = now
			m.st.OwedPages[key] = o
			changed = true
		}
	}
	// And an alert a person was told of that Alertmanager has no more fires no
	// longer. A record by name alone says nothing of its alerts.
	var gone []string
	for key, t := range m.st.Told {
		if !t.Fires || strings.HasPrefix(key, toldByName) || held[key] {
			continue
		}
		if absent["told/"+key] = m.absent["told/"+key] + 1; absent["told/"+key] >= endedAfterLooks {
			delete(absent, "told/"+key)
			t.Fires = false
			m.st.Told[key] = t
			gone = append(gone, t.Key)
		}
	}
	if len(gone) > 0 {
		sort.Strings(gone)
		m.st.Resolved = append(m.st.Resolved, fmt.Sprintf("%s: ended unseen while the alert path was off", strings.Join(gone, ", ")))
		changed = true
	}
	m.absent = absent
	if len(ended) == 0 {
		if changed {
			return m.save()
		}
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
// the route reaches here. After a silent mail it says, once, that receipts
// are back.
func (m *Mailer) PipelineSeen() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	defer m.publish()
	now := m.now()
	m.canaryDue(m.st.PipelineLast, now)
	m.st.PipelineLast = now
	was, owed, why := m.st.PipelineAlerted, m.st.PipelineOwed, m.st.PipelineWhy
	m.st.PipelineAlerted, m.st.PipelineOwed, m.st.PipelineWhy, m.st.PipelineTries = false, false, "", tries{}
	m.st.PipelineExcused, m.st.StackSeen = false, time.Time{}
	if !was && !owed {
		return m.save()
	}
	line := "alert pipeline silent, receipts back at " + now.In(m.cfg.Loc).Format("Jan 2 15:04")
	if owed {
		// Back before the mail that said it was gone could leave.
		line += "; the mail at once for it was never sent (" + m.whyOwed(why) + ")"
	}
	if owed || m.cfg.digestOnly() {
		m.st.Resolved = append(m.st.Resolved, line)
		m.record(Message{Urgency: "page", Subject: "[page] alert pipeline back"}, "digest")
		return m.save()
	}
	_, err := m.hand(parcel{allow: m.pipelineAllowance(), msg: Message{Urgency: "page", Subject: "[page] alert pipeline back",
		Body: fmt.Sprintf("alert pipeline back: receipts from Alertmanager resumed at %s.\n\n%s",
			now.In(m.cfg.Loc).Format("Jan 2 15:04 MST"), footer)}})
	if err != nil && !errors.Is(err, errUnconfirmed) {
		m.st.PipelineAlerted = true // owed again: the next receipt retries
		_ = m.save()
		return err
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
	if m.cfg.PipelineSilentAfter <= 0 || (m.st.PipelineAlerted && !m.st.PipelineExcused && !m.st.PipelineOwed) {
		return nil
	}
	since := m.st.PipelineLast
	if m.started.After(since) {
		since = m.started
	}
	now := m.now()
	if now.Sub(since) <= m.cfg.PipelineSilentAfter && !m.st.PipelineOwed && !m.st.PipelineExcused {
		return nil
	}
	if m.cfg.digestOnly() && !m.st.PipelineOwed && (!m.cfg.BeatImmediate || m.notStartedSinceBoot(now)) {
		// Not a mail of its own: the digest says it (Tick), and goes out
		// for it even with nothing else open. A stack nobody has started since
		// a planned boot is looked at again every tick.
		if m.st.PipelineAlerted {
			return nil
		}
		m.st.PipelineAlerted, m.st.PipelineExcused = true, m.cfg.BeatImmediate
		m.record(Message{Urgency: "page", Subject: "[page] alert pipeline silent"}, "digest")
		return m.save()
	}
	// Mailed at once, once an outage: under delivery: immediate as ever, and
	// under delivery: digest when the policy says that the alert path gone
	// is mailed at once (beat.immediate, the plan's Q1): this mailer is the
	// one that still stands, and while this lasts no intrusion mail can
	// leave. The all-clear is a line in the digest (PipelineSeen). A stack that
	// nobody has started since a planned boot is not lost (boot.go).
	allow := m.pipelineAllowance()
	if !m.st.PipelineTries.may(now) || (m.st.PipelineWhy == "capped" && m.wouldHold(allow)) {
		return nil // said once; it is still owed
	}
	m.st.PipelineOwed, m.st.PipelineExcused = true, false
	var before tries
	outcome, err := m.hand(parcel{
		msg: Message{Urgency: "page", Subject: "[page] alert pipeline silent",
			Body: fmt.Sprintf("alert pipeline silent: no heartbeat from Alertmanager since %s; Prometheus, Alertmanager or the route is down.\n"+
				"Until it is back, no alert can reach you.\n  Runbook: runbooks/observe/alert-pipeline-silent.yaml\n\n%s", m.pipelineLastText(), footer)},
		allow:   allow,
		begin:   func() { before = m.st.PipelineTries; m.st.PipelineTries.begin(now, m.window()) },
		refused: func() { m.st.PipelineTries = before },
		sent: func() {
			m.st.PipelineAlerted, m.st.PipelineOwed, m.st.PipelineWhy, m.st.PipelineTries = true, false, "", tries{}
		},
	})
	switch {
	case held(outcome):
		m.st.PipelineWhy = "capped"
	case errors.Is(err, errUnconfirmed):
		m.st.PipelineWhy = "unanswered"
	case err != nil && !errors.Is(err, errStopping):
		m.st.PipelineWhy = "refused"
	}
	return errors.Join(err, m.save())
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
	look := m.lookAtHost(m.registrySoon())
	m.mu.Lock()
	defer m.mu.Unlock()
	m.look = look
	defer func() { m.look = nil }()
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

// timesToCome takes back every time in the state that is ahead of the clock:
// the clock was set back, or an earlier run's ran ahead. What was waited or
// counted from one would last for as long as the step: a silent alert path
// unsaid, a mail that is owed not tried. When it really was is not known; it
// counts as now, and a wait begun then is over. The canary's times stay: it is
// known by its start, and one brought to now would be missing from the next
// window. Called with m.mu held.
func (m *Mailer) timesToCome() {
	now := m.now()
	was := m.st.PipelineLast
	for _, t := range []*time.Time{&m.st.PipelineLast, &m.st.StackSeen, &m.st.PageMailedAt} {
		if t.After(now) {
			*t = now.Round(0) // wall time: it must age while the host sleeps
		}
	}
	if !m.st.PipelineLast.Equal(was) {
		log.Warn().Time("was", was).Msg("the last pipeline receipt is ahead of the clock: silence is counted from now")
	}
	if m.st.PipelineTries.First.After(now) {
		m.st.PipelineTries = tries{}
	}
	for k, o := range m.st.OwedPages {
		if o.Tries.First.After(now) {
			o.Tries = tries{}
			m.st.OwedPages[k] = o
		}
	}
	for h, f := range m.st.BeatOpen {
		if f.Tries.First.After(now) {
			f.Tries = tries{}
			m.st.BeatOpen[h] = f
		}
	}
	for k, t := range m.st.BeatMailed {
		if t.After(now) {
			delete(m.st.BeatMailed, k)
		}
	}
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
	m.timesToCome()
	// A standby takes no alert, so it has no pipeline whose silence it
	// could report.
	// Each leg is tried whatever the one before it did: a mail at once that
	// the relay refuses must not keep the digest's own rules from running.
	var errs []error
	errs = append(errs, m.noteRefused(m.hostFiles()))
	if !m.refusesAlerts() {
		errs = append(errs, m.pipelineCheck())
	}
	errs = append(errs, m.beatCheck(), m.owedCheck())
	errs = append(errs, m.digest())
	err := errors.Join(errs...)
	// "The relay refuses" stands until a mail is taken, or until a tick in
	// which nothing failed finds nothing left to say. After a mail nobody
	// answered for it stands until one is taken.
	if err == nil && !m.st.RefusedSince.IsZero() && m.st.Unanswered == 0 && m.nothingToSay() {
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
	if m.st.LastDigest > m.today() {
		// Dealt with under a clock that ran ahead and was set back: that one
		// was today's, or a day would have two.
		m.st.LastDigest = m.today()
	}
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
	canaryBroken, canaryOldLine := m.canaryNote(now)
	quiet := m.cfg.DailyLine != lineAlways && canaryBroken == "" && len(m.st.Tickets) == 0 && len(m.st.OwedPages) == 0 && len(m.st.StillDown) == 0 && len(m.st.Resolved) == 0 && m.st.HeldSinceDigest == 0 && !silent && len(boots.ids) == 0 && len(beatLines) == 0 && len(m.st.FilesRefused) == 0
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
	// A relay that takes mail and answers none is a broken relay, and a digest
	// given to it may be lost. With a standby the day after such a digest is
	// the standby's, whole: this mailer sends nothing, so none can be doubled.
	// The day after that it tries again, or it would never learn that the
	// relay is mended.
	if turn == turnSend && acting == expectations.RolePrimary && m.role.peer != "" &&
		(m.st.DigestYielded == m.today() || (m.st.Unanswered >= unansweredMax && m.st.DigestUnanswered != "" && m.st.DigestYielded <= m.st.DigestUnanswered)) {
		turn = turnYield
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
	case turn == turnSend && m.awaitBeats(now, due):
		return nil // the wardens are heard in a moment, and the line is about them
	case turn == turnYield:
		if m.st.DigestYielded == m.today() {
			return nil
		}
		m.st.DigestYielded = m.today()
		m.record(Message{Urgency: "ticket", Subject: "[digest] not sent by this mailer: the day is the standby's on " + m.role.peer}, "yielded")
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
	owed := m.owedKeys()
	subject := fmt.Sprintf("[digest] %d open", len(urgent)+len(open)+len(owed))
	if n := len(urgent) + len(owed); n > 0 {
		subject += fmt.Sprintf(" (%d urgent)", n)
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
	if canaryBroken != "" {
		subject += ", ticket route broken"
		b.WriteString(canaryBroken)
	}
	if fromStandby {
		subject += ", from the standby on " + m.role.host
		b.WriteString(m.standbyNote(now))
	}
	if len(beatLines) > 0 {
		subject += beatBits
		b.WriteString("Urgent, by the hosts' beats (wiki/Alerting.md#beats):\n\n" + joinLines(beatLines) + "\n")
	}
	line := m.dailyLine(now)
	subject += line.subject
	if len(boots.ids) > 0 {
		subject += boots.subject()
		for _, l := range boots.lines {
			b.WriteString(l + "\n")
		}
		b.WriteString("\n")
	}
	if text := m.refusedText(); text != "" {
		subject += ", a host file refused"
		b.WriteString(text)
	}
	if n := len(owed); n > 0 {
		subject += fmt.Sprintf(", %d owed", n)
		b.WriteString("Urgent, and no mail at once has told of them yet:\n\n")
		for _, k := range owed {
			m.writeOwed(&b, m.st.OwedPages[k])
		}
	}
	if len(urgent) > 0 {
		b.WriteString("Urgent (a page: mailed at once under delivery: immediate):\n\n")
		for _, a := range urgent {
			writeAlert(&b, a)
		}
	}
	if line.text != "" {
		b.WriteString(line.text + "\n")
	}
	if len(open) > 0 {
		b.WriteString("Open (worth a look this week):\n\n")
		for _, a := range open {
			writeAlert(&b, a)
		}
	}
	if len(m.st.StillDown) > 0 {
		b.WriteString("Still wrong when last heard of:\n\n" + joinLines(m.st.StillDown) + "\n")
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
	if canaryOldLine != "" {
		b.WriteString(canaryOldLine + "\n")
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
	// The day's one digest has a place of its own: mail that anybody can cause
	// must not be able to switch it off (review 2026-12-26). LastDigest bounds
	// it to one a day.
	own, id := 0, newMessageID()
	outcome, err := m.hand(parcel{msg: Message{Urgency: "ticket", Subject: subject, Body: b.String(), ID: id},
		allow: &allowance{used: &own, max: 1, why: "the day's one digest is not held behind other mail"},
		sent: func() {
			m.st.Resolved, m.st.StillDown = nil, nil
			m.st.HeldSinceDigest = 0
			m.st.DigestUnanswered = ""
			m.bootsReported(boots)
			m.lineDelivered(line)
			m.refusedTold()
			if m.cfg.Canary != "" && m.st.CanaryFrom.IsZero() {
				m.st.CanaryFrom = m.now().Round(0)
			}
			m.st.LastDigest = m.today()
			if len(owed) > 0 {
				m.toldOwed(m.now()) // named in full: told
			}
		}})
	m.st.DigestTry.N = 0 // an outcome: sent or refused
	if outcome == "unconfirmed" {
		// The relay may have taken it. A digest is never sent twice, by this
		// mailer or by the standby: the day is dealt with, and what was in it
		// is kept for the next one.
		m.st.LastDigest, m.st.DigestUnanswered = m.today(), m.today()
	}
	err = errors.Join(err, m.save())
	if outcome == "sent" { // the relay's own yes, and no other outcome
		m.receipt(id)
	}
	return err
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
	for _, t := range m.st.Told {
		// A time ahead of now is a clock that was set back, not a mail just sent.
		if t.Key == n && !t.At.After(now) && now.Sub(t.At) < m.cfg.ImmediateKeyWindow {
			return true
		}
	}
	return false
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
	alertLines(b, a)
	b.WriteString("\n")
}

func alertLines(b *strings.Builder, a Alert) {
	fmt.Fprintf(b, "- %s%s\n", a.Annotations["summary"], tierNote(a))
	if d := a.Annotations["description"]; d != "" {
		fmt.Fprintf(b, "  %s\n", d)
	}
	if r := a.Annotations["runbook_url"]; r != "" {
		fmt.Fprintf(b, "  Runbook: %s\n", r)
	}
}
