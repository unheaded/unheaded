// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// S-POSTERN-GATE Phase 7, Steps 157 and 158, on the policy the repository
// ships: a tunnel and an undeclared proxy are mailed at once, each kind by
// its name, and two more names in the immediate list do not lift the caps.
func seen(x *story, alert, label, value string, at time.Time) Alert {
	a := x.alert("firing", "", at)
	a.Labels = map[string]string{"alertname": alert, "urgency": "none", "host": "west", label: value}
	a.Fingerprint = alert + value
	return a
}

func TestATunnelMailsAtOnceAndEachKindForItself(t *testing.T) {
	x := newStory(t)
	first := seen(x, "HostTunnelSeen", "name", "ssh-reverse", x.c.t)
	second := seen(x, "HostTunnelSeen", "name", "cloudflared", x.c.t)
	proxy := seen(x, "UnknownProxySeen", "service", "kanban-app", x.c.t)
	for i, as := range [][]Alert{{first}, {first, second}, {first, second, proxy}} {
		if err := x.m.Page(Webhook{Alerts: as}); err != nil {
			t.Fatal(err)
		}
		if len(x.f.sent) != i+1 {
			t.Fatalf("after hand-over %d: %q", i+1, subjects(x.f))
		}
		x.c.t = x.c.t.Add(time.Minute)
	}
	for i, want := range []string{"HostTunnelSeen{host=west,name=ssh-reverse}", "HostTunnelSeen{host=west,name=cloudflared}", "UnknownProxySeen{host=west,service=kanban-app}"} {
		if !strings.Contains(x.f.sent[i].Subject, want) {
			t.Errorf("mail %d: %q, want %s", i+1, x.f.sent[i].Subject, want)
		}
	}
}

func TestTheCapsHoldWithATunnelAndAProxyAmongTheImmediate(t *testing.T) {
	x := newStory(t)
	var live []Alert
	for i := range 30 { // every 20 minutes from 10:00, a new one of each
		live = append(live, seen(x, "HostTunnelSeen", "name", fmt.Sprintf("t%02d", i), x.c.t), seen(x, "UnknownProxySeen", "service", fmt.Sprintf("s%02d", i), x.c.t))
		if err := x.m.Page(Webhook{Alerts: live}); err != nil {
			t.Fatal(err)
		}
		x.to(x.c.t.Add(20 * time.Minute))
	}
	x.to(onDay(25, 23, 59))
	hours := map[int]int{}
	pages := 0
	for i, m := range x.f.sent {
		if m.Urgency == "page" {
			pages++
			hours[x.at[i].Hour()]++
		}
	}
	// The caps, what may go past them in a day, then one a window.
	if limit := x.m.cfg.MaxPerDay + x.m.cfg.ImmediatePastCap + 14; pages > limit || pages < x.m.cfg.MaxPerDay {
		t.Errorf("%d pages on the day, want %d at most: %q", pages, limit, subjects(x.f))
	}
	for h, n := range hours {
		if n > x.m.cfg.MaxPerHour+x.m.cfg.ImmediatePastCap+1 {
			t.Errorf("%d pages in the hour of %d:00", n, h)
		}
	}
	if x.m.cfg.MaxPerDay != 6 || x.m.cfg.MaxPerHour != 3 || x.m.cfg.ImmediatePastCap != 4 {
		t.Errorf("the caps moved: %d a day, %d an hour, %d past them", x.m.cfg.MaxPerDay, x.m.cfg.MaxPerHour, x.m.cfg.ImmediatePastCap)
	}
}

// Review F2: "every tunnel mails". A second ssh -R beside a first is a mail
// of its own, inside the first one's window too; the same process is not.
func TestASecondTunnelOfOneNameMailsByItself(t *testing.T) {
	x := newStory(t)
	tunnel := func(process string) Alert {
		a := seen(x, "HostTunnelSeen", "name", "ssh-reverse", x.c.t)
		a.Labels["process"] = process
		a.Fingerprint += process
		return a
	}
	first, second := tunnel("4242-900"), tunnel("4243-900")
	for i, step := range []struct {
		as   []Alert
		want int
	}{{[]Alert{first}, 1}, {[]Alert{first, second}, 2}, {[]Alert{first, second}, 2}} {
		if err := x.m.Page(Webhook{Alerts: step.as}); err != nil {
			t.Fatal(err)
		}
		if len(x.f.sent) != step.want {
			t.Fatalf("after hand-over %d: %d mails, want %d: %q", i+1, len(x.f.sent), step.want, subjects(x.f))
		}
		x.c.t = x.c.t.Add(time.Minute)
	}
	for i, want := range []string{"process=4242-900", "process=4243-900"} {
		if !strings.Contains(x.f.sent[i].Subject, want) {
			t.Errorf("mail %d: %q, want %s", i+1, x.f.sent[i].Subject, want)
		}
	}
}

// Review S1 and S2: 1,260 decoys and one real tunnel are held back and go in
// one mail. The mail begins with a line for each kind, the rarest first.
func TestAHeldFloodDoesNotBuryTheRareOne(t *testing.T) {
	x := newStory(t)
	tunnel := func(name string, i int, at time.Time) Alert {
		a := seen(x, "HostTunnelSeen", "name", name, at)
		a.Labels["process"] = fmt.Sprintf("%d-%d", i, 100*i)
		a.Fingerprint += a.Labels["process"]
		a.Annotations = map[string]string{"summary": "process: " + a.Labels["process"]}
		return a
	}
	live := []Alert{tunnel("ssh-reverse", 7, x.c.t)}
	for i := range 1260 {
		live = append(live, tunnel("ngrok", 1000+i, x.c.t.Add(time.Duration(i+1)*time.Second)))
	}
	if err := x.m.Page(Webhook{Alerts: live}); err != nil {
		t.Fatal(err)
	}
	if len(x.f.sent) != 1 {
		t.Fatalf("%d mails, want 1", len(x.f.sent))
	}
	lines := strings.Split(x.f.sent[0].Body, "\n")
	for i, want := range []string{
		"1261 alerts, the rarest kind first:",
		"- 1 x HostTunnelSeen{host=west,name=ssh-reverse}: 7-700 (",
		"- 1260 x HostTunnelSeen{host=west,name=ngrok}, the newest: 2259-225900 (",
	} {
		if !strings.HasPrefix(lines[i], want) {
			t.Errorf("line %d: %q, want %q", i+1, lines[i], want)
		}
	}
	if !strings.Contains(lines[2], "2258-225800 (") || !strings.Contains(lines[2], "2257-225700 (") || strings.Contains(lines[2], "2256-225600") {
		t.Errorf("the newest three: %q", lines[2])
	}
	if n := strings.Count(x.f.sent[0].Body, "process: "); n != 1261 {
		t.Errorf("%d of 1261 are in the list below", n)
	}
}

func TestAShortPageHasNoHead(t *testing.T) {
	x := newStory(t)
	if err := x.m.Page(Webhook{Alerts: []Alert{seen(x, "HostTunnelSeen", "name", "ssh-reverse", x.c.t), seen(x, "UnknownProxySeen", "service", "kanban-app", x.c.t)}}); err != nil {
		t.Fatal(err)
	}
	if len(x.f.sent) != 1 || !strings.HasPrefix(x.f.sent[0].Body, "Burning now:") {
		t.Fatalf("%q", x.f.sent)
	}
}

// Review S3: a flood at the most HOST_TUNNELS_MAX allows fits in one
// hand-over. Every minute all of them are new, and each fires on for the five
// minutes of keep_firing_for: seven rounds, and one that is just resolved.
func TestTheMostTunnelsFitInOneHandOver(t *testing.T) {
	read := func(re string, path ...string) string {
		b, err := os.ReadFile(filepath.Join(append([]string{"..", ".."}, path...)...))
		if err != nil {
			t.Fatal(err)
		}
		m := regexp.MustCompile(re).FindSubmatch(b)
		if m == nil {
			t.Fatalf("%s: no %s", filepath.Join(path...), re)
		}
		return string(m[1])
	}
	most, err := strconv.Atoi(read(`"\$tunnels_max" -le ([0-9]+)`, "scripts", "monitoring", "host-inventory.sh"))
	if err != nil {
		t.Fatal(err)
	}
	// The longest of its texts as it is written, and room for the summary and the link.
	text := read(`(?s)- alert: HostTunnelSeen\n.*?description: "[^\n]*\{\{ else \}\}([^\n]*)\n`, "monitoring", "prometheus", "rules", "host.yml") + strings.Repeat("x", 250)
	one := map[string]any{
		"status": "resolved", "fingerprint": strings.Repeat("f", 16), "startsAt": "2026-12-29T22:25:46.123456789Z", "endsAt": "2026-12-29T22:25:46.123456789Z",
		"labels":       map[string]string{"alertname": "HostTunnelSeen", "host": "west", "name": strings.Repeat("x", 32), "process": "4194304-12345678901", "severity": "critical", "urgency": "none"},
		"annotations":  map[string]string{"text": text},
		"generatorURL": "http://unheaded-prometheus:9090/graph?g0.expr=" + strings.Repeat("x", 200),
	}
	b, err := json.Marshal(one)
	if err != nil {
		t.Fatal(err)
	}
	if size := 8 * (most + 2) * (len(b) + 1); size > maxWebhookBytes*9/10 {
		t.Errorf("%d tunnels: %d bytes in one hand-over, the mailer reads %d", most, size, maxWebhookBytes)
	}
}
