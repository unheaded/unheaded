// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const basePolicy = `mailer:
  mode: send
  max_per_day: 6
  max_per_hour: 3
  digest_at: "09:00"
  timezone: America/Chicago
%RUN%
page:
  repeat_interval: 12h
`

func writePolicy(t *testing.T, runDays string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "policy.yaml")
	if err := os.WriteFile(p, []byte(strings.Replace(basePolicy, "%RUN%", runDays, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// The caps have a floor and a ceiling: 0 would mail nothing, and an hour's
// cap over the day's would be none.
func TestLoadSettingsCaps(t *testing.T) {
	for _, tc := range []struct {
		day, hour string
		wantErr   string
	}{
		{"6", "3", ""}, {"50", "50", ""}, {"0", "3", "max_per_day"}, {"-1", "3", "max_per_day"}, {"51", "3", "max_per_day"},
		{"6", "0", "max_per_hour"}, {"6", "7", "max_per_hour"},
	} {
		body := strings.NewReplacer("%RUN%", "", "max_per_day: 6", "max_per_day: "+tc.day, "max_per_hour: 3", "max_per_hour: "+tc.hour).Replace(basePolicy)
		p := filepath.Join(t.TempDir(), "policy.yaml")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadSettings(p); (err == nil) != (tc.wantErr == "") || err != nil && !strings.Contains(err.Error(), "mailer."+tc.wantErr) {
			t.Errorf("%s a day, %s an hour: err %v, want one naming %q", tc.day, tc.hour, err, tc.wantErr)
		}
	}
}

// pipeline.silent_after: absent is off, under 10m is refused.
func TestLoadSettingsPipeline(t *testing.T) {
	for v, want := range map[string]string{"": "0s", "pipeline:\n  silent_after: 20m\n": "20m0s", "pipeline:\n  silent_after: 5m\n": "error"} {
		p := writePolicy(t, "")
		b, _ := os.ReadFile(p)
		if err := os.WriteFile(p, append(b, v...), 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := loadSettings(p)
		switch {
		case want == "error" && (err == nil || !strings.Contains(err.Error(), "pipeline.silent_after")):
			t.Errorf("%q: err %v, want a pipeline.silent_after refusal", v, err)
		case want != "error" && err != nil:
			t.Errorf("%q: %v", v, err)
		case want != "error" && s.PipelineSilentAfter.String() != want:
			t.Errorf("%q: %s, want %s", v, s.PipelineSilentAfter, want)
		}
	}
}

// mailer.delivery (Stevie, 2026-11-17): absent is immediate, digest is one
// mail a day; mailer.immediate names the alerts that mail at once anyway.
func TestLoadSettingsDelivery(t *testing.T) {
	for _, tc := range []struct {
		name, block, wantErr, delivery string
		immediate                      int
	}{
		{"absent", "", "", "immediate", 0},
		{"immediate", "  delivery: immediate", "", "immediate", 0},
		{"digest", "  delivery: digest\n  immediate: [SuricataAlert, IOCMatch]", "", "digest", 2},
		{"unknown", "  delivery: weekly", "mailer.delivery", "", 0},
		{"bad name", "  delivery: digest\n  immediate: [\"not a name\"]", "mailer.immediate", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := loadSettings(writePolicy(t, tc.block))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err %v, want one naming %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if s.Delivery != tc.delivery || len(s.Immediate) != tc.immediate {
				t.Fatalf("delivery %q with %d immediate, want %q with %d", s.Delivery, len(s.Immediate), tc.delivery, tc.immediate)
			}
		})
	}
}

// mailer.immediate_key_labels and immediate_key_window (ADR-154 D8, KA-10).
func TestLoadSettingsImmediateKey(t *testing.T) {
	for _, tc := range []struct{ block, wantErr string }{
		{"  immediate_key_labels: [host, decoy, service]\n  immediate_key_window: 1h", ""},
		{"  immediate_key_labels: [alertname]", "mailer.immediate_key_labels"},
		{"  immediate_key_labels: [\"a b\"]", "mailer.immediate_key_labels"},
		{"  immediate_key_window: 30s", "mailer.immediate_key_window"},
		{"  immediate_key_window: 25h", "mailer.immediate_key_window"},
	} {
		s, err := loadSettings(writePolicy(t, tc.block))
		if tc.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("%q: err %v, want one naming %q", tc.block, err, tc.wantErr)
			}
			continue
		}
		if err != nil || len(s.ImmediateKeyLabels) != 3 || s.ImmediateKeyWindow.String() != "1h0m0s" {
			t.Errorf("%q: %v, labels %v, window %s", tc.block, err, s.ImmediateKeyLabels, s.ImmediateKeyWindow)
		}
	}
}

// ADR-147 decision 2 (SS2): mailer.run_days raises the caps on listed dates.
func TestLoadSettingsRunDays(t *testing.T) {
	for _, tc := range []struct {
		name, block, wantErr string
		dates                int
	}{
		{"absent", "", "", 0},
		{"loaded", "  run_days:\n    max_per_day: 24\n    max_per_hour: 6\n    dates: [\"2026-12-01\"]", "", 1},
		{"bad date", "  run_days:\n    max_per_day: 24\n    max_per_hour: 6\n    dates: [\"2026-13-01\"]", "mailer.run_days.dates", 0},
		{"below normal", "  run_days:\n    max_per_day: 3\n    max_per_hour: 3\n    dates: []", "at least mailer.max_per_day", 0},
		{"over 50", "  run_days:\n    max_per_day: 51\n    max_per_hour: 6\n    dates: []", "1..50", 0},
		{"hour over day", "  run_days:\n    max_per_day: 24\n    max_per_hour: 30\n    dates: []", "1..run_days.max_per_day", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := loadSettings(writePolicy(t, tc.block))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err %v, want one naming %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(s.RunDates) != tc.dates {
				t.Fatalf("RunDates %v, want %d", s.RunDates, tc.dates)
			}
			if tc.dates == 0 && (s.RunDayMaxPerDay != s.MaxPerDay || s.RunDayMaxPerHour != s.MaxPerHour) {
				t.Fatalf("no block: run caps %d/%d, want the normal %d/%d", s.RunDayMaxPerDay, s.RunDayMaxPerHour, s.MaxPerDay, s.MaxPerHour)
			}
			if tc.dates == 1 && (!s.RunDates["2026-12-01"] || s.RunDayMaxPerDay != 24 || s.RunDayMaxPerHour != 6) {
				t.Fatalf("loaded wrong: %+v", s)
			}
		})
	}
}
