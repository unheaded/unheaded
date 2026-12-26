// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"unheaded/pkg/expectations"
)

// The findings of the review of Phase 6 (review-beat.md, 2026-12-26), each
// written before its mend and seen red.

func moduleRow(name string) string {
	return lineRow("west", "unit", name, name+" is a module's and does nothing now", "match: "+name+".service, boot: enabled, module: zhen")
}

// B1. Rows that were not looked at because their module is off are said, and
// more of them than the registry has under a module are not explained by it.
func TestSkippedRowsAreSaid(t *testing.T) {
	r := newLineRig(t, lineAlways, "west")
	r.registry(lineRows() + moduleRow("mod1") + moduleRow("mod2"))
	r.beat("west", func(b *expectations.Beat) { b.Checked, b.Off = 5, 2 })
	r.want("two modules' rows off", r.line(), ", all present", []string{"Checked 5 expected signals on west. All present.", "2 not looked at because their module is switched off"}, nil)
	r.beat2("west", func(b *expectations.Beat) { b.Checked, b.Off = 3, 4 })
	r.want("more off than have a module", r.line(), ", none missing, not all checked",
		[]string{"west's warden left out 4 signals because their module is switched off, and the registry here has 2 with one"}, []string{"All present"})
}

// B2. A row replaced by another keeps the number: another registry all the same.
func TestAnotherRegistryOfTheSameSize(t *testing.T) {
	r := newLineRig(t, lineAlways, "west")
	r.beat("west", nil)
	r.want("one registry", r.line(), ", all present", nil, nil)
	const says = "west's warden works from another copy of the registry"
	r.registry(strings.ReplaceAll(lineRows(), "west/unit/db", "west/unit/newdb"))
	r.want("a row renamed here", r.line(), ", none missing, not all checked", []string{says}, []string{"All present"})
	r.registry(strings.Replace(lineRows(), "match: db.service", "match: newdb.service", 1))
	r.want("a row that looks for something else", r.line(), ", none missing, not all checked", []string{says}, []string{"All present"})
	r.registry(lineRows())
	r.beat2("west", nil)
	r.want("the same again", r.line(), ", all present", nil, nil)
	r.beat2("west", func(b *expectations.Beat) { b.Rows = "" })
	r.want("a warden that does not say", r.line(), ", none missing, not all checked", []string{says}, []string{"All present"})
}

// B5. A rule that mails nobody is not watching, and one of a stack that is
// silent judges nothing.
func TestWhatRulesJudge(t *testing.T) {
	r := newLineRig(t, lineAlways, "west")
	r.m.cfg.PipelineSilentAfter = 20 * time.Minute
	r.beat("west", nil)
	r.want("no heartbeat of the stack yet", r.line(), ", all present", []string{"1 that only an alert rule judges: the alert stack is silent, so nothing is known of them"}, nil)
	if err := r.m.PipelineSeen(); err != nil {
		t.Fatal(err)
	}
	r.want("the stack runs", r.line(), ", all present", []string{"1 whose alert rule notes them and mails nobody yet"}, []string{"silent"})
	r.m.cfg.Promoted = map[string]bool{"ExpectedSeriesAbsent": true}
	r.want("the rule was promoted", r.line(), ", all present", []string{"1 whose alert is in this mail when it fires"}, []string{"mails nobody"})
	r.c.t = r.c.t.Add(21 * time.Minute)
	r.beat("west", nil)
	r.want("the stack fell silent", r.line(), ", all present", []string{"the alert stack is silent, so nothing is known of them"}, []string{"in this mail"})
	r.m.role.role = expectations.RoleStandby
	r.want("a standby, which takes no alert", r.line(), ", all present", []string{"1 that only an alert rule judges, and this mailer takes no alert: nothing is known of them here"}, []string{"silent"})
}

// The coordinator's ruling: the known log gaps cause by cause on one weekday,
// on the others their number. A week whose Monday had no digest names them on
// the next day that has one, and so does the first digest of all.
func TestKnownGapsAreNamedOnceAWeek(t *testing.T) {
	const full, short = "Logs known not to arrive:\n- 2 since Nov 3: files that nothing reads yet\n", "Logs known not to arrive: 4, for 3 causes (named on Mondays).\n"
	r := newLineRig(t, lineAlways, "west")
	day := func(d int, want string) {
		t.Helper()
		r.c.t = time.Date(2026, 12, d, 12, 0, 0, 0, chicago)
		r.beat("west", nil)
		n := len(r.mail.sent)
		if err := r.m.Tick(); err != nil || len(r.mail.sent) != n+1 {
			t.Fatalf("Dec %d: %v, %d mails", d, err, len(r.mail.sent)-n)
		}
		if b := r.mail.sent[n].Body; strings.Contains(b, full) != (want == full) || strings.Contains(b, short) != (want == short) {
			t.Errorf("Dec %d: want %q in:\n%s", d, want, b)
		}
	}
	day(26, full)  // Saturday, the first of all
	day(27, short) // Sunday
	day(28, full)  // Monday
	if l := r.line(); !strings.Contains(l.text, full) {
		t.Errorf("a look on the same Monday:\n%s", l.text)
	}
	day(29, short)
	day(36, full) // Tuesday; west was off on Monday
	day(37, short)
	r.m.cfg.GapsOn = lineDaily
	day(38, full)
	r.m.cfg.GapsOn = "friday"
	day(39, full) // a Friday
}

// B6. A canary that has never come is said, by the first digest's age, though
// the stack never runs in its window.
func TestACanaryThatNeverCame(t *testing.T) {
	r := newCanaryRig(t)
	r.day(26, "11:30", "13:00", false)
	if m := r.last(); strings.Contains(m.Body, "anary") {
		t.Errorf("on the first day:\n%s", m.Body)
	}
	for d := 27; d <= 29; d++ {
		r.day(d, "11:30", "13:00", false)
	}
	m := r.last()
	if !strings.Contains(m.Body, "Delivery canary never seen: the alert stack has not run in its window since Dec 26 12:00 CST.") || strings.Contains(m.Subject+m.Body, "broken") {
		t.Errorf("after three days:\n%s\n%s", m.Subject, m.Body)
	}
}

// B7. What a sleep of the host must age is kept without Go's monotonic
// reading, which stands still in one.
func TestTimesThatASleepAgesAreWallTimes(t *testing.T) {
	r := newLineRig(t, lineAlways, "west")
	r.m.beats.now, r.m.now = time.Now, time.Now
	r.m.cfg.Canary, r.m.cfg.CanaryUntil = "DeliveryCanary", 24*time.Hour
	r.beat("west", nil)
	if err := r.m.Ticket(Webhook{Alerts: []Alert{{Status: "firing", StartsAt: time.Now(), Labels: map[string]string{"alertname": "DeliveryCanary"}}}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(time.Now().String(), "m=") {
		t.Skip("no monotonic reading to lose")
	}
	for name, at := range map[string]time.Time{"the last beat": r.m.beats.hosts["west"].LastSeen, "the canary": r.m.st.CanarySeen} {
		if at.IsZero() || strings.Contains(at.String(), "m=") {
			t.Errorf("%s: %s carries a monotonic reading", name, at)
		}
	}
}

// B8. The rows that wait and are not named are said, so the numbers meet.
func TestTheNumbersOfWhatWaitsMeet(t *testing.T) {
	r := newLineRig(t, lineAlways, "west")
	r.registry(lineRows() + lineRow("west", "ready", "chat", "the chat runs and cannot do its work", `match: cmd/chat, url: "http://127.0.0.1:1/ready", depends_on: west/unit/chat`))
	r.beat("west", func(b *expectations.Beat) {
		b.Checked, b.Waiting, b.Manual = 6, 3, []string{"west/page/chat-ui", "west/ready/chat", "west/unit/chat"}
	})
	r.want("a page, a unit and what hangs on it", r.line(), ", none missing", []string{"3 wait for a manual start", "west booted: chat, and 1 that hangs on them.\n"}, nil)
}

// B9. One clock in the whole mail: the policy's zone, and it is named.
func TestOneZoneInAMail(t *testing.T) {
	r := newLineRig(t, lineAlways, "west")
	booted := time.Date(2026, 12, 26, 7, 59, 0, 0, chicago)
	writeBootID(t, filepath.Join(r.dir, "boots.jsonl"), beatBootA, booted)
	r.c.t = time.Date(2026, 12, 26, 12, 0, 0, 0, chicago)
	r.beat("west", func(b *expectations.Beat) { b.Waiting, b.Manual = 1, []string{"west/unit/chat"} })
	if err := r.m.Tick(); err != nil || len(r.mail.sent) != 1 {
		t.Fatalf("%v %d", err, len(r.mail.sent))
	}
	body := r.mail.sent[0].Body
	if n := strings.Count(body, "west booted Dec 26 07:59 CST"); n != 2 {
		t.Errorf("the boot is said %d times in that form, want 2:\n%s", n, body)
	}
	for _, utc := range []string{"13:59", "00Z", "59Z", "UTC"} {
		if strings.Contains(body, utc) {
			t.Errorf("%q is another zone's:\n%s", utc, body)
		}
	}
}

// B11. The receipts have their mode under the unit's umask, 0077.
func TestReceiptsUnderTheUnitsUmask(t *testing.T) {
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	file := filepath.Join(t.TempDir(), "receipts.jsonl")
	if err := replaceFile(file, []byte("x\n"), 0o640, false); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(file); err != nil || st.Mode().Perm() != 0o640 {
		t.Errorf("%v %v, want 0640: the warden's group could not read it", st.Mode(), err)
	}
}

// A host held as silent is silent in the line too, however short the window.
func TestASilentHostIsNotKnownWhateverTheWindow(t *testing.T) {
	r := newLineRig(t, lineAlways, "west")
	r.m.beats.win.silentAfter = 4 * time.Minute
	r.beat("west", nil)
	r.c.t = r.c.t.Add(5 * time.Minute)
	r.want("five minutes after the last beat", r.line(), ", nothing known, west not known", nil, []string{"All present"})
}
