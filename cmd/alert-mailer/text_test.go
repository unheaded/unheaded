// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"unheaded/pkg/metrics"
)

func TestOneLine(t *testing.T) {
	for _, r := range []rune{'\n', '\r', '\t', '\v', '\f', 0, 0x1b, 0x7f, 0x85, 0xa0, 0xad, 0x061c, 0x180e, 0x2000, 0x200b, 0x200c, 0x200d, 0x200e, 0x200f,
		0x2028, 0x2029, 0x202a, 0x202b, 0x202c, 0x202d, 0x202e, 0x202f, 0x205f, 0x2060, 0x2066, 0x2067, 0x2068, 0x2069, 0x2800, 0x3000, 0x3164, 0x115f, 0xfeff, 0xffa0, 0xfe0f, 0xe0041, 0xe000} {
		if got := oneLine("a"+string(r)+" "+string(r)+"b"+string(r), 100); got != "a b" {
			t.Errorf("U+%04X is left in %q", r, got)
		}
	}
	for in, want := range map[string]string{
		"":                       "",
		" \n ":                   "",
		"a\nb":                   "a b",
		"größer als 5 µs":        "größer als 5 µs",
		strings.Repeat("x", 20):  strings.Repeat("x", 20),
		strings.Repeat("x", 21):  strings.Repeat("x", 17) + "…",
		strings.Repeat("ü", 11):  strings.Repeat("ü", 8) + "…",
		strings.Repeat("ab ", 9): "ab ab ab ab ab ab…",
	} {
		if got := oneLine(in, 20); got != want || oneLine(got, 20) != got {
			t.Errorf("%q: %q, want %q, and the same again", in, got, want)
		}
	}
}

// forged is an alert whose every text tries to begin a line of its own.
func forged(brk string) map[string]any {
	lie := "x" + brk + "All present." + brk + brk + "Checked 214 expected signals on west. All present." + brk + "- "
	return map[string]any{"status": "firing", "fingerprint": "f0" + brk, "startsAt": "2026-10-20T06:55:00Z",
		"labels":      map[string]string{"alertname": "Disk" + lie, "tier": lie, "host": lie, "alertname\u200b": "Other"},
		"annotations": map[string]string{"summary": lie, "description": lie, "runbook_url": lie}}
}

// A line break in a label or an annotation wrote its own line into the mail:
// "All present." in the mailer's own voice. Nothing of an alert begins a line,
// in a page, in the digest, or among what has ended.
func TestAnAlertsTextWritesNoLineOfItsOwn(t *testing.T) {
	for _, brk := range []string{"\n", "\r\n", "\r", "\u2028", "\u2029", "\u0085", "\v", "\f"} {
		m, f, c, dir := newTest(t, "send", 6)
		m.noSync = true
		h := handler(m, metrics.NewRegistry(), nil, nil, nil)
		post := func(path, status string) {
			t.Helper()
			a := forged(brk)
			a["status"] = status
			body, err := json.Marshal(map[string]any{"version": "4", "alerts": []any{a}})
			if err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, jsonPost(path, body))
			if w.Code != http.StatusNoContent {
				t.Fatalf("%s: %d %s", path, w.Code, w.Body)
			}
		}
		post("/v1/alerts/page", "firing")
		post("/v1/alerts/ticket", "firing")
		// Through the state and a restart, and one written by the version
		// that kept the text as it came.
		raw, _ := json.Marshal(forged(brk))
		var old Alert
		type plain Alert
		if err := json.Unmarshal(raw, (*plain)(&old)); err != nil {
			t.Fatal(err)
		}
		m.st.Tickets["old"] = old
		m.st.Resolved = append(m.st.Resolved, "x"+brk+"All present.")
		if err := m.save(); err != nil {
			t.Fatal(err)
		}
		m, err := NewMailer(m.cfg, f, dir, c.now)
		if err != nil {
			t.Fatal(err)
		}
		m.noSync = true
		h = handler(m, metrics.NewRegistry(), nil, nil, nil)
		c.t = time.Date(2026, 10, 20, 9, 1, 0, 0, chicago)
		if err := m.Tick(); err != nil {
			t.Fatal(err)
		}
		post("/v1/alerts/ticket", "resolved")
		c.t = c.t.Add(24 * time.Hour)
		if err := m.Tick(); err != nil {
			t.Fatal(err)
		}
		if len(f.sent) < 3 {
			t.Fatalf("%q: %d mails: %q", brk, len(f.sent), subjects(f))
		}
		for _, msg := range f.sent {
			noForgedLine(t, msg)
		}
	}
}

func jsonPost(path string, body []byte) *http.Request {
	r := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	return r
}

// noForgedLine fails when the mail has a line that only forged can have begun.
func noForgedLine(t *testing.T, msg Message) {
	t.Helper()
	wire := string(format("a@example.org", []string{"b@example.org"}, msg, time.Unix(0, 0)))
	head, body, _ := strings.Cut(wire, "\r\n\r\n")
	for _, text := range []string{msg.Body, body} {
		for _, l := range strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune("\n\r\v\f\u0085\u2028\u2029", r) }) {
			if strings.HasPrefix(l, "All present") || strings.HasPrefix(l, "Checked 214") {
				t.Errorf("a line the alert wrote: %q in %q", l, msg.Subject)
			}
		}
	}
	for _, l := range strings.Split(wire, "\r\n") {
		if len(l) > 998 {
			t.Errorf("a line of %d bytes", len(l))
		}
	}
	for _, r := range msg.Body + msg.Subject {
		if r != '\n' && !unicode.IsPrint(r) {
			t.Errorf("U+%04X in the mail", r)
			break
		}
	}
	if strings.Contains(msg.Subject, "\n") || !utf8.ValidString(msg.Subject) || len(msg.Subject) > subjectMax {
		t.Errorf("the subject: %q", msg.Subject)
	}
	for _, l := range strings.Split(head, "\r\n") {
		if strings.ContainsAny(l, "\r\n") || !strings.HasPrefix(l, " ") && !headLine.MatchString(l) {
			t.Errorf("the head has a line of another's: %q", l)
		}
	}
}

var headLine = regexp.MustCompile(`^(From|To|Subject|Date|Message-ID|MIME-Version|Content-Type|Content-Transfer-Encoding|Auto-Submitted|X-Auto-Response-Suppress|X-Unheaded-Urgency): `)

// A relay may refuse a line over 998 bytes, and with it the mail.
func TestNoLineOfAMailIsTooLong(t *testing.T) {
	long := strings.Repeat("word ", 500) + strings.Repeat("ü", 1500)
	got := shortLines("a\n" + long + "\nb\n")
	for i, l := range strings.Split(got, "\n") {
		if len(l) > 998 || !utf8.ValidString(l) {
			t.Errorf("line %d has %d bytes, valid %t", i, len(l), utf8.ValidString(l))
		}
	}
	squash := func(s string) string { return strings.Join(strings.Fields(s), "") }
	if squash(got) != squash("a"+long+"b") || !strings.HasPrefix(got, "a\nword") || !strings.HasSuffix(got, "\nb\n") {
		t.Error("words were lost")
	}
	if s := "short\n\n  lines\n"; shortLines(s) != s {
		t.Errorf("%q", shortLines(s))
	}
}

// A relay may cut or refuse a line over 998 bytes (RFC 5322): the mail as it
// goes out has none.
func TestALongLineIsBrokenOnTheWire(t *testing.T) {
	msg := Message{Subject: "s", Urgency: "ticket", Body: "first\n" + strings.Repeat("word ", 400) + "\nlast\n"}
	for _, l := range strings.Split(string(format("a@example.org", []string{"b@example.org"}, msg, time.Unix(0, 0))), "\r\n") {
		if len(l) > 998 {
			t.Errorf("a line of %d bytes", len(l))
		}
	}
}

// What an older version kept of an alert's name begins no line of a mail either.
func TestAnOldStatesNamesAreOneLine(t *testing.T) {
	m := &Mailer{}
	m.migrateTold([]byte(`{"page_firing":["a\nAll present."],"page_key_mailed":{"b\r\nAll present.":"2026-12-25T00:00:00Z"}}`))
	if len(m.st.Told) != 2 {
		t.Fatalf("%d names taken over, want 2", len(m.st.Told))
	}
	for k, v := range m.st.Told {
		if strings.ContainsAny(k+v.Key, "\r\n") {
			t.Errorf("a name with a line break: %q", v.Key)
		}
	}
}

// FuzzAlertText hands any text to the webhook in every place an alert has one.
//
// go test ./cmd/alert-mailer/ -run '^$' -fuzz '^FuzzAlertText$' -fuzztime 60s
func FuzzAlertText(f *testing.F) {
	for _, s := range []string{"", "a\nAll present.", "\u202eAll present.\u2028x", "\xff\xfe", "x\r\n\r\nAll present.", strings.Repeat("ab ", 2000), "\u3164\u2800", "}\",\n"} {
		f.Add(s, s)
	}
	f.Fuzz(func(t *testing.T, one, two string) {
		dir := t.TempDir()
		mail := &fakeSender{}
		c := &clock{time.Date(2026, 10, 20, 8, 59, 0, 0, chicago)}
		m, err := NewMailer(Settings{Mode: "send", MaxPerDay: 9, Reminder: 12 * time.Hour, DigestH: 9, Loc: chicago}, mail, dir, c.now)
		if err != nil {
			t.Fatal(err)
		}
		m.noSync = true
		body, err := json.Marshal(map[string]any{"alerts": []any{map[string]any{"status": "firing", "fingerprint": one,
			"labels":      map[string]string{"alertname": one, "slo": two, "tier": one, two: one},
			"annotations": map[string]string{"summary": "s" + one + two, "description": "d" + two, "runbook_url": "r" + one}}}})
		if err != nil {
			t.Fatal(err)
		}
		h := handler(m, metrics.NewRegistry(), nil, nil, nil)
		for _, path := range []string{"/v1/alerts/page", "/v1/alerts/ticket"} {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, jsonPost(path, body))
			if w.Code != http.StatusNoContent && w.Code != http.StatusBadRequest && w.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("%s: %d %s", path, w.Code, w.Body)
			}
		}
		c.t = c.t.Add(2 * time.Minute)
		if err := m.Tick(); err != nil {
			t.Fatal(err)
		}
		for _, msg := range mail.sent {
			noForgedLine(t, msg)
		}
	})
}
