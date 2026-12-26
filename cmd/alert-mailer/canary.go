// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

// The delivery canary and its receipt (ADR-116 R4, S-MONITOR-MONITORS Step
// 137; wiki/Alerting.md "The delivery canary and its receipt"). An alert that
// is nobody's (canary.alert of the policy) fires once a day in a window before
// the digest, at urgency ticket, so it travels the road real tickets travel:
// a rule, Alertmanager, the ticket route, this mailer. The mailer knows it by
// name. It is written down when it arrives and is in no list, no count and no
// mail of its own, so it uses no cap.
//
// Two things are said of it:
//
//   - when the day's digest was accepted by the relay, one receipt is written
//     (receipts.jsonl, pkg/expectations.Receipt): the day, the canary's times,
//     the mail's id. A mail that was refused, held, unanswered or only
//     recorded (dry-run) has none;
//   - when the stack ran through the window and no canary came, the ticket
//     road is broken although the pipeline's heartbeat arrives, and the next
//     digest says so in its first lines. A stack that did not run in the
//     window (west is off on many nights and mornings) fired none, and that is
//     no fault: it is said only once the last canary, or the first digest
//     that had none, is over a day old.

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/rs/zerolog/log"

	"unheaded/pkg/expectations"
)

const (
	receiptsName = "receipts.jsonl"
	// canaryGrace is how long a stack that runs needs to bring a canary here:
	// the rule's evaluation, then the ticket route's group_interval (5m) when a
	// ticket is open already, and one try more.
	canaryGrace = 15 * time.Minute
	// canaryOld is how old the last canary may be before it is said.
	canaryOld = 26 * time.Hour
	// receiptGap is how long the pipeline's heartbeat (every 5m) may be away
	// before the stack counts as having stopped.
	receiptGap = 11 * time.Minute
)

var canaryWindowRE = regexp.MustCompile(`^([01][0-9]|2[0-3]):([0-5][0-9])-([01][0-9]|2[0-3]):([0-5][0-9])$`)

// parseCanaryWindow reads canary.window_utc into minutes of the UTC day. The
// same rule is in cmd/alert-policy's validate.
func parseCanaryWindow(v string) (from, until time.Duration, err error) {
	m := canaryWindowRE.FindStringSubmatch(v)
	if m == nil {
		return 0, 0, fmt.Errorf("canary.window_utc %q: want HH:MM-HH:MM", v)
	}
	clock := func(h, min string) time.Duration {
		d, _ := time.ParseDuration(h + "h" + min + "m")
		return d
	}
	if from, until = clock(m[1], m[2]), clock(m[3], m[4]); until-from < 2*canaryGrace {
		return 0, 0, fmt.Errorf("canary.window_utc %q: want a window inside one UTC day, %s long at least", v, 2*canaryGrace)
	}
	return from, until, nil
}

// takeCanary writes down the canary's arrival and returns the alerts without
// it. Called with m.mu held; the caller saves.
func (m *Mailer) takeCanary(alerts []Alert) []Alert {
	if m.cfg.Canary == "" {
		return alerts
	}
	var rest []Alert
	for _, a := range alerts {
		if a.Labels["alertname"] != m.cfg.Canary {
			rest = append(rest, a)
			continue
		}
		// Its end is no arrival: Alertmanager may hand that over hours later. The
		// same start again is the same canary, handed over once more.
		if a.Status != "resolved" && !a.StartsAt.Equal(m.st.CanaryFired) {
			m.st.CanaryFired, m.st.CanarySeen = a.StartsAt, m.now().Round(0) // wall time: it must age while the host sleeps
		}
	}
	return rest
}

// canaryWindow is the start of the canary's window of the day now is in, and
// whether now is inside it.
func (m *Mailer) canaryWindow(now time.Time) (start time.Time, inside bool) {
	start = now.UTC().Truncate(24 * time.Hour).Add(m.cfg.CanaryFrom)
	return start, !now.Before(start) && now.Before(start.Add(m.cfg.CanaryUntil-m.cfg.CanaryFrom))
}

// canaryDue notes, at a pipeline receipt, that a canary should be here by now:
// the stack has run for the grace inside the window and none has come. before
// is the receipt before this one. Called with m.mu held.
func (m *Mailer) canaryDue(before, now time.Time) {
	if m.cfg.Canary == "" {
		return
	}
	if m.st.PipelineSince.IsZero() || m.st.PipelineSince.After(now) || now.Sub(before) > receiptGap {
		m.st.PipelineSince = now
	}
	start, inside := m.canaryWindow(now)
	from := start
	if m.st.PipelineSince.After(from) {
		from = m.st.PipelineSince
	}
	if inside && now.Sub(from) >= canaryGrace && m.st.CanarySeen.Before(start) {
		m.st.CanaryMissed = now
	}
}

// canaryNote is what a digest says of the canary: broken is the line for its
// first lines, old the one for its end. Both are empty while the canary
// comes, on a mailer that takes no alert, and before the first window.
func (m *Mailer) canaryNote(now time.Time) (broken, old string) {
	if m.cfg.Canary == "" || m.refusesAlerts() {
		return "", ""
	}
	at := func(t time.Time) string {
		if t.IsZero() {
			return "never seen"
		}
		return "not seen since " + t.In(m.cfg.Loc).Format("Jan 2 15:04 MST")
	}
	switch {
	case m.st.CanaryMissed.After(m.st.CanarySeen):
		return fmt.Sprintf("Delivery canary %s, though the alert stack ran in its window: the ticket route is broken, and tickets may not reach this mailer.\n  Look: wiki/Alerting.md#the-delivery-canary-and-its-receipt\n\n", at(m.st.CanarySeen)), ""
	case m.st.CanarySeen.IsZero() && !m.st.CanaryFrom.IsZero() && now.Sub(m.st.CanaryFrom) > canaryOld:
		return "", "Delivery canary never seen: the alert stack has not run in its window since " + m.st.CanaryFrom.In(m.cfg.Loc).Format("Jan 2 15:04 MST") + ".\n"
	case !m.st.CanarySeen.IsZero() && now.Sub(m.st.CanarySeen) > canaryOld:
		return "", fmt.Sprintf("Delivery canary %s: the alert stack did not run in its window since.\n", at(m.st.CanarySeen))
	}
	return "", ""
}

// newMessageID is the first part of a mail's Message-ID.
func newMessageID() string {
	var id [12]byte
	_, _ = rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

// loadReceipts reads what an earlier run wrote. A file that cannot be read is
// said and is no receipts: nothing is proven by it.
func (m *Mailer) loadReceipts() {
	raw, err := readBounded(m.receiptsPath(), expectations.MaxReceiptsBytes)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		log.Error().Err(err).Msg("the delivery receipts cannot be read")
		return
	}
	var skipped int
	if m.receipts, skipped = expectations.ParseReceipts(raw); skipped > 0 {
		log.Warn().Int("lines", skipped).Msg("delivery receipts: lines that are none were skipped")
	}
}

func (m *Mailer) receiptsPath() string { return filepath.Join(filepath.Dir(m.statePath), receiptsName) }

// receipt writes the receipt of a digest the relay accepted. The canary's
// times are in it when one came since the receipt before. Called with m.mu held.
func (m *Mailer) receipt(id string) {
	r := expectations.Receipt{Day: m.today(), At: m.now().Unix(), MessageID: id}
	var last int64
	if n := len(m.receipts); n > 0 {
		last = m.receipts[n-1].At
	}
	if seen := m.st.CanarySeen.Unix(); !m.st.CanarySeen.IsZero() && seen > last {
		r.CanaryFired, r.CanarySeen = max(m.st.CanaryFired.Unix(), 0), seen
	}
	m.receipts = append(m.receipts, r)
	if n := len(m.receipts); n > expectations.ReceiptsKept {
		m.receipts = m.receipts[n-expectations.ReceiptsKept:]
	}
	raw, err := expectations.EncodeReceipts(m.receipts)
	if err == nil {
		// 0640: the group is the warden's, which reads the newest day.
		err = replaceFile(m.receiptsPath(), raw, 0o640, !m.noSync)
	}
	if err != nil {
		log.Error().Err(err).Msg("the digest was accepted and its receipt is not written: the warden will call the delivery missing")
	}
}

// lastDelivery is when the relay last accepted a day's digest, zero for never.
func (m *Mailer) lastDelivery() time.Time {
	if n := len(m.receipts); n > 0 {
		return time.Unix(m.receipts[n-1].At, 0)
	}
	return time.Time{}
}
