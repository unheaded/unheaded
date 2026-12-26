// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package critalert

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// Some critical alerts are fired by whoever knocks: a decoy touched, a packet
// nothing allows. Held for those without an end, change belongs to the
// stranger: one touch every quarter of an hour stopped every deployment. So
// HoldChange, which Sword and Zhen's worker ask, holds for them for
// EnvOutsiderHold from the first and then goes on, and says so. Chaos asks
// Hold, which has no end: an experiment while somebody is inside waits until
// the alert ends or a person ends it. Any other critical alert holds both for
// as long as it fires.
const (
	// EnvOutsiderHold is how long change is held for alerts an outsider can
	// fire: a duration from 0s (not at all) to outsiderHoldMax; default 1h.
	EnvOutsiderHold = "CRITICAL_ALERT_OUTSIDER_HOLD"
	// EnvOutsiderAlerts names those alerts, separated by commas.
	EnvOutsiderAlerts = "CRITICAL_ALERT_OUTSIDER_ALERTS"

	defaultOutsiderHold   = time.Hour
	outsiderHoldMax       = 7 * 24 * time.Hour
	defaultOutsiderAlerts = "HoneypotTouched,HoneypotCredentialTried,EastTrafficUnexpected,DecoyBaitTaken,DecoyBaitRead,CanaryKeyUsed"
)

// outsiders is the bound and what it has seen. It lives under Tracker.mu.
type outsiders struct {
	names []string
	limit time.Duration

	// first and last frame one episode: from the first such alert until none
	// has fired for limit. Alerts that come and go, or from one decoy after
	// another, are one episode, or every new touch would hold anew.
	first, last time.Time
	passed      bool // that change goes on was logged for this episode
}

// BoundOutsiders reads the two settings and bounds HoldChange by them. A nil
// Tracker takes them too: an unusable setting is an error either way.
func (t *Tracker) BoundOutsiders(getenv func(string) string) error {
	o := &outsiders{limit: defaultOutsiderHold}
	if v := strings.TrimSpace(getenv(EnvOutsiderHold)); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < 0 || d > outsiderHoldMax {
			return fmt.Errorf("%s=%q: want a duration from 0s to %s, such as 1h", EnvOutsiderHold, v, outsiderHoldMax)
		}
		o.limit = d
	}
	list := strings.TrimSpace(getenv(EnvOutsiderAlerts))
	if list == "" {
		list = defaultOutsiderAlerts
	}
	for n := range strings.SplitSeq(list, ",") {
		n = strings.TrimSpace(n)
		if n == "" || len(n) > MaxField || strings.ContainsAny(n, " \t\n") {
			return fmt.Errorf("%s=%q: want alert names separated by commas", EnvOutsiderAlerts, list)
		}
		o.names = append(o.names, n)
	}
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.outside = o
	t.seeOutsiders()
	return nil
}

// seeOutsiders keeps the episode. It runs with every message and every
// minute (watch), so a quiet hour is seen without anyone asking. t.mu is held.
func (t *Tracker) seeOutsiders() {
	o := t.outside
	if o == nil {
		return
	}
	now := t.now()
	for _, a := range t.active {
		if !slices.Contains(o.names, a.Name) {
			continue
		}
		if o.last.IsZero() || now.Sub(o.last) > o.limit {
			*o = outsiders{names: o.names, limit: o.limit, first: now}
		}
		// A program that starts in the middle learns from the alert when it
		// began. A time to come is not believed.
		if !a.StartsAt.IsZero() && a.StartsAt.Before(o.first) {
			o.first = a.StartsAt
		}
		o.last = now
	}
}

// HoldChange is Hold for a deployment or a piece of work: held while a
// critical alert fires, but for alerts an outsider can fire only for the
// bounded time from the first. When change goes on past it, held is false and
// why says what still fires; it is logged once for each episode. Without
// BoundOutsiders it is Hold.
func (t *Tracker) HoldChange() (held bool, why string) {
	held, why = t.Hold()
	if !held {
		return false, ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	o := t.outside
	if o == nil {
		return true, why
	}
	for _, a := range t.active {
		if !slices.Contains(o.names, a.Name) {
			return true, why
		}
	}
	since := t.now().Sub(o.first)
	if since < o.limit {
		return true, why
	}
	why = fmt.Sprintf("going on although a %s: an outsider can fire it, and change is held for %s from the first, %s ago", why, o.limit, since.Round(time.Minute))
	if !o.passed {
		o.passed = true
		t.logf("[critalert] %s; chaos experiments stay held", why)
	}
	return false, why
}
