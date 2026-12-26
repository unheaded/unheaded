// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// newDigestTest is newTest with mailer.delivery: digest and the given
// immediate list.
func newDigestTest(t *testing.T, max int, immediate ...string) (*Mailer, *fakeSender, *clock) {
	t.Helper()
	c := &clock{time.Date(2026, 10, 20, 2, 0, 0, 0, chicago)}
	f := &fakeSender{}
	now := map[string]bool{}
	for _, n := range immediate {
		now[n] = true
	}
	m, err := NewMailer(Settings{Mode: "send", MaxPerDay: max, Reminder: 12 * time.Hour, DigestH: 9, Loc: chicago,
		Delivery: "digest", Immediate: now, PipelineSilentAfter: 20 * time.Minute}, f, t.TempDir(), c.now)
	if err != nil {
		t.Fatal(err)
	}
	return m, f, c
}

// promoted is a promoted cause alert as Alertmanager hands it to /v1/page.
func promoted(status, name string) Alert {
	return Alert{Status: status, Fingerprint: "fp-" + name,
		Labels:      map[string]string{"alertname": name, "urgency": "page"},
		Annotations: map[string]string{"summary": name + " on west"},
		StartsAt:    time.Date(2026, 10, 20, 1, 55, 0, 0, chicago)}
}

// Stevie, 2026-11-17: one digest mail a day and nothing else. Under
// delivery: digest a page is not mailed: it is recorded, and it leads the
// day's one digest.
func TestDigestDeliveryMailsOnceADay(t *testing.T) {
	m, f, c := newDigestTest(t, 6) // a cap of 6: the delivery, not the cap, keeps it to one
	if err := m.PipelineSeen(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ { // ten pages through the night, repeated as Alertmanager repeats them
		for r := 0; r < 3; r++ {
			if err := page(m, promoted("firing", fmt.Sprintf("ContainerStopped%d", i))); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := m.Ticket(Webhook{Alerts: []Alert{alert("firing", "kev-feed", "slow")}}); err != nil {
		t.Fatal(err)
	}
	if err := m.Tick(); err != nil { // 02:00, before the digest
		t.Fatal(err)
	}
	if len(f.sent) != 0 {
		t.Fatalf("%d mails before the digest hour; delivery: digest mails nothing but the digest", len(f.sent))
	}
	queued := 0
	for _, e := range m.Status(true).Outbox {
		if e.Urgency == "page" && e.Outcome == "digest" {
			queued++
		}
	}
	if queued != 10 {
		t.Fatalf("outbox shows %d pages kept for the digest, want 10 (one each, not one per repeat)", queued)
	}

	c.t = time.Date(2026, 10, 20, 9, 0, 0, 0, chicago)
	_ = m.PipelineSeen()
	_ = m.Tick()
	_ = m.Tick()
	if len(f.sent) != 1 {
		t.Fatalf("%d mails at the digest hour, want 1", len(f.sent))
	}
	d := f.sent[0]
	if d.Subject != "[digest] 11 open (10 urgent)" {
		t.Fatalf("digest subject %q", d.Subject)
	}
	urgent, rest := strings.Index(d.Body, "Urgent"), strings.Index(d.Body, "Open (worth a look this week)")
	if urgent < 0 || rest < 0 || urgent > rest || strings.Index(d.Body, "ContainerStopped3") > rest || strings.Index(d.Body, "kev-feed") < rest {
		t.Fatalf("pages must lead the digest, tickets follow:\n%s", d.Body)
	}

	// The rest of the day: more pages, a resolution. No second mail.
	c.t = time.Date(2026, 10, 20, 15, 0, 0, 0, chicago)
	_ = m.PipelineSeen()
	_ = page(m, promoted("firing", "MemoryKill"))
	_ = page(m, promoted("resolved", "ContainerStopped3"))
	_ = m.Tick()
	if len(f.sent) != 1 {
		t.Fatalf("%d mails in one day, want 1", len(f.sent))
	}

	// Next day's digest carries both.
	c.t = time.Date(2026, 10, 21, 9, 0, 0, 0, chicago)
	_ = m.PipelineSeen()
	_ = m.Tick()
	if len(f.sent) != 2 {
		t.Fatalf("%d mails after the second digest hour, want 2", len(f.sent))
	}
	d = f.sent[1]
	if d.Subject != "[digest] 11 open (10 urgent), 1 resolved" || !strings.Contains(d.Body, "MemoryKill") ||
		!strings.Contains(d.Body, "- ContainerStopped3") {
		t.Fatalf("second digest %q\n%s", d.Subject, d.Body)
	}
}

// An alert named in mailer.immediate is mailed at once whatever delivery
// says (an intrusion, an indicator of compromise); its neighbours in the
// same notification still wait for the digest.
func TestDigestDeliveryImmediateListMailsAtOnce(t *testing.T) {
	m, f, c := newDigestTest(t, 3, "IntrusionDetected")
	if err := page(m, promoted("firing", "IntrusionDetected"), promoted("firing", "ContainerStopped")); err != nil {
		t.Fatal(err)
	}
	if len(f.sent) != 1 || f.sent[0].Subject != "[page] IntrusionDetected: firing" {
		t.Fatalf("want one mail, [page] IntrusionDetected: firing; got %d: %+v", len(f.sent), f.sent)
	}
	if strings.Contains(f.sent[0].Body, "ContainerStopped") {
		t.Fatalf("the page mail carries an alert that waits for the digest:\n%s", f.sent[0].Body)
	}
	c.t = time.Date(2026, 10, 20, 9, 0, 0, 0, chicago)
	_ = m.PipelineSeen()
	_ = m.Tick()
	if len(f.sent) != 2 || f.sent[1].Subject != "[digest] 1 open (1 urgent)" || strings.Contains(f.sent[1].Body, "IntrusionDetected") {
		t.Fatalf("digest should hold ContainerStopped only; sent %d, last %q", len(f.sent), f.sent[len(f.sent)-1].Subject)
	}
	// The intrusion clears: a line in the next digest, never a mail at once
	// (Stevie, 2026-12-26), and once however often it is handed over.
	for range 2 {
		_ = page(m, promoted("resolved", "IntrusionDetected"))
	}
	if len(f.sent) != 2 {
		t.Fatalf("the end of an intrusion was mailed at once: %q", f.sent[len(f.sent)-1].Subject)
	}
	c.t = time.Date(2026, 10, 21, 9, 0, 0, 0, chicago)
	_ = m.PipelineSeen()
	_ = m.Tick()
	if len(f.sent) != 3 || strings.Count(f.sent[2].Body, "IntrusionDetected: fired Oct 20 01:55, over at Oct 20 09:00") != 1 {
		t.Fatalf("the next digest does not say once that it is over: %+v", f.sent[len(f.sent)-1])
	}
}

// Under delivery: digest a silent alert path is not a mail of its own: it
// is the first line of the digest, which goes out even with nothing else
// open, and its return is one resolved line.
func TestDigestDeliveryPipelineSilentIsADigestLine(t *testing.T) {
	m, f, c := newDigestTest(t, 1)
	c.t = c.t.Add(30 * time.Minute) // 02:30: no receipt for 30 minutes
	if err := m.Tick(); err != nil {
		t.Fatal(err)
	}
	if len(f.sent) != 0 {
		t.Fatalf("pipeline silent mailed on its own under delivery: digest (%q)", f.sent[0].Subject)
	}
	c.t = time.Date(2026, 10, 20, 9, 0, 0, 0, chicago)
	_ = m.Tick()
	if len(f.sent) != 1 || f.sent[0].Subject != "[digest] 0 open, alert pipeline silent" ||
		!strings.Contains(f.sent[0].Body, "no alert can reach you") {
		t.Fatalf("digest must say the alert path is silent; sent %d: %+v", len(f.sent), f.sent)
	}
	// Receipts return in the afternoon: no mail; tomorrow's digest says so once.
	c.t = time.Date(2026, 10, 20, 14, 0, 0, 0, chicago)
	if err := m.PipelineSeen(); err != nil {
		t.Fatal(err)
	}
	if len(f.sent) != 1 {
		t.Fatalf("pipeline back mailed on its own under delivery: digest")
	}
	c.t = time.Date(2026, 10, 21, 9, 0, 0, 0, chicago)
	_ = m.PipelineSeen()
	_ = m.Tick()
	if len(f.sent) != 2 || f.sent[1].Subject != "[digest] 0 open, 1 resolved" || !strings.Contains(f.sent[1].Body, "alert pipeline silent") {
		t.Fatalf("second digest should report the pipeline back; sent %d, last %q", len(f.sent), f.sent[len(f.sent)-1].Subject)
	}
	c.t = time.Date(2026, 10, 22, 9, 0, 0, 0, chicago)
	_ = m.PipelineSeen()
	_ = m.Tick()
	if len(f.sent) != 2 {
		t.Fatalf("a quiet day sent a digest: %q", f.sent[len(f.sent)-1].Subject)
	}
}

// /v1/status says which delivery is in force.
func TestStatusShowsDelivery(t *testing.T) {
	m, _, _ := newDigestTest(t, 1)
	if got := m.Status(false).Delivery; got != "digest" {
		t.Fatalf("status delivery %q, want digest", got)
	}
	im, _, _, _ := newTest(t, "send", 3)
	if got := im.Status(false).Delivery; got != "immediate" {
		t.Fatalf("status delivery %q, want immediate when unset", got)
	}
}

// decoy is an immediate decoy page as Alertmanager hands it to /v1/page.
func decoy(status, name, persona string) Alert {
	a := promoted(status, name)
	a.Fingerprint += "-" + persona
	a.Labels["decoy"], a.Labels["host"] = persona, "east"
	return a
}

// KA-10 (Kingdom audit 2026-12-02; ADR-154 D8, Stevie 2026-12-07): a second
// decoy touched while the first one's page still fires is news and is
// mailed; the same decoy firing again within the hour is not.
func TestImmediateKeyedByDecoyOncePerWindow(t *testing.T) {
	m, f, c := newDigestTest(t, 10, "DecoyBaitRead")
	m.cfg.ImmediateKeyLabels = []string{"host", "decoy", "service"}
	m.cfg.ImmediateKeyWindow = time.Hour

	if err := page(m, decoy("firing", "DecoyBaitRead", "router")); err != nil {
		t.Fatal(err)
	}
	if len(f.sent) != 1 || f.sent[0].Subject != "[page] DecoyBaitRead{host=east,decoy=router}: firing" {
		t.Fatalf("first decoy: sent %d %+v", len(f.sent), f.sent)
	}
	// The web decoy is read while the router's page still fires.
	c.t = c.t.Add(2 * time.Minute)
	if err := page(m, decoy("firing", "DecoyBaitRead", "router"), decoy("firing", "DecoyBaitRead", "web")); err != nil {
		t.Fatal(err)
	}
	if len(f.sent) != 2 || !strings.Contains(f.sent[1].Subject, "decoy=web") {
		t.Fatalf("second decoy while the first fires must be mailed (KA-10); sent %d, last %q", len(f.sent), f.sent[len(f.sent)-1].Subject)
	}
	// Both end: no mail. The router is touched again 20 minutes later: not
	// mailed inside the hour, and mailed when it is over.
	c.t = c.t.Add(5 * time.Minute)
	_ = page(m, decoy("resolved", "DecoyBaitRead", "router"), decoy("resolved", "DecoyBaitRead", "web"))
	c.t = c.t.Add(20 * time.Minute)
	again := decoy("firing", "DecoyBaitRead", "router")
	again.StartsAt = c.t
	_ = page(m, again)
	if len(f.sent) != 2 {
		t.Fatalf("mails inside the hour: %q", f.sent[len(f.sent)-1].Subject)
	}
	again.Status = "resolved"
	_ = page(m, again)
	c.t = c.t.Add(time.Hour)
	_ = m.Tick()
	if len(f.sent) < 3 || !strings.Contains(f.sent[2].Subject, "decoy=router") || !strings.HasSuffix(f.sent[2].Subject, "has ended") {
		t.Fatalf("the same decoy after the window must be mailed; %q", subjects(f))
	}
}

// Without immediate_key_labels a page is named by its alert's name only, and
// a second place touched while the first fires is told all the same: an
// alert is judged by itself (review 2026-12-26, H2). A non-immediate alert is
// never keyed.
func TestImmediateKeyLabelsOffHidesNothing(t *testing.T) {
	m, f, _ := newDigestTest(t, 10, "DecoyBaitRead")
	_ = page(m, decoy("firing", "DecoyBaitRead", "router"))
	for range 3 {
		_ = page(m, decoy("firing", "DecoyBaitRead", "router"), decoy("firing", "DecoyBaitRead", "web"))
	}
	if got := subjects(f); len(got) != 2 || got[0] != "[page] DecoyBaitRead: firing" || got[1] != got[0] {
		t.Fatalf("%q, want one mail for each place", got)
	}
	m.cfg.ImmediateKeyLabels = []string{"host"}
	if k := m.pageKey(promoted("firing", "ContainerStopped")); k != "ContainerStopped" {
		t.Fatalf("a non-immediate alert was keyed: %q", k)
	}
}
