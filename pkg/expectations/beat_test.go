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

func TestBeatRefused(t *testing.T) {
	for name, change := range map[string]func(*Beat){
		"host":                     func(b *Beat) { b.Host = "west\n" },
		"boot id":                  func(b *Beat) { b.BootID = "today" },
		"sequence":                 func(b *Beat) { b.Sequence = 0 },
		"nothing checked":          func(b *Beat) { b.Checked, b.Missing, b.Unknown, b.Waiting, b.Findings, b.Manual = 0, 0, 0, 0, nil, nil },
		"more waiting than named":  func(b *Beat) { b.Waiting = 2 },
		"waiting past the rest":    func(b *Beat) { b.Checked = 3 },
		"counts that wrap":         func(b *Beat) { b.Unknown = 1<<63 - 1 },
		"a kind nobody knows":      func(b *Beat) { b.Findings[0].Signal = "west/rumour/x" },
		"negative":                 func(b *Beat) { b.Unknown = -1 },
		"more missing than asked":  func(b *Beat) { b.Checked = 0 },
		"unknown past the rest":    func(b *Beat) { b.Unknown = 212 },
		"a finding, none missing":  func(b *Beat) { b.Missing = 0 },
		"missing, and none named":  func(b *Beat) { b.Findings = nil },
		"signal with text":         func(b *Beat) { b.Findings[0].Signal = "west/unit/a b" },
		"signal with an address":   func(b *Beat) { b.Findings[0].Signal = "west/unit/10.0.0.1" },
		"named twice":              func(b *Beat) { b.Manual[0] = b.Findings[0].Signal },
		"no since":                 func(b *Beat) { b.Findings[0].Since = 0 },
		"since past the calendar":  func(b *Beat) { b.Findings[0].Since = maxUnix + 1 },
		"path state":               func(b *Beat) { b.Path.State = "fine, thanks" },
		"path ok with no receipt":  func(b *Beat) { b.Path.LastReceipt = 0 },
		"digest day":               func(b *Beat) { b.DigestDay = "yesterday" },
		"more manual than allowed": func(b *Beat) { b.Manual = make([]string, MaxBeatFindings+1) },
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
	b.Path.LastReceipt = maxUnix
	if _, err := b.Encode(); err != nil {
		t.Fatal(err)
	}
	if ValidSignal(host + "h/unit/a") {
		t.Error("the test's id is not the longest one")
	}
}
