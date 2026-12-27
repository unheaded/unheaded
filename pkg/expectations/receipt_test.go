// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package expectations

import (
	"testing"
	"time"
)

func receiptOf(day int) Receipt {
	at := time.Date(2026, 12, day, 18, 0, 0, 0, time.UTC)
	return Receipt{Day: at.Format(time.DateOnly), At: at.Unix(), CanaryFired: at.Unix() - 7200, CanarySeen: at.Unix() - 7100, MessageID: "0123456789abcdef01234567"}
}

// The newest ninety, a line each, and inside the bound a reader has.
func TestReceipts(t *testing.T) {
	var rs []Receipt
	for i := range 100 {
		rs = append(rs, receiptOf(1+i))
	}
	raw, err := EncodeReceipts(rs)
	if err != nil {
		t.Fatal(err)
	}
	got, skipped := ParseReceipts(raw)
	if len(got) != ReceiptsKept || skipped != 0 || got[0] != rs[10] || got[ReceiptsKept-1] != rs[99] || len(raw) > MaxReceiptsBytes {
		t.Errorf("%d receipts, %d skipped, %d bytes, the first %+v", len(got), skipped, len(raw), got[0])
	}
	// A torn last line, and lines that are none, cost themselves only.
	text := string(raw[:len(raw)-20]) + "\nhello\n\n{}\n"
	if got, skipped = ParseReceipts([]byte(text)); len(got) != ReceiptsKept-1 || skipped != 3 {
		t.Errorf("%d receipts, %d skipped", len(got), skipped)
	}
	// One without an end ends the reading, and is counted.
	if got, skipped = ParseReceipts(append(raw, make([]byte, MaxReceiptsBytes+2)...)); len(got) != ReceiptsKept || skipped != 1 {
		t.Errorf("a line without an end: %d receipts, %d skipped", len(got), skipped)
	}
}

func TestReceiptRefused(t *testing.T) {
	for name, change := range map[string]func(*Receipt){
		"no day":               func(r *Receipt) { r.Day = "" },
		"a day that is none":   func(r *Receipt) { r.Day = "2026-13-01" },
		"no time":              func(r *Receipt) { r.At = 0 },
		"past the calendar":    func(r *Receipt) { r.At = maxUnix + 1 },
		"fired before time":    func(r *Receipt) { r.CanaryFired = -1 },
		"a canary before time": func(r *Receipt) { r.CanarySeen = -1 },
		"no message id":        func(r *Receipt) { r.MessageID = "" },
		"an address in the id": func(r *Receipt) { r.MessageID = "0123456789abcdef@example.org" },
	} {
		r := receiptOf(1)
		change(&r)
		if r.Validate() == nil {
			t.Errorf("%s: taken", name)
		}
		if _, err := EncodeReceipts([]Receipt{r}); err == nil {
			t.Errorf("%s: written", name)
		}
	}
}

// Every known gap of the repository's log sources says its cause: the daily
// line says a sentence a cause, and one with none is said as such every day.
func TestEveryGapHasItsCause(t *testing.T) {
	f, err := Load(TreeFromEnv(repo).Registry, Options{Root: repo})
	if err != nil {
		t.Fatal(err)
	}
	causes := map[string]int{}
	for _, r := range f.Rows {
		if r.State() != StateGap {
			continue
		}
		if r.Cause == "" {
			t.Errorf("%s: a gap with no cause: in config/logging/sources.yaml", r.Signal)
		}
		causes[r.Cause]++
	}
	if len(causes) == 0 || len(causes) > 10 {
		t.Errorf("%d causes: a mail that says a sentence for each is read on a phone: %v", len(causes), causes)
	}
}
