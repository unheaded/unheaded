// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// S-POSTERN-GATE Phase 7. A tunnel that somebody started and a proxy that
// nobody declared are mailed at once, and nothing that announces work on the
// host quiets them: an intruder can start a tunnel during a reboot, and can
// also write a planned-stop mark or a silence that looks like ours.
var neverQuiet = []string{"HostTunnelSeen", "UnknownProxySeen"}

func TestTheyMailAtOnceAndCannotBeSnoozed(t *testing.T) {
	defer func(f func() time.Time) { today = f }(today)
	today = func() time.Time { return time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC) }
	for _, n := range neverQuiet {
		p, err := loadPolicy(filepath.Join("..", "..", policyPath))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(p.Mailer.Immediate, n) {
			t.Errorf("mailer.immediate lacks %s", n)
		}
		i := slices.IndexFunc(p.Promote, func(pr Promotion) bool { return pr.Alert == n })
		if i < 0 {
			t.Errorf("%s is not promoted", n)
			continue
		}
		refused := func(what string) {
			t.Helper()
			var hit bool
			for _, e := range p.validate() {
				hit = hit || strings.Contains(e.Error(), "never_quiet")
			}
			if !hit {
				t.Errorf("%s: %s is accepted", n, what)
			}
		}
		if errs := p.validate(); len(errs) > 0 {
			t.Fatal(errs)
		}
		for _, until := range []string{"01-15-2027", "12-01-2026"} {
			p.Promote[i].Snooze = Snooze{SnoozeUntil: until, SnoozeReason: "planned work"}
			refused("a snooze until " + until)
		}
		p.Promote[i].Snooze, p.Promote[i].Urgency = Snooze{}, "ticket"
		refused("a ticket")
	}
	if p, _ := loadPolicy(filepath.Join("..", "..", policyPath)); !slices.Contains(p.Mailer.ImmediateKeyLabels, "name") {
		t.Error("mailer.immediate_key_labels lacks name: a second kind of tunnel would share the first one's hour")
	}
}

type matcher struct {
	Name, Value      string
	IsRegex, IsEqual bool
}

// quiets says whether a silence or a rule with these matchers takes an alert
// with these labels, as Alertmanager judges it: all of them have to hold, and
// a label that is not there is "".
func quiets(ms []matcher, labels map[string]string) bool {
	for _, m := range ms {
		hit := labels[m.Name] == m.Value
		if m.IsRegex {
			hit = regexp.MustCompile("^(?:" + m.Value + ")$").MatchString(labels[m.Name])
		}
		if hit != m.IsEqual {
			return false
		}
	}
	return true
}

var matcherRE = regexp.MustCompile(`^([a-z_]+)(=~|!~|!=|=)"(.*)"$`)

func parseMatchers(t *testing.T, in []string) (out []matcher) {
	t.Helper()
	for _, s := range in {
		m := matcherRE.FindStringSubmatch(s)
		if m == nil {
			t.Fatalf("matcher %q", s)
		}
		out = append(out, matcher{Name: m[1], Value: strings.ReplaceAll(m[3], `\\`, `\`), IsRegex: strings.HasSuffix(m[2], "~"), IsEqual: m[2][0] == '='})
	}
	return out
}

// firingLabels is every label set hand rule name can fire with, with one value
// for each label its expression may add.
func firingLabels(t *testing.T, name string) (out []map[string]string) {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join("..", "..", "monitoring", "prometheus", "rules", "*.yml"))
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Groups []struct {
				Rules []struct {
					Alert, Expr string
					Labels      map[string]string
				}
			}
		}
		if err := yaml.Unmarshal(data, &doc); err != nil {
			t.Fatal(err)
		}
		for _, g := range doc.Groups {
			for _, r := range g.Rules {
				if r.Alert != name {
					continue
				}
				if strings.Contains(r.Expr, "planned") || strings.Contains(r.Expr, "maintenance") {
					t.Errorf("%s asks for a planned stop: %s", name, r.Expr)
				}
				l := map[string]string{"alertname": name, "host": "west", "name": "ssh-reverse", "service": "kanban-app", "process": "4242-900"}
				for k, v := range r.Labels {
					l[k] = v
				}
				out = append(out, l)
			}
		}
	}
	if len(out) == 0 {
		t.Fatalf("no rule %s", name)
	}
	return out
}

// Step 160. maintenance.sh runs as it is, against an Alertmanager that keeps
// what it is sent; planned-stop.sh writes its mark. No silence they make takes
// either alert, and no route, mute or inhibition of the generated
// configuration keeps it from the mailer.
func TestNoWindowQuietsATunnelOrAnUnknownProxy(t *testing.T) {
	for _, tool := range []string{"bash", "curl", "python3"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s is required", tool)
		}
	}
	var mu sync.Mutex
	var silences [][]matcher
	am := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v2/silences" {
			var s struct{ Matchers []matcher }
			b, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
			if err := json.Unmarshal(b, &s); err != nil || len(s.Matchers) == 0 {
				t.Errorf("silence %s: %v", b, err)
			}
			mu.Lock()
			silences = append(silences, s.Matchers)
			mu.Unlock()
			_, _ = io.WriteString(w, `{"silenceID":"x"}`)
			return
		}
		_, _ = io.WriteString(w, `[]`)
	}))
	defer am.Close()
	marks := t.TempDir()
	for _, args := range [][]string{{"30m", "work"}, {"--planned", "30m", "work"}, {"--planned=all", "24h", "work"}, {"--planned=HostTunnelSeen", "30m", "work"}, {"--planned=ssh-reverse", "30m", "work"}} {
		cmd := exec.CommandContext(t.Context(), "bash", append([]string{filepath.Join("..", "..", "scripts", "monitoring", "maintenance.sh")}, args...)...)
		cmd.Env = append(os.Environ(), "AM_URL="+am.URL, "PLANNED_STOP_DIR="+marks, "PLANNED_STOP_SUDO=")
		out, err := cmd.CombinedOutput()
		if (err != nil) != (args[0] == "--planned=HostTunnelSeen") { // a mark's scope is in lower case
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
	if b, err := os.ReadFile(filepath.Join(marks, "planned_stop.prom")); err != nil || !strings.Contains(string(b), `scope="all"`) {
		t.Fatalf("no planned-stop mark was written: %v %s", err, b)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(silences) < 8 {
		t.Fatalf("%d silences, want two for each call", len(silences))
	}
	// The other half: these silences do take a page of an SLO.
	if !slices.ContainsFunc(silences, func(s []matcher) bool {
		return quiets(s, map[string]string{"alertname": "SLOBurn", "urgency": "page"})
	}) {
		t.Fatal("no silence takes a page: this test sees nothing")
	}

	data, err := os.ReadFile(filepath.Join("..", "..", amConfig))
	if err != nil {
		t.Fatal(err)
	}
	var f amFile
	if err := yaml.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	for _, name := range neverQuiet {
		for _, l := range firingLabels(t, name) {
			for _, s := range silences {
				if quiets(s, l) {
					t.Errorf("%s: a maintenance window silences it: %+v", name, s)
				}
			}
			for _, in := range f.InhibitRules {
				if quiets(parseMatchers(t, in.TargetMatchers), l) {
					t.Errorf("%s: another alert inhibits it: %+v", name, in)
				}
			}
			at := slices.IndexFunc(f.Route.Routes, func(r amRoute) bool { return quiets(parseMatchers(t, r.Matchers), l) })
			if at < 0 {
				t.Errorf("%s reaches no route: it is never mailed", name)
				continue
			}
			if r := f.Route.Routes[at]; r.Receiver != "page" || r.GroupWait != "10s" || len(r.MuteTimeIntervals) > 0 {
				t.Errorf("%s takes the route %+v, want the immediate one, never muted", name, r)
			}
		}
	}
}
