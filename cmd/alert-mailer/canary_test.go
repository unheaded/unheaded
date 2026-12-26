// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/expectations"
	"unheaded/pkg/metrics"
)

// The delivery canary and its receipt (S-MONITOR-MONITORS Step 137). The
// window is 16:00 to 17:00 UTC, 10:00 to 11:00 in Chicago in winter; the
// digest is at noon.

type canaryRig struct {
	t    *testing.T
	m    *Mailer
	mail *fakeSender
	c    *clock
	dir  string
	mode string
}

func newCanaryRig(t *testing.T) *canaryRig {
	t.Helper()
	r := &canaryRig{t: t, mail: &fakeSender{}, c: &clock{time.Date(2026, 12, 26, 9, 0, 0, 0, chicago)}, dir: t.TempDir(), mode: "send"}
	r.start()
	return r
}

func (r *canaryRig) start() {
	r.t.Helper()
	m, err := NewMailer(Settings{Mode: r.mode, Delivery: "digest", MaxPerDay: 6, MaxPerHour: 3, Reminder: 12 * time.Hour, DigestH: 12, Loc: chicago, DailyLine: lineAlways,
		PipelineSilentAfter: 20 * time.Minute, Canary: "DeliveryCanary", CanaryFrom: 16 * time.Hour, CanaryUntil: 17 * time.Hour,
		Immediate: map[string]bool{intrusionAlert: true}, ImmediateKeyWindow: time.Hour, ImmediatePastCap: 4}, r.mail, r.dir, r.c.now)
	if err != nil {
		r.t.Fatal(err)
	}
	r.m = m
}

func (r *canaryRig) canary(status string, started time.Time) Webhook {
	return Webhook{Version: "4", Alerts: []Alert{{Status: status, Fingerprint: "fp-canary", StartsAt: started,
		Labels:      map[string]string{"alertname": "DeliveryCanary", "urgency": "ticket", "severity": "none"},
		Annotations: map[string]string{"summary": "Delivery canary: a ticket reaches the mailer"}}}}
}

// day runs one day from 09:00 to 13:00: the stack from up until down, and the
// canary when it reaches the mailer.
func (r *canaryRig) day(day int, up, down string, canary bool) {
	r.t.Helper()
	at := func(clock string) time.Time {
		c, err := time.Parse("15:04", clock)
		if err != nil {
			r.t.Fatal(err)
		}
		return time.Date(2026, 12, day, c.Hour(), c.Minute(), 0, 0, chicago)
	}
	fires := at("10:00")
	for r.c.t = at("09:00"); r.c.t.Before(at("13:00")); r.c.t = r.c.t.Add(time.Minute) {
		runs := up != "" && !r.c.t.Before(at(up)) && r.c.t.Before(at(down))
		if runs && r.c.t.Minute()%5 == 0 {
			if err := r.m.PipelineSeen(); err != nil {
				r.t.Fatal(err)
			}
		}
		if canary && runs {
			switch {
			case r.c.t.Equal(fires.Add(2 * time.Minute)):
				if err := r.m.Ticket(r.canary("firing", fires)); err != nil {
					r.t.Fatal(err)
				}
			case r.c.t.Equal(fires.Add(65 * time.Minute)):
				if err := r.m.Ticket(r.canary("resolved", fires)); err != nil {
					r.t.Fatal(err)
				}
			}
		}
		_ = r.m.Tick()
	}
}

func (r *canaryRig) receipts() []expectations.Receipt {
	r.t.Helper()
	raw, err := os.ReadFile(filepath.Join(r.dir, receiptsName))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		r.t.Fatal(err)
	}
	got, skipped := expectations.ParseReceipts(raw)
	if skipped != 0 {
		r.t.Fatalf("%d lines that are none in %s", skipped, raw)
	}
	return got
}

func (r *canaryRig) last() Message {
	r.t.Helper()
	if len(r.mail.sent) == 0 {
		r.t.Fatal("no mail")
	}
	return r.mail.sent[len(r.mail.sent)-1]
}

// The canary is in no list, no count, no outbox entry and no cap; the digest
// that follows it has a receipt with its times and the mail's own id.
func TestTheCanaryIsNoTicket(t *testing.T) {
	r := newCanaryRig(t)
	r.day(26, "09:00", "13:00", true)
	if len(r.mail.sent) != 1 {
		t.Fatalf("%d mails: %+v", len(r.mail.sent), r.mail.sent)
	}
	m := r.last()
	if !strings.HasPrefix(m.Subject, "[digest] 0 open, ") || strings.Contains(m.Subject+m.Body, "anary") || strings.Contains(m.Subject, "resolved") {
		t.Errorf("the canary shows:\n%s\n%s", m.Subject, m.Body)
	}
	if r.m.st.Sent != 1 || len(r.m.st.Tickets) != 0 || len(r.m.st.Resolved) != 0 || len(r.m.st.Outbox) != 1 || r.m.Gauges().OpenTickets != 0 {
		t.Errorf("the canary left something: %+v", r.m.st)
	}
	got := r.receipts()
	noon := time.Date(2026, 12, 26, 12, 0, 0, 0, chicago).Unix()
	if len(got) != 1 || got[0] != (expectations.Receipt{Day: "2026-12-26", At: noon, CanaryFired: noon - 7200, CanarySeen: noon - 7080, MessageID: m.ID}) {
		t.Fatalf("receipts %+v, mail id %q", got, m.ID)
	}
	st, err := os.Stat(filepath.Join(r.dir, receiptsName))
	if err != nil || st.Mode().Perm() != 0o640 {
		t.Errorf("receipts.jsonl: %v %v, want 0640", st.Mode(), err)
	}
	// It comes as a page too, under no route of ours: still nothing.
	if err := r.m.Page(r.canary("firing", r.c.t)); err != nil || len(r.mail.sent) != 1 || len(r.m.st.Tickets) != 0 || len(r.m.st.OwedPages) != 0 {
		t.Errorf("as a page: %v %+v", err, r.m.st)
	}
	// And an intrusion right after it has every place the caps give.
	if n := r.m.st.Sent; n != 1 {
		t.Errorf("%d mails counted", n)
	}
}

// A receipt is written for a digest the relay accepted and for nothing else.
func TestAReceiptIsOnlyForAnAcceptedDigest(t *testing.T) {
	for name, relay := range map[string]error{"refused": errors.New("550 no"), "unanswered": errUnconfirmed} {
		r := newCanaryRig(t)
		r.mail.err = relay
		r.day(26, "09:00", "13:00", true)
		if got := r.receipts(); got != nil || !r.m.lastDelivery().IsZero() {
			t.Errorf("%s: %+v", name, got)
		}
	}
	r := newCanaryRig(t)
	r.mode = "dry-run"
	r.start()
	r.day(26, "09:00", "13:00", true)
	if got := r.receipts(); got != nil || r.m.st.LastDigest != "2026-12-26" {
		t.Errorf("dry-run: %+v, digest of %q", got, r.m.st.LastDigest)
	}
	// A page the relay accepts proves no digest.
	r = newCanaryRig(t)
	if err := r.m.Page(Webhook{Alerts: []Alert{{Status: "firing", Fingerprint: "x", StartsAt: r.c.t, Labels: map[string]string{"alertname": intrusionAlert}}}}); err != nil {
		t.Fatal(err)
	}
	if len(r.mail.sent) != 1 || r.receipts() != nil {
		t.Errorf("%d mails, receipts %+v", len(r.mail.sent), r.receipts())
	}
}

// Ninety are kept, across restarts; the gauge is the newest; an old canary is
// in one receipt only.
func TestReceiptsAreKept(t *testing.T) {
	r := newCanaryRig(t)
	r.day(26, "09:00", "13:00", true)
	first := r.c.t
	for i := range 95 {
		r.start()
		r.c.t = time.Date(2026, 12, 27+i, 12, 0, 0, 0, chicago)
		if err := r.m.Tick(); err != nil {
			t.Fatal(err)
		}
	}
	got := r.receipts()
	if len(got) != expectations.ReceiptsKept || got[0].Day <= first.Format(time.DateOnly) {
		t.Fatalf("%d receipts from %s on", len(got), got[0].Day)
	}
	for _, g := range got {
		if g.CanarySeen != 0 {
			t.Errorf("a canary of Dec 26 is in the receipt of %s", g.Day)
		}
	}
	r.start()
	reg := metrics.NewRegistry()
	registerMailerGauges(reg, r.m)
	var out strings.Builder
	if err := reg.Gather(&out); err != nil {
		t.Fatal(err)
	}
	var v float64
	for _, l := range strings.Split(out.String(), "\n") {
		if s, ok := strings.CutPrefix(l, "unheaded_alert_mailer_last_delivery_timestamp_seconds "); ok {
			v = mustFloat(t, s)
		}
	}
	if v != float64(got[len(got)-1].At) {
		t.Errorf("the gauge says %v, the newest receipt %d", v, got[len(got)-1].At)
	}
	// A file that is none is no proof, and is written anew at the next digest.
	if err := os.WriteFile(filepath.Join(r.dir, receiptsName), []byte("garbage\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.start()
	if !r.m.lastDelivery().IsZero() {
		t.Error("garbage was taken for a receipt")
	}
}

// The stack ran through the window and no canary came: the next digest says so
// in its first lines, and goes for it. A stack that did not run, or ran too
// short a time in it, fired none, and that is no fault.
func TestAMissingCanary(t *testing.T) {
	broken := "the ticket route is broken"
	r := newCanaryRig(t)
	r.day(26, "09:00", "13:00", false)
	m := r.last()
	if !strings.HasPrefix(m.Body, "Delivery canary never seen, though the alert stack ran in its window: "+broken) || !strings.Contains(m.Subject, ", ticket route broken") {
		t.Errorf("a canary that never came:\n%s\n%s", m.Subject, m.Body)
	}
	r.day(27, "09:00", "13:00", true)
	if m = r.last(); strings.Contains(m.Subject+m.Body, "anary") || strings.Contains(m.Subject, "broken") {
		t.Errorf("the day after it came:\n%s\n%s", m.Subject, m.Body)
	}
	r.day(28, "09:00", "13:00", false)
	if m = r.last(); !strings.HasPrefix(m.Body, "Delivery canary not seen since Dec 27 10:02 CST, though") {
		t.Errorf("under 26 hours after the last one:\n%s", m.Body)
	}

	for name, up := range map[string][2]string{"not at all": {"", ""}, "after the window": {"11:10", "13:00"}, "for its last minutes": {"10:50", "13:00"}, "until it began": {"09:00", "10:10"}} {
		r := newCanaryRig(t)
		r.day(26, "09:00", "13:00", true)
		r.day(27, up[0], up[1], false)
		if m := r.last(); strings.Contains(m.Subject+m.Body, "broken") || strings.Contains(m.Body, "anary") {
			t.Errorf("a stack that ran %s: \n%s\n%s", name, m.Subject, m.Body)
		}
		r.day(28, up[0], up[1], false)
		m := r.last()
		if strings.Contains(m.Subject+m.Body, "broken") || !strings.Contains(m.Body, "Delivery canary not seen since Dec 26 10:02 CST: the alert stack did not run in its window since.") {
			t.Errorf("two days of a stack that ran %s:\n%s\n%s", name, m.Subject, m.Body)
		}
	}
	// A gap inside the window begins the time anew.
	r = newCanaryRig(t)
	r.day(26, "09:00", "13:00", true)
	r.day(27, "09:00", "10:10", false)
	r.c.t = time.Date(2026, 12, 27, 10, 50, 0, 0, chicago)
	if err := r.m.PipelineSeen(); err != nil {
		t.Fatal(err)
	}
	if !r.m.st.CanaryMissed.IsZero() {
		t.Error("a stack that came back ten minutes before the end owes no canary")
	}
	// Under when-open a broken ticket route is reason enough for a digest.
	r = newCanaryRig(t)
	r.m.cfg.DailyLine = lineWhenOpen
	r.day(26, "09:00", "13:00", false)
	if len(r.mail.sent) != 1 {
		t.Errorf("%d digests for a broken ticket route on a quiet day", len(r.mail.sent))
	}
	// A standby takes no alert and misses no canary.
	r = newCanaryRig(t)
	r.day(26, "09:00", "11:00", false)
	r.m.role.role = expectations.RoleStandby
	if b, o := r.m.canaryNote(r.c.t.Add(72 * time.Hour)); b != "" || o != "" {
		t.Errorf("a standby says %q %q", b, o)
	}
}

// What a canary that is handed over again, late or by its end says.
func TestTheCanarysArrival(t *testing.T) {
	r := newCanaryRig(t)
	fired := r.c.t.Add(time.Hour)
	r.c.t = fired.Add(2 * time.Minute)
	for range 3 {
		if err := r.m.Ticket(r.canary("firing", fired)); err != nil {
			t.Fatal(err)
		}
		r.c.t = r.c.t.Add(5 * time.Minute)
	}
	if want := fired.Add(2 * time.Minute); !r.m.st.CanarySeen.Equal(want) || !r.m.st.CanaryFired.Equal(fired) {
		t.Errorf("seen %s, fired %s", r.m.st.CanarySeen, r.m.st.CanaryFired)
	}
	seen := r.m.st.CanarySeen
	r.c.t = r.c.t.Add(24 * time.Hour)
	if err := r.m.Ticket(r.canary("resolved", fired.Add(24*time.Hour))); err != nil || !r.m.st.CanarySeen.Equal(seen) {
		t.Errorf("its end was taken for an arrival: %v %s", err, r.m.st.CanarySeen)
	}
	// One whose start lies far ahead does not hide the next.
	if err := r.m.Ticket(r.canary("firing", r.c.t.Add(1000*time.Hour))); err != nil {
		t.Fatal(err)
	}
	r.c.t = r.c.t.Add(24 * time.Hour)
	if err := r.m.Ticket(r.canary("firing", r.c.t)); err != nil || !r.m.st.CanarySeen.Equal(r.c.t) {
		t.Errorf("%v seen %s", err, r.m.st.CanarySeen)
	}
	// One an older mailer kept as a ticket goes at the start.
	r.m.st.Tickets["fp-canary"] = r.canary("firing", fired).Alerts[0]
	if err := r.m.save(); err != nil {
		t.Fatal(err)
	}
	r.start()
	if len(r.m.st.Tickets) != 0 {
		t.Error("the canary is still a ticket after the start")
	}
	// Beside real tickets only it is taken out.
	w := r.canary("firing", r.c.t.Add(time.Minute))
	w.Alerts = append(w.Alerts, alert("firing", "overlay", "slow"))
	if err := r.m.Ticket(w); err != nil || len(r.m.st.Tickets) != 1 {
		t.Errorf("%v %+v", err, r.m.st.Tickets)
	}
}

func mustFloat(t *testing.T, s string) float64 {
	t.Helper()
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// The policy's block: a window inside one day, half an hour at least, and a
// name that mails nothing at once.
func TestCanarySettings(t *testing.T) {
	h := newHostEnv(t)
	for rest, want := range map[string]string{
		`canary: {alert: DeliveryCanary, window_utc: "13:00-14:00"}`:  "",
		`canary: {alert: DeliveryCanary, window_utc: "14:00-13:00"}`:  "canary.window_utc",
		`canary: {alert: DeliveryCanary, window_utc: "13:00-13:29"}`:  "canary.window_utc",
		`canary: {alert: DeliveryCanary, window_utc: "13:00-24:00"}`:  "canary.window_utc",
		`canary: {alert: DeliveryCanary}`:                             "canary.window_utc",
		`canary: {window_utc: "13:00-14:00"}`:                         "canary.alert",
		`canary: {alert: "Not a name", window_utc: "13:00-14:00"}`:    "canary.alert",
		`canary: {alert: HoneypotTouched, window_utc: "13:00-14:00"}`: "canary.alert",
	} {
		h.policy(t, "  immediate: [HoneypotTouched]", rest)
		cfg, _, _, errOut := h.load(t)
		if (cfg == nil) != (want != "") || !strings.Contains(errOut, want) {
			t.Errorf("%s: taken %t, %s", rest, cfg != nil, errOut)
		}
	}
	h.policy(t, "", "canary: {alert: DeliveryCanary, window_utc: \"13:00-14:00\", windw: x}")
	if cfg, _, _, _ := h.load(t); cfg == nil || !contains(cfg.settings.Unread, "canary.windw") {
		t.Error("a key of the canary's block that is none is not said")
	}
	s, err := loadSettings("../../observability/alerting/policy.yaml")
	if err != nil || s.DailyLine != lineAlways || s.Canary != "DeliveryCanary" || s.CanaryFrom != 16*time.Hour || s.CanaryUntil != 17*time.Hour {
		t.Errorf("the repository's policy: %v %+v", err, s)
	}
}
