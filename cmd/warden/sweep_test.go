// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"unheaded/pkg/expectations"
)

// A last success in time to come (a clock that was ahead and was set back) is
// not young: until that time has come nothing else would be missed.
func TestAJobsSuccessToComeIsNotBelieved(t *testing.T) {
	h := newHost(t)
	s := newSite(t, nil)
	say := func(at string) {
		s.answer(200, "sched_last_success_seconds{schedule=\"nightly\"} "+at+"\nsched_job_refused{schedule=\"nightly\"} 0\n")
	}
	say(fmt.Sprint(h.now.Unix() + 60)) // inside the skew
	h.start(row("job", "any", "match: \"*\"\nseries: sched_last_success_seconds\nrefused: sched_job_refused\nurl: "+s.URL+"/metrics\nmax_silence: 14d"))
	h.want(h.cycle(), "west/job/any", statePresent)
	for _, at := range []string{fmt.Sprint(h.now.Add(30 * 24 * time.Hour).Unix()), "+Inf"} {
		say(at)
		h.want(h.cycle(), "west/job/any", stateUnknown, "time to come")
	}
}

// What could not be read before a module was switched off is not counted on
// when the module is on again.
func TestASwitchEndsTheCountOfUnreadableLooks(t *testing.T) {
	h := newHost(t)
	h.start(row("unit", "chat", "match: chat.service\nboot: enabled\nmodule: zhen"))
	h.units["chat.service"] = running
	h.slow = true
	h.want(h.cycle(), "west/unit/chat", stateUnknown)
	h.write("textfile/module_zhen.prom", "unheaded_module_enabled{module=\"zhen\"} 0\n", 0)
	h.tick(24 * time.Hour)
	h.want(h.cycle(), "west/unit/chat", stateOff)
	h.write("textfile/module_zhen.prom", "unheaded_module_enabled{module=\"zhen\"} 1\n", 0)
	h.tick(time.Minute)
	h.want(h.cycle(), "west/unit/chat", stateUnknown)
}

// A digest sent under a clock that was days ahead leaves a receipt of a day to
// come; the true days after it are still seen.
func TestAReceiptToComeHidesNoOther(t *testing.T) {
	file := filepath.Join(t.TempDir(), "receipts.jsonl")
	raw, err := expectations.EncodeReceipts([]expectations.Receipt{
		{Day: "2027-03-01", At: 1, MessageID: "0123456789abcdef"}, {Day: "2026-12-26", At: 2, MessageID: "0123456789abcdef"}})
	if err != nil {
		t.Fatal(err)
	}
	w := &warden{cfg: config{receipts: file, readTimeout: time.Minute}, now: func() time.Time { return time.Date(2026, 12, 26, 18, 0, 0, 0, time.UTC) },
		readText: func(string, string, int64) ([]byte, fs.FileInfo, error) { return raw, nil, nil }}
	if d := w.newestReceipt(); d != "2026-12-26" {
		t.Errorf("the newest day is %q", d)
	}
}

// While one read of the receipts hangs no second one is begun: a beat every
// two minutes would leave one behind each time.
func TestAHangingReceiptIsReadOnce(t *testing.T) {
	hold := make(chan struct{})
	defer close(hold)
	var reads atomic.Int32
	w := &warden{cfg: config{receipts: "/x/receipts.jsonl", readTimeout: time.Millisecond}, now: time.Now,
		readText: func(string, string, int64) ([]byte, fs.FileInfo, error) {
			reads.Add(1)
			<-hold
			return nil, nil, fs.ErrNotExist
		}}
	for range 5 {
		if d := w.newestReceipt(); d != "" {
			t.Errorf("a day from a read that hangs: %q", d)
		}
	}
	if n := reads.Load(); n > 1 {
		t.Errorf("%d reads hang", n)
	}
}

// A finding closes after good looks in a row. One that could not be read
// between two good ones is no good look.
func TestAnUnreadableLookBreaksTheRowOfGoodOnes(t *testing.T) {
	h := newHost(t)
	h.start(unitRow("app", "enabled"))
	h.want(h.cycle(), "west/unit/app", stateMissing)
	h.units["app.service"] = running
	h.want(h.cycle(), "west/unit/app", stateMissing, "good for 1 of 2")
	h.slow = true
	h.want(h.cycle(), "west/unit/app", stateMissing, "now cannot be read")
	h.slow = false
	h.want(h.cycle(), "west/unit/app", stateMissing, "good for 1 of 2")
	h.want(h.cycle(), "west/unit/app", statePresent)
}

// A finding ends with its module's switch: on again, the row starts anew.
func TestASwitchEndsAFinding(t *testing.T) {
	h := newHost(t)
	h.start(row("unit", "chat", "match: chat.service\nboot: enabled\nmodule: zhen"))
	h.want(h.cycle(), "west/unit/chat", stateMissing)
	h.write("textfile/module_zhen.prom", "unheaded_module_enabled{module=\"zhen\"} 0\n", 0)
	if o := h.cycle()["west/unit/chat"]; o.State != stateOff || o.Since != 0 {
		t.Errorf("switched off: %+v", o)
	}
	h.write("textfile/module_zhen.prom", "unheaded_module_enabled{module=\"zhen\"} 1\n", 0)
	h.units["chat.service"] = running
	h.want(h.cycle(), "west/unit/chat", statePresent)
}

// A clock that ran days ahead does not put off the time from which an
// unreadable row is missing.
func TestAClockSetBackHidesNoUnreadableRow(t *testing.T) {
	h := newHost(t)
	h.start(readyRow("svc", "http://127.0.0.1:1", "") + unitRow("app", "enabled"))
	h.units["app.service"] = running
	h.slow = true
	h.tick(10 * 24 * time.Hour)
	h.want(h.cycle(), "west/unit/app", stateUnknown)
	h.tick(-10 * 24 * time.Hour)
	h.want(h.cycle(), "west/unit/app", stateUnknown)
	h.tick(24 * time.Hour)
	h.want(h.cycle(), "west/unit/app", stateMissing, "could not be read for longer")
}

// One look by hand tells no mailer, and one that was stopped says so.
func TestALookByHandBeatsToNobody(t *testing.T) {
	h := newHost(t)
	h.write("ca.pem", string(testCA(t).CertPEM()), 0)
	h.start(unitRow("app", "enabled"))
	for _, how := range []string{"--once", "--dry-run"} {
		w, err := newWarden(h.config(how, "--beat-to", beatTo, "--ca", h.path("ca.pem")), h.w.log)
		if err != nil {
			t.Fatal(err)
		}
		if w.beats != nil || w.beater != nil {
			t.Errorf("run %s has a sender of beats", how)
		}
	}
	h.w.cfg.dryRun = true
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var out strings.Builder
	if code := h.w.run(ctx, &out); code != 1 || out.Len() != 0 {
		t.Errorf("a --dry-run that was stopped: exit %d, printed %q", code, out.String())
	}
}
