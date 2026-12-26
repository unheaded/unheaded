// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

// The delivery canary (ADR-116 R4, S-MONITOR-MONITORS Step 137): the policy's
// canary block becomes one rule that fires in that window every day at urgency
// ticket, and the rule's promtool test. It is the one alert above "none" that
// asks nothing of a person: it proves that a ticket reaches the mailer, which
// knows it by name and lists it nowhere (cmd/alert-mailer/canary.go).

import (
	"bytes"
	"fmt"
	"regexp"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	canaryRules = "monitoring/prometheus/rules/delivery-canary.yml"
	canaryTest  = "monitoring/prometheus/rules/tests/delivery-canary_test.yml"
	// canaryRunbook is a section of the wiki, as every alert of this sprint
	// links one (D7).
	canaryRunbook = "wiki/Alerting.md#the-delivery-canary-and-its-receipt"
	// canaryKnownBy is a series only a mailer that knows the canary makes.
	// Prometheus reads its rules from the checkout, so the rule is there before
	// the mailer that knows it runs; until then it does not fire, or the older
	// mailer would list it as a ticket.
	canaryKnownBy = "unheaded_alert_mailer_last_delivery_timestamp_seconds"
	// canaryLead bounds how long before the digest the window may begin.
	canaryLead = 6 * time.Hour
	// canaryMin is the shortest window: twice what cmd/alert-mailer gives a
	// canary to arrive.
	canaryMin = 30 * time.Minute
)

// Canary is the policy's canary block.
type Canary struct {
	Alert     string `yaml:"alert,omitempty"`
	WindowUTC string `yaml:"window_utc,omitempty"`
}

var canaryWindowRE = regexp.MustCompile(`^([01][0-9]|2[0-3]):([0-5][0-9])-([01][0-9]|2[0-3]):([0-5][0-9])$`)

// window is the canary's window in the UTC day. The same rule is in
// cmd/alert-mailer's parseCanaryWindow.
func (c Canary) window() (from, until time.Duration, err error) {
	m := canaryWindowRE.FindStringSubmatch(c.WindowUTC)
	if m == nil {
		return 0, 0, fmt.Errorf("canary.window_utc %q: want HH:MM-HH:MM", c.WindowUTC)
	}
	clock := func(h, min string) time.Duration {
		d, _ := time.ParseDuration(h + "h" + min + "m")
		return d
	}
	if from, until = clock(m[1], m[2]), clock(m[3], m[4]); until-from < canaryMin {
		return 0, 0, fmt.Errorf("canary.window_utc %q: want a window inside one UTC day, %s long at least", c.WindowUTC, canaryMin)
	}
	return from, until, nil
}

// validateCanary holds the block to itself and to the digest: on every day of
// the year now is in, whatever the zone's clock does, the window ends before
// the digest is due and begins no more than canaryLead before it.
func (p *Policy) validateCanary(now time.Time, bad func(string, ...any)) {
	c := p.Canary
	if c == (Canary{}) {
		return
	}
	if !promLabelRE.MatchString(c.Alert) {
		bad("canary.alert %q: want an alert name", c.Alert)
	}
	for _, n := range p.Mailer.Immediate {
		if n == c.Alert {
			bad("canary.alert %s is on mailer.immediate: a canary is never a mail of its own", n)
		}
	}
	for _, pr := range p.Promote {
		if pr.Alert == c.Alert {
			bad("canary.alert %s is under promote: its rule is made with urgency ticket already", c.Alert)
		}
	}
	from, until, err := c.window()
	if err != nil {
		bad("%v", err)
		return
	}
	loc, err := time.LoadLocation(p.Mailer.Timezone)
	at, cerr := time.Parse("15:04", p.Mailer.DigestAt)
	if err != nil || cerr != nil {
		return // said elsewhere
	}
	for day := time.Date(now.Year(), 1, 1, 0, 0, 0, 0, loc); day.Year() == now.Year(); day = day.AddDate(0, 0, 1) {
		due := time.Date(day.Year(), day.Month(), day.Day(), at.Hour(), at.Minute(), 0, 0, loc).UTC()
		midnight := due.Truncate(24 * time.Hour)
		if due.Before(midnight.Add(until)) || due.Sub(midnight.Add(from)) > canaryLead {
			bad("canary.window_utc %s: on %s the digest is at %sZ (mailer.digest_at %s %s): the window must end before it and begin at most %s before it, in summer and in winter",
				c.WindowUTC, day.Format(time.DateOnly), due.Format("15:04"), p.Mailer.DigestAt, p.Mailer.Timezone, canaryLead)
			return
		}
	}
}

// canaryRule is the one rule.
func canaryRule(p *Policy) (rule, error) {
	from, until, err := p.Canary.window()
	if err != nil {
		return rule{}, err
	}
	return rule{
		Alert: p.Canary.Alert,
		Expr: fmt.Sprintf("(hour() * 60 + minute() >= %d < %d) and on () (max(%s) >= 0)",
			int(from.Minutes()), int(until.Minutes()), canaryKnownBy),
		Labels: map[string]string{"severity": "none", "urgency": "ticket"},
		Annotations: map[string]string{
			"summary":     "Delivery canary: a ticket reaches the mailer (healthy while it fires once a day)",
			"description": fmt.Sprintf("Fires every day from %s UTC, on purpose, and is in no mail. The mailer writes down that it came; when it does not, the digest says that the ticket route is broken.", p.Canary.WindowUTC),
			"runbook_url": canaryRunbook,
		},
	}, nil
}

// renderCanary is the rule file and its test, nil without a canary.
func renderCanary(p *Policy) (rules, test []byte, err error) {
	if p.Canary == (Canary{}) {
		return nil, nil, nil
	}
	r, err := canaryRule(p)
	if err != nil {
		return nil, nil, err
	}
	head := "# SPDX-License-Identifier: GPL-3.0-or-later\n# GENERATED by go run ./cmd/alert-policy from " + policyPath + " (canary:). Do not edit.\n"
	enc := func(comment string, v any) ([]byte, error) {
		var buf bytes.Buffer
		buf.WriteString(head + comment)
		e := yaml.NewEncoder(&buf)
		e.SetIndent(2)
		err := e.Encode(v)
		return buf.Bytes(), err
	}
	if rules, err = enc("# The delivery canary: proof, once a day, that a ticket reaches the mailer.\n# It fires only while the mailer that knows it is scraped.\n",
		ruleFile{Groups: []ruleGroup{{Name: "delivery-canary", Interval: "1m", Rules: []rule{r}}}}); err != nil {
		return nil, nil, err
	}
	from, until, _ := p.Canary.window()
	type expAlert struct {
		Labels      map[string]string `yaml:"exp_labels"`
		Annotations map[string]string `yaml:"exp_annotations"`
	}
	type check struct {
		At     string     `yaml:"eval_time"`
		Alert  string     `yaml:"alertname"`
		Expect []expAlert `yaml:"exp_alerts"`
	}
	type series struct {
		Series string `yaml:"series"`
		Values string `yaml:"values"`
	}
	type world struct {
		Name     string   `yaml:"name"`
		Interval string   `yaml:"interval"`
		Input    []series `yaml:"input_series"`
		Checks   []check  `yaml:"alert_rule_test"`
	}
	minutes := func(d time.Duration) string { return fmt.Sprintf("%dm", int(d.Minutes())) }
	fires := []expAlert{{Labels: map[string]string{"severity": "none", "urgency": "ticket"}, Annotations: r.Annotations}}
	quiet := []expAlert{}
	doc := struct {
		RuleFiles []string `yaml:"rule_files"`
		Interval  string   `yaml:"evaluation_interval"`
		Tests     []world  `yaml:"tests"`
	}{
		RuleFiles: []string{"../delivery-canary.yml"}, Interval: "1m",
		Tests: []world{
			// 0 is a mailer that knows the canary and has no receipt yet.
			{"it fires in its window and at no other time", "1m", []series{{canaryKnownBy, "0x1500"}}, []check{
				{minutes(from - time.Minute), r.Alert, quiet}, {minutes(from), r.Alert, fires}, {minutes(until - time.Minute), r.Alert, fires}, {minutes(until), r.Alert, quiet}}},
			{"it does not fire at a mailer that does not know it", "1m", []series{}, []check{{minutes(from), r.Alert, quiet}}},
		},
	}
	if test, err = enc("# promtool test rules delivery-canary_test.yml (from this directory)\n", doc); err != nil {
		return nil, nil, err
	}
	return rules, test, nil
}
