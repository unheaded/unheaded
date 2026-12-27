// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package expectations

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

const bootID = "0f3c9f0e-7b1a-4c56-9d1e-2a4b6c8d0e1f"

func goodBeat() Beat {
	return Beat{
		Host: "west", BootID: bootID, Sequence: 7, Checked: 212, Missing: 1, Unknown: 2, Waiting: 1,
		Findings:  []BeatFinding{{"west/unit/unheaded-tyrin", 1798160000}},
		Manual:    []string{"west/unit/unheaded-hop"},
		Path:      AlertPath{State: PathOK, LastReceipt: 1798160001},
		DigestDay: "2026-12-25",
	}
}

func TestBeatRoundTrip(t *testing.T) {
	raw, err := goodBeat().Encode()
	if err != nil {
		t.Fatal(err)
	}
	b, err := DecodeBeat(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := b.Encode(); !bytes.Equal(raw, again) {
		t.Errorf("%s\n%s", raw, again)
	}
}

// A goodbye is in the beat only when it is one: every other beat encodes as
// it did before there were goodbyes, and "leaving": false is no form of it.
func TestAGoodbyeIsSaidOnlyWhenItIsOne(t *testing.T) {
	b := goodBeat()
	raw, err := b.Encode()
	if err != nil || strings.Contains(string(raw), "leaving") {
		t.Fatalf("%s, %v", raw, err)
	}
	said := strings.TrimSuffix(string(raw), "}") + `,"leaving":false}`
	if _, err := DecodeBeat(strings.NewReader(said)); err == nil {
		t.Error(`"leaving": false was taken`)
	}
	b.Leaving = true
	if raw, err = b.Encode(); err != nil || !strings.HasSuffix(string(raw), `,"leaving":true}`) {
		t.Fatalf("%s, %v", raw, err)
	}
	if got, err := DecodeBeat(bytes.NewReader(raw)); err != nil || !got.Leaving {
		t.Fatalf("%+v, %v", got, err)
	}
}

func TestBeatRefused(t *testing.T) {
	for name, change := range map[string]func(*Beat){
		"host":                    func(b *Beat) { b.Host = "west\n" },
		"boot id":                 func(b *Beat) { b.BootID = "today" },
		"sequence":                func(b *Beat) { b.Sequence = 0 },
		"nothing checked":         func(b *Beat) { b.Checked, b.Missing, b.Unknown, b.Waiting, b.Findings, b.Manual = 0, 0, 0, 0, nil, nil },
		"more waiting than named": func(b *Beat) { b.Waiting = 2 },
		"a count of switched-off rows below nought": func(b *Beat) { b.Off = -1 },
		"a name of rows that is no hash":            func(b *Beat) { b.Rows = "west/unit/x" },
		"waiting past the rest":                     func(b *Beat) { b.Checked = 3 },
		"more checked than can be":                  func(b *Beat) { b.Checked = maxSignals + 1 },
		"more off than can be":                      func(b *Beat) { b.Off = maxSignals + 1 },
		"a receipt before time":                     func(b *Beat) { b.Path = AlertPath{State: PathUnknown, LastReceipt: -1} },
		"a receipt past the calendar":               func(b *Beat) { b.Path.LastReceipt = maxUnix + 1 },
		"counts that wrap":                          func(b *Beat) { b.Unknown = 1<<63 - 1 },
		"a kind nobody knows":                       func(b *Beat) { b.Findings[0].Signal = "west/rumour/x" },
		"negative":                                  func(b *Beat) { b.Unknown = -1 },
		"more missing than asked":                   func(b *Beat) { b.Checked = 0 },
		"unknown past the rest":                     func(b *Beat) { b.Unknown = 212 },
		"a finding, none missing":                   func(b *Beat) { b.Missing = 0 },
		"missing, and none named":                   func(b *Beat) { b.Findings = nil },
		"signal with text":                          func(b *Beat) { b.Findings[0].Signal = "west/unit/a b" },
		"signal with an address":                    func(b *Beat) { b.Findings[0].Signal = "west/unit/10.0.0.1" },
		"named twice":                               func(b *Beat) { b.Manual[0] = b.Findings[0].Signal },
		"no since":                                  func(b *Beat) { b.Findings[0].Since = 0 },
		"since past the calendar":                   func(b *Beat) { b.Findings[0].Since = maxUnix + 1 },
		"path state":                                func(b *Beat) { b.Path.State = "fine, thanks" },
		"path ok with no receipt":                   func(b *Beat) { b.Path.LastReceipt = 0 },
		"digest day":                                func(b *Beat) { b.DigestDay = "yesterday" },
		"a role nobody has":                         func(b *Beat) { b.Path.Role = "chief" },
		"no relay and no since":                     func(b *Beat) { b.Path = AlertPath{State: PathNoRelay, Owed: 1} },
		"since with a relay":                        func(b *Beat) { b.Path.Since = 1798160000 },
		"owed with a relay":                         func(b *Beat) { b.Path.Owed = 2 },
		"relay silent, no since":                    func(b *Beat) { b.Path = AlertPath{State: PathRelaySilent, Owed: 1} },
		"open below nothing":                        func(b *Beat) { b.Path.Open = -1 },
		"open past all count":                       func(b *Beat) { b.Path.Open = maxSignals + 1 },
		"owed past all count":                       func(b *Beat) { b.Path = AlertPath{State: PathNoRelay, Since: 1798160000, Owed: maxSignals + 1} },
		"owed below nothing":                        func(b *Beat) { b.Path = AlertPath{State: PathNoRelay, Since: 1798160000, Owed: -1} },
		"refused past the calendar":                 func(b *Beat) { b.Path = AlertPath{State: PathNoRelay, Since: maxUnix + 1} },
		"a role with a line in it":                  func(b *Beat) { b.Path.Role = "primary\nSubject: x" },
		"more manual than allowed":                  func(b *Beat) { b.Manual = make([]string, MaxBeatFindings+1) },
	} {
		b := goodBeat()
		change(&b)
		if _, err := b.Encode(); err == nil {
			t.Errorf("%s: encoded", name)
		}
		raw, _ := json.Marshal(b)
		if _, err := DecodeBeat(bytes.NewReader(raw)); err == nil {
			t.Errorf("%s: decoded", name)
		}
	}
}

func TestDecodeBeatIsStrict(t *testing.T) {
	raw, _ := goodBeat().Encode()
	good := string(raw)
	// Each guard is held by its own words: two of them would refuse most of these.
	for name, c := range map[string]struct{ text, want string }{
		"unknown field": {strings.Replace(good, `{"host"`, `{"note":"x","host"`, 1), "not a beat in JSON"},
		"trailing":      {good + "{}", "follows the object"},
		"nothing":       {"", "not a beat in JSON"},
		"over the cap":  {good + strings.Repeat(" ", MaxBeatBytes), "larger than"},
		"no missing":    {strings.Replace(good, `"missing":1,"unknown":2,"waiting":1,"findings":[{"signal":"west/unit/unheaded-tyrin","since":1798160000}]`, `"unknown":2,"waiting":1`, 1), "form Encode writes"},
		"no unknown":    {strings.Replace(good, `"unknown":2,`, "", 1), "form Encode writes"},
		"no waiting":    {strings.Replace(good, `"waiting":1,"findings"`, `"findings"`, 1), "0 waiting"},
		"missing twice": {strings.Replace(good, `"missing":1,`, `"missing":0,"missing":1,`, 1), "form Encode writes"},
	} {
		if c.text == good {
			t.Fatalf("%s: the case changes nothing", name)
		}
		if _, err := DecodeBeat(strings.NewReader(c.text)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want one saying %q", name, err, c.want)
		}
	}
	_, err := DecodeBeat(strings.NewReader(strings.Replace(good, `"seq":7`, `"seq":"SECRETWORD"`, 1)))
	if err == nil || strings.Contains(err.Error(), "SECRETWORD") {
		t.Errorf("err = %v: the sender's text must not reach the log", err)
	}
}

// The largest beat Validate lets through still fits the bound a reader has.
func TestLargestBeatFits(t *testing.T) {
	b := goodBeat()
	host := strings.Repeat("h", 32)
	b.Host, b.Checked, b.Missing, b.Unknown, b.Waiting, b.Sequence = host, maxSignals, 90_000, 9_000, 1_000, 1<<64-1
	b.Findings, b.Manual = nil, nil
	for i := range MaxBeatFindings {
		// 32 host, the longest kind, 64 name.
		b.Findings = append(b.Findings, BeatFinding{fmt.Sprintf("%s/%s/%s%02d", host, KindLogSource, strings.Repeat("f", 62), i), maxUnix})
		b.Manual = append(b.Manual, fmt.Sprintf("%s/%s/%s%02d", host, KindLogSource, strings.Repeat("m", 62), i))
	}
	b.Path = AlertPath{State: PathNoRelay, LastReceipt: maxUnix, Role: RolePrimary, Since: maxUnix, Owed: maxSignals, Open: maxSignals}
	b.Path.State = PathRelaySilent // the longest of the states
	b.Leaving = true
	if _, err := b.Encode(); err != nil {
		t.Fatal(err)
	}
	if ValidSignal(host + "h/unit/a") {
		t.Error("the test's id is not the longest one")
	}
}

// A mailer's answer to its own warden: its role, its road to a mail, the last
// day whose digest it dealt with. Read as strictly as a beat.
func TestBeatAnswer(t *testing.T) {
	good := BeatAnswer{Path: AlertPath{State: PathOK, LastReceipt: 1798160001, Role: RolePrimary}, DigestDay: "2026-12-25"}
	raw, err := good.Encode()
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeBeatAnswer(bytes.NewReader(raw))
	if err != nil || got != good {
		t.Fatalf("%+v, %v", got, err)
	}
	if _, err := (BeatAnswer{Path: AlertPath{State: PathUnknown, Role: RoleStandby}}).Encode(); err != nil {
		t.Errorf("a standby that has sent no digest yet: %v", err)
	}
	// The relay refuses: said as what it is, with since when and what is owed.
	refused := BeatAnswer{Path: AlertPath{State: PathNoRelay, LastReceipt: 1798160001, Role: RolePrimary, Since: 1798160300, Owed: 2}, DigestDay: "2026-12-24"}
	raw2, err := refused.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := DecodeBeatAnswer(bytes.NewReader(raw2)); err != nil || got != refused {
		t.Fatalf("%+v, %v", got, err)
	}
	// The longest answer fits its bound.
	longest := BeatAnswer{Path: AlertPath{State: PathRelaySilent, LastReceipt: maxUnix, Role: RolePrimary, Since: maxUnix, Owed: maxSignals, Open: maxSignals}, DigestDay: "2026-12-24"}
	if raw, err := longest.Encode(); err != nil || len(raw) > MaxBeatAnswerBytes {
		t.Errorf("the longest answer: %d bytes, %v", len(raw), err)
	} else if got, err := DecodeBeatAnswer(bytes.NewReader(raw)); err != nil || got != longest {
		t.Errorf("%+v, %v", got, err)
	}
	for name, change := range map[string]func(*BeatAnswer){
		"no role":            func(a *BeatAnswer) { a.Path.Role = "" },
		"a role nobody has":  func(a *BeatAnswer) { a.Path.Role = "chief" },
		"no answer":          func(a *BeatAnswer) { a.Path.State = PathNoAnswer },
		"a state of its own": func(a *BeatAnswer) { a.Path.State = "fine" },
		"ok with no receipt": func(a *BeatAnswer) { a.Path.LastReceipt = 0 },
		"ok and mail owed":   func(a *BeatAnswer) { a.Path.Owed = 1 },
		"no relay, no since": func(a *BeatAnswer) { a.Path.State = PathNoRelay },
		"a day in words":     func(a *BeatAnswer) { a.DigestDay = "today" },
		"a day and a time":   func(a *BeatAnswer) { a.DigestDay = "2026-12-25T09:00:00Z" },
	} {
		a := good
		change(&a)
		if _, err := a.Encode(); err == nil {
			t.Errorf("%s: encoded", name)
		}
		raw, _ := json.Marshal(a)
		if _, err := DecodeBeatAnswer(bytes.NewReader(raw)); err == nil {
			t.Errorf("%s: decoded", name)
		}
	}
	text := string(raw)
	for name, c := range map[string]struct{ text, want string }{
		"unknown field": {strings.Replace(text, `{"alert_path"`, `{"note":"x","alert_path"`, 1), "not an answer in JSON"},
		"trailing":      {text + "{}", "follows the object"},
		"over the cap":  {text + strings.Repeat(" ", MaxBeatAnswerBytes), "larger than"},
		"a field twice": {strings.Replace(text, `"digest_day"`, `"digest_day":"2026-12-24","digest_day"`, 1), "form Encode writes"},
	} {
		if _, err := DecodeBeatAnswer(strings.NewReader(c.text)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want one saying %q", name, err, c.want)
		}
	}
	_, err = DecodeBeatAnswer(strings.NewReader(strings.Replace(text, `"primary"`, `"SECRETWORD"`, 1)))
	if err == nil || strings.Contains(err.Error(), "SECRETWORD") {
		t.Errorf("err = %v: the sender's text must not reach the log", err)
	}
}
