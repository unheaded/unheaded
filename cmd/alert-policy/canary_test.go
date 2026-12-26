// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

var canaryBlockRE = regexp.MustCompile(`(?m)^canary:\n(  .*\n)+`)

func setCanary(t *testing.T, block string) func(string) string {
	return func(s string) string {
		if !canaryBlockRE.MatchString(s) {
			t.Fatal("no canary: block in the policy")
		}
		return canaryBlockRE.ReplaceAllLiteralString(s, block)
	}
}

// The canary's block becomes one rule at urgency ticket, with its test, and
// nothing else: no route, no promotion. Without the block neither file is
// there, and one left behind fails --check.
func TestTheCanarysRule(t *testing.T) {
	root := tree(t, same, "")
	copyHandRules(t, root)
	if errs := run(root, false); len(errs) > 0 {
		t.Fatal(errs)
	}
	raw, err := os.ReadFile(filepath.Join(root, canaryRules))
	if err != nil {
		t.Fatal(err)
	}
	var f ruleFile
	if err := yaml.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Groups) != 1 || len(f.Groups[0].Rules) != 1 {
		t.Fatalf("%+v", f)
	}
	r := f.Groups[0].Rules[0]
	if r.Alert != "DeliveryCanary" || r.Labels["urgency"] != "ticket" || r.Labels["severity"] != "none" || !strings.Contains(r.Expr, ">= 960 < 1020") || !strings.Contains(r.Expr, canaryKnownBy) || r.For != "" {
		t.Errorf("%+v", r)
	}
	am, err := os.ReadFile(filepath.Join(root, amConfig))
	if err != nil || strings.Contains(string(am), "DeliveryCanary") {
		t.Errorf("the canary has a route of its own, so it does not prove the tickets': %v", err)
	}
	if errs := run(root, true); len(errs) > 0 {
		t.Errorf("--check after a run: %v", errs)
	}
	for _, file := range []string{canaryRules, canaryTest} {
		was, _ := os.ReadFile(filepath.Join(root, file))
		if err := os.WriteFile(filepath.Join(root, file), append(was, '#'), 0o644); err != nil {
			t.Fatal(err)
		}
		if errs := run(root, true); len(errs) != 1 || !strings.Contains(errs[0].Error(), file) {
			t.Errorf("%s changed by hand: %v", file, errs)
		}
		if err := os.WriteFile(filepath.Join(root, file), was, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pol := filepath.Join(root, policyPath)
	text, _ := os.ReadFile(pol)
	if err := os.WriteFile(pol, []byte(setCanary(t, "")(string(text))), 0o644); err != nil {
		t.Fatal(err)
	}
	if errs := run(root, true); len(errs) != 2 {
		t.Errorf("a rule left behind by a canary that was taken out: %v", errs)
	}
	if errs := run(root, false); len(errs) > 0 {
		t.Fatal(errs)
	}
	if _, err := os.Stat(filepath.Join(root, canaryRules)); err == nil {
		t.Error("the rule is still there")
	}
	if errs := run(root, true); len(errs) > 0 {
		t.Errorf("--check with no canary: %v", errs)
	}
}

func TestValidateCanaryAndDailyLine(t *testing.T) {
	block := func(alert, window string) func(string) string {
		return setCanary(t, "canary:\n  alert: "+alert+"\n  window_utc: \""+window+"\"\n")
	}
	line := regexp.MustCompile(`(?m)^  daily_line: .*$`)
	gaps := regexp.MustCompile(`(?m)^  known_gaps_on: .*$`)
	for _, c := range []struct {
		name  string
		edit  func(string) string
		wants string
	}{
		{"the repo's own", same, ""},
		{"no name", setCanary(t, "canary:\n  window_utc: \"16:00-17:00\"\n"), "canary.alert"},
		{"no window", setCanary(t, "canary:\n  alert: DeliveryCanary\n"), "canary.window_utc"},
		{"backwards", block("DeliveryCanary", "17:00-16:00"), "canary.window_utc"},
		{"too short to arrive in", block("DeliveryCanary", "16:00-16:29"), "canary.window_utc"},
		{"ends after the digest in summer", block("DeliveryCanary", "16:30-17:30"), "must end before it"},
		{"hours before it in winter", block("DeliveryCanary", "11:30-16:00"), "at most 6h0m0s before it"},
		{"an alert that mails at once", block("HoneypotTouched", "16:00-17:00"), "canary.alert HoneypotTouched is on mailer.immediate"},
		{"a promoted ticket", block("CertExpired", "16:00-17:00"), "canary.alert CertExpired is under promote"},
		{"daily_line when-open", func(s string) string { return line.ReplaceAllString(s, "  daily_line: when-open") }, ""},
		{"known_gaps_on daily", func(s string) string { return gaps.ReplaceAllString(s, "  known_gaps_on: daily") }, ""},
		{"known_gaps_on Mondays", func(s string) string { return gaps.ReplaceAllString(s, "  known_gaps_on: Mondays") }, `mailer.known_gaps_on "Mondays"`},
		{"daily_line sometimes", func(s string) string { return line.ReplaceAllString(s, "  daily_line: sometimes") }, `mailer.daily_line "sometimes"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := tree(t, c.edit, "")
			copyHandRules(t, root)
			var all []string
			for _, e := range run(root, false) {
				all = append(all, e.Error())
			}
			got := strings.Join(all, "\n")
			if (c.wants == "") != (got == "") || !strings.Contains(got, c.wants) {
				t.Errorf("want %q, got %q", c.wants, got)
			}
		})
	}
	// Whatever the year: the zone's two offsets are both in it.
	p, err := loadPolicy("../../" + policyPath)
	if err != nil {
		t.Fatal(err)
	}
	for y := 2026; y < 2036; y++ {
		p.validateCanary(time.Date(y, 6, 1, 0, 0, 0, 0, time.UTC), func(f string, a ...any) { t.Errorf("%d: "+f, append([]any{y}, a...)...) })
	}
}

// maintenance.sh silences tickets for the work and six hours after it. The
// canary is not among them: silenced, it would read as a broken ticket route.
func TestMaintenanceSilencesNoCanary(t *testing.T) {
	p, err := loadPolicy("../../" + policyPath)
	if err != nil {
		t.Fatal(err)
	}
	type matcher struct {
		Name, Value      string
		IsRegex, IsEqual bool
	}
	var got [][]matcher
	am := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Matchers []matcher }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.URL.Path != "/api/v2/silences" {
			t.Errorf("%s %v", r.URL.Path, err)
		}
		got = append(got, body.Matchers)
		_, _ = w.Write([]byte(`{"silenceID":"x"}`))
	}))
	defer am.Close()
	cmd := exec.Command("bash", "../../scripts/monitoring/maintenance.sh", "30m", "a test")
	cmd.Env = append(os.Environ(), "AM_URL="+am.URL)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	canary := matcher{"alertname", p.Canary.Alert, false, false}
	if len(got) != 2 || len(got[0]) != 1 || got[0][0] != (matcher{"urgency", "page", false, true}) ||
		len(got[1]) != 2 || got[1][0] != (matcher{"urgency", "ticket", false, true}) || got[1][1] != canary {
		t.Errorf("silences: %+v", got)
	}
}
