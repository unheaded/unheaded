// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/expectations"
)

// Step 96: --interval zero or negative is refused: a warden that never
// checks must not look healthy. So is every other setting that would switch
// a check off or open a door.
func TestSettingsThatWouldBlindTheWardenAreRefused(t *testing.T) {
	h := newHost(t)
	for _, bad := range [][]string{
		{"--interval", "0"}, {"--interval", "0s"}, {"--interval", "-1m"}, {"--interval", "soon"}, {"--interval", "10ms"},
		{"--systemctl-timeout", "0s"}, {"--http-timeout", "-4s"}, {"--boot-grace", "x"},
		{"--not-ready-after", "0"}, {"--clear-after", "0"}, {"--probes", "0"}, {"--probes", "1000"},
		{"--listen", "0.0.0.0:19132"}, {"--listen", "192.0.2.1:19132"}, {"--listen", ":19132"}, {"--listen", "localhost:19132"},
		{"--registry", "relative.yaml"}, {"--textfile-dir", "/a/../b"}, {"--state-dir", "state"},
		{"--host-state", "../host_state.prom"}, {"--host-state", ""}, {"--user-units", "/etc/passwd"},
		{"--max-textfile-bytes", "0"}, {"--max-metrics-bytes", "-1"}, {"--max-out-bytes", "12"}, {"--max-out-bytes", "many"},
		{"--systemctl", "systemctl"}, {"--ca", "ca.pem"}, {"--status-file", "status.json"},
		{"--no-such-flag"}, {"extra"},
	} {
		var errout strings.Builder
		_, code, exit := parseRun(h.args(bad...), io.Discard, &errout)
		if !exit || code != 2 || !strings.Contains(errout.String(), "Try 'warden run --help'") {
			t.Errorf("warden run %v: exit %v code %d: %s", bad, exit, code, errout.String())
		}
	}
	cfg := h.config()
	if cfg.interval != time.Minute || cfg.httpTimeout != 4*time.Second || cfg.systemctlTimeout != 10*time.Second || cfg.bootGrace != 30*time.Minute ||
		cfg.notReadyAfter != 3 || cfg.clearAfter != 2 || cfg.hostStateMaxAge != 5*time.Minute || cfg.maxMetrics != 4<<20 || cfg.maxTextfile != 1<<20 {
		t.Errorf("the defaults are not the plan's: %+v", cfg)
	}
	if cfg.statusFile != h.path("state/status.json") {
		t.Errorf("status file %q", cfg.statusFile)
	}
}

// Every setting has a variable, and the flag wins over it.
func TestSettingsHaveVariables(t *testing.T) {
	h := newHost(t)
	t.Setenv("WARDEN_INTERVAL", "5m")
	t.Setenv("WARDEN_FILE_ROOTS", "/srv/backups:/var/lib/unheaded/textfile")
	t.Setenv("WARDEN_LOCAL_ADDRS", "192.0.2.7")
	t.Setenv("UNHEADED_TLS_CA_CERT", "/etc/unheaded/tls/ca.pem")
	var errout strings.Builder
	cfg, _, exit := parseRun([]string{"--host", "west", "--state-dir", h.path("state")}, io.Discard, &errout)
	if exit {
		t.Fatal(errout.String())
	}
	if cfg.interval != 5*time.Minute || len(cfg.fileRoots) != 2 || len(cfg.localAddrs) != 1 || cfg.caFile != "/etc/unheaded/tls/ca.pem" ||
		cfg.registry != "/etc/unheaded/expectations.yaml" || cfg.listen != "127.0.0.1:19132" || cfg.textfileDir != "/var/lib/unheaded/textfile" {
		t.Errorf("%+v", cfg)
	}
	if cfg, _, _ := parseRun([]string{"--interval", "2m", "--state-dir", h.path("state")}, io.Discard, &errout); cfg.interval != 2*time.Minute {
		t.Errorf("the flag did not win over the variable: %s", cfg.interval)
	}
	t.Setenv("WARDEN_INTERVAL", "never")
	if _, code, exit := parseRun(nil, io.Discard, &errout); !exit || code != 2 {
		t.Error("a variable that is no length of time was taken")
	}
	// Set to nothing is said on purpose: for a reader that switches it off, for
	// a setting that needs a value it is refused like any other wrong one.
	t.Setenv("WARDEN_INTERVAL", "")
	if _, code, exit := parseRun(nil, io.Discard, &errout); !exit || code != 2 {
		t.Error("an interval set to nothing was taken")
	}
	t.Setenv("WARDEN_INTERVAL", "1m")
	t.Setenv("WARDEN_USER_UNITS", "")
	t.Setenv("WARDEN_RELAY_METRICS", "")
	if cfg, _, exit := parseRun(nil, io.Discard, &errout); exit || cfg.userUnits != "" || cfg.relayMetrics != "" {
		t.Errorf("a reader switched off by an empty variable: user units %q, relay %q", cfg.userUnits, cfg.relayMetrics)
	}
	t.Setenv("STATE_DIRECTORY", "/var/lib/unheaded/warden-of-systemd")
	if cfg, _, _ := parseRun(nil, io.Discard, &errout); cfg.stateDir != "/var/lib/unheaded/warden-of-systemd" {
		t.Errorf("state directory %q, want systemd's", cfg.stateDir)
	}
	for _, s := range settings() {
		if want := "WARDEN_" + strings.ToUpper(strings.ReplaceAll(s.flag, "-", "_")); s.env != want {
			t.Errorf("--%s has the variable %s, want %s", s.flag, s.env, want)
		}
	}
}

// Step 96: a row of this host whose kind the warden cannot evaluate: it
// refuses to start and names it. So does a host that has no warden, and a
// registry in which the warden would judge nothing.
func TestRefusesToStartOnWhatItCannotJudge(t *testing.T) {
	h := newHost(t)
	it := item{row: expectations.Row{Signal: "west/volume/dns", Kind: expectations.KindVolume}}
	if err := route(&it, h.config()); err == nil || !strings.Contains(err.Error(), "kind volume: this warden has no evaluator") {
		t.Errorf("a kind with no evaluator: %v", err)
	}
	// Through the whole start, with rows the loader takes and this host cannot judge.
	err := h.try(unitRow("app", "enabled")+h.fileRow("ok", "")+row("file", "far", "match: /srv/elsewhere/LATEST\ncadence: 1d\nproduced_by: x")+userTimerRow("mine", "cadence: 1d"), "--user-units", "")
	for _, want := range []string{"west/file/far", "west/timer/mine"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not name %s: %v", want, err)
		}
	}
	if err != nil && (strings.Contains(err.Error(), "west/unit/app") || strings.Contains(err.Error(), "west/file/ok")) {
		t.Errorf("the refusal names a row that can be judged: %v", err)
	}
	for _, host := range []string{"pihole", "north", ""} {
		if err := h.try(unitRow("app", "enabled"), "--host", host); err == nil || !strings.Contains(err.Error(), "has no warden") {
			t.Errorf("--host %q: %v", host, err)
		}
	}
	h.write("sources.yaml", "schema: unheaded.logging.sources/v1\nsources:\n  - {id: west/app, host: west, kind: journal-unit, match: app.service, retention: operational, max_silence: 6h, canary: logger, owner: architect, status: shipped}\n", 0)
	if err := h.try(row("series", "s", "match: s\nform: present\nmax_silence: 1h\nproduced_by: x")); err == nil || !strings.Contains(err.Error(), "checks nothing") {
		t.Errorf("a registry with nothing for the warden: %v", err)
	}
}

// The plan says of every row of the host who looks at it, or why nobody does.
func TestPlanDisposesOfEveryRow(t *testing.T) {
	h := newHost(t)
	h.start(unitRow("app", "enabled") +
		row("unit", "later", "match: later.service\nboot: enabled\nstatus: \"planned: some day soon\"") +
		row("unit", "never", "match: never.service\nstatus: \"waived: a demo nobody runs\"") +
		row("series", "s", "match: s\nform: present\nmax_silence: 1h\nproduced_by: x") +
		row("workflow", "ci", "match: ci.yml\ncadence: 1d") +
		"  - signal: east/unit/other\n    host: east\n    kind: unit\n    match: other.service\n    boot: enabled\n    absence: the thing this stands for does not work any more\n    owner: stevie\n    runbook: wiki/Page.md#unit\n")
	got := map[string]string{}
	for _, it := range h.w.plan {
		got[it.row.Signal] = it.via + "|" + it.disposition
	}
	want := map[string]string{
		"west/unit/app": "unit|", "west/unit/later": "|planned", "west/unit/never": "|waived", "west/series/s": "|elsewhere", "west/workflow/ci": "|elsewhere",
		"west/log-source/app": "|elsewhere", "pihole/log-source/dns": "relay|", "pihole/log-source/web": "|gap",
	}
	for s, w := range want {
		if got[s] != w {
			t.Errorf("%s: %q, want %q", s, got[s], w)
		}
	}
	if _, there := got["east/unit/other"]; there || len(got) != len(want) {
		t.Errorf("the plan of west: %v", got)
	}
}

// Step 96: /ready is 503 until one full cycle has ended, and again when the
// warden has stopped looking or cannot write down what it saw.
func TestReadyOnlyAfterAFullCycle(t *testing.T) {
	now := time.Unix(t0, 0)
	h := &health{stale: 3 * time.Minute, now: func() time.Time { return now }, started: now}
	srv := httptest.NewServer(h.mux())
	defer srv.Close()
	get := func(path string) (int, string) {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
	want := func(when, path string, status int, words string) {
		t.Helper()
		if code, body := get(path); code != status || !strings.Contains(body, words) {
			t.Errorf("%s: %s is %d %s, want %d %q", when, path, code, body, status, words)
		}
	}
	want("at the start", "/ready", 503, "no cycle has ended yet")
	want("at the start", "/health", 200, "ok")
	now = now.Add(3*time.Minute + time.Second)
	want("when no cycle ever begins", "/health", 503, "no cycle has begun")
	h.begin()
	want("while the first cycle runs", "/ready", 503, "no cycle has ended yet")
	h.end(true)
	want("after a cycle", "/ready", 200, "ready")
	h.begin()
	h.end(false)
	want("after a cycle that could not be written", "/ready", 503, "could not be written down")
	h.begin()
	h.end(true)
	now = now.Add(3*time.Minute + time.Second)
	want("after the loop has stood still", "/ready", 503, "too long ago")
	want("after the loop has stood still", "/health", 503, "no cycle has begun")
	h.begin()
	want("while a late cycle runs", "/health", 200, "ok")
	if code, _ := get("/metrics"); code != 404 {
		t.Errorf("/metrics is served (%d): the warden's figures go through the textfile only", code)
	}
	resp, err := http.Post(srv.URL+"/ready", "text/plain", nil)
	if err != nil {
		t.Fatalf("POST /ready: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST /ready: %d, want 405", resp.StatusCode)
	}
}

// The whole program: it serves 503 while its first cycle runs, 200 after it,
// writes the three files, and stops when told to.
func TestRunLoop(t *testing.T) {
	h := newHost(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	h.start(unitRow("app", "enabled"), "--listen", addr, "--interval", "1s")
	h.w.now = time.Now
	h.units["app.service"] = running
	gate := make(chan struct{})
	fake := h.w.systemctl
	h.w.systemctl = func(ctx context.Context, argv []string) ([]byte, error) {
		<-gate
		return fake(ctx, argv)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan int, 1)
	go func() { done <- h.w.run(ctx, io.Discard) }()
	status := func() int {
		resp, err := http.Get("http://" + addr + "/ready")
		if err != nil {
			return 0
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	deadline := time.Now().Add(20 * time.Second)
	for status() == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if got := status(); got != http.StatusServiceUnavailable {
		t.Errorf("/ready is %d while the first cycle has not ended, want 503", got)
	}
	close(gate)
	for status() != http.StatusOK && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if got := status(); got != http.StatusOK {
		t.Errorf("/ready is %d after a cycle, want 200", got)
	}
	for _, f := range []string{"textfile/warden.prom", "state/status.json", "state/state.json"} {
		if _, err := os.Stat(h.path(f)); err != nil {
			t.Errorf("%s was not written: %v", f, err)
		}
	}
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("exit %d after a stop", code)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the warden did not stop")
	}
	if !strings.Contains(h.logs.String(), "warden started") || !strings.Contains(h.logs.String(), "warden stopped") {
		t.Errorf("the journal:\n%s", h.logs.String())
	}
	// A port that is taken is an exit, not a warden without its listener.
	busy, _ := net.Listen("tcp", "127.0.0.1:0")
	defer func() { _ = busy.Close() }()
	h.start(unitRow("app", "enabled"), "--listen", busy.Addr().String())
	if code := h.w.run(t.Context(), io.Discard); code != 1 {
		t.Errorf("exit %d with its port taken, want 1", code)
	}
}

// run --once does one cycle and writes it down; --dry-run prints what it
// found and writes nothing. Both through the command line, with the test
// binary standing in for systemctl.
func TestOnceAndDryRun(t *testing.T) {
	h := newHost(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h.write("registry.yaml", testHead+unitRow("app", "enabled")+h.fileRow("LATEST", ""), 0)
	h.write("sources.yaml", testSources, 0)
	args := h.args("--systemctl", self)

	code, out, errout := call(append([]string{"run", "--dry-run"}, args...)...)
	if code != 0 || !strings.Contains(out, "west/unit/app") || !strings.Contains(out, "missing") || !strings.Contains(out, "west: 5 rows, 3 checked") {
		t.Errorf("--dry-run: exit %d\n%s\n%s", code, out, errout)
	}
	for _, d := range []string{"textfile", "state"} {
		if left, _ := os.ReadDir(h.path(d)); len(left) != 0 {
			t.Errorf("--dry-run wrote into %s: %v", d, left)
		}
	}

	code, out, errout = call(append([]string{"run", "--once"}, args...)...)
	if code != 0 || out != "" {
		t.Errorf("--once: exit %d, stdout %q\n%s", code, out, errout)
	}
	prom, _ := os.ReadFile(h.path("textfile/warden.prom"))
	if !strings.Contains(string(prom), `unheaded_expectation_missing{signal="west/unit/app",kind="unit"} 0`) ||
		!strings.Contains(string(prom), `unheaded_expectation_missing{signal="west/file/LATEST",kind="file"} 1`) {
		t.Errorf("--once wrote:\n%s", prom)
	}
	if !strings.Contains(errout, `"message":"finding opened"`) || !strings.Contains(errout, `"service":"warden"`) {
		t.Errorf("the journal of --once:\n%s", errout)
	}
	// A second --once takes up the first one's state: no second line for the same finding.
	_, _, errout = call(append([]string{"run", "--once"}, args...)...)
	if strings.Contains(errout, "finding opened") {
		t.Errorf("a finding was said twice across two runs:\n%s", errout)
	}

	// What cannot be judged or read is an exit, with the row named.
	if code, _, errout := call(append([]string{"run", "--once"}, h.args("--file-roots", "")...)...); code != 3 || !strings.Contains(errout, "refusing to start") || !strings.Contains(errout, "west/file/LATEST") {
		t.Errorf("a row that cannot be judged: exit %d: %s", code, errout)
	}
	if code, _, _ := call(append([]string{"run", "--once"}, h.args("--registry", h.path("gone.yaml"))...)...); code != 3 {
		t.Errorf("a registry that is not there: exit %d", code)
	}
	if code, _, _ := call(append([]string{"run", "--once"}, h.args("--textfile-dir", h.path("gone"))...)...); code != 1 {
		t.Errorf("a textfile directory that is not there: exit %d", code)
	}
}

// Step 96: --version and --help in the house shape.
func TestRunCommandLine(t *testing.T) {
	for _, c := range []struct {
		args        []string
		code        int
		out, errout string
	}{
		{[]string{"--help"}, 0, "run", ""},
		{[]string{"run", "--help"}, 0, "--interval", ""},
		{[]string{"run", "--help"}, 0, "WARDEN_FILE_ROOTS", ""},
		{[]string{"run", "--version"}, 0, "(unheaded)", ""},
		{[]string{"run", "--man"}, 0, ".TH", ""},
		{[]string{"run", "--interval", "0"}, 2, "", "Try 'warden run --help'"},
		{[]string{"run", "--bogus"}, 2, "", "bogus"},
	} {
		code, out, errout := call(c.args...)
		if code != c.code || !strings.Contains(out, c.out) || !strings.Contains(errout, c.errout) {
			t.Errorf("warden %v: exit %d, want %d\nstdout: %s\nstderr: %s", c.args, code, c.code, out, errout)
		}
	}
}

// No value an adopter may want to change is a constant: each is a setting,
// and each setting has its line in the wiki page that owns the service, with
// its flag, its variable and its default.
func TestEverySettingIsInTheWiki(t *testing.T) {
	raw, err := os.ReadFile("../../wiki/Service-Warden.md")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(raw), "\n")
	for _, s := range settings() {
		found := false
		for _, l := range lines {
			if strings.HasPrefix(l, "| `--"+s.flag+"` | `"+s.env+"` | ") && (s.def == "" || strings.Contains(l, "`"+s.def+"`")) {
				found = true
			}
		}
		if !found {
			t.Errorf("wiki/Service-Warden.md has no line for --%s with %s and its default %q", s.flag, s.env, s.def)
		}
	}
	unit, err := os.ReadFile("../../deploy/systemd/unheaded-warden.service")
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{}
	for _, s := range settings() {
		known[s.env] = true
	}
	for _, dropin := range []string{"", ".d/west.conf", ".d/east.conf"} {
		text := string(unit)
		if dropin != "" {
			raw, err := os.ReadFile("../../deploy/systemd/unheaded-warden.service" + dropin)
			if err != nil {
				t.Fatal(err)
			}
			text = string(raw)
		}
		for _, l := range strings.Split(text, "\n") {
			if name, _, ok := strings.Cut(strings.TrimPrefix(l, "Environment="), "="); ok && strings.HasPrefix(l, "Environment=WARDEN_") && !known[name] {
				t.Errorf("the unit%s sets %s, which is no setting of the warden", dropin, name)
			}
		}
	}
}

// The unit runs the settings it is shipped with: the shipped Environment=
// lines and each host's drop-in are taken by the warden's own parser.
func TestTheUnitsOwnSettingsAreTaken(t *testing.T) {
	for _, dropin := range []string{"west.conf", "east.conf"} {
		host := strings.TrimSuffix(dropin, ".conf")
		// In the order systemd reads them: "-" comes before ".".
		for _, f := range []string{"../../deploy/systemd/unheaded-warden.service", "../../deploy/systemd/unheaded-warden.service.d/" + host + "-beats.conf", "../../deploy/systemd/unheaded-warden.service.d/" + dropin} {
			raw, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			for _, l := range strings.Split(string(raw), "\n") {
				if kv, ok := strings.CutPrefix(l, "Environment=WARDEN_"); ok {
					k, v, _ := strings.Cut(kv, "=")
					t.Setenv("WARDEN_"+k, v)
				}
			}
		}
		var errout strings.Builder
		cfg, code, exit := parseRun(nil, io.Discard, &errout)
		if exit {
			t.Fatalf("%s: the unit's own settings are refused (exit %d): %s", dropin, code, errout.String())
		}
		if want := strings.TrimSuffix(dropin, ".conf"); cfg.host != want || len(cfg.fileRoots) != map[string]int{"west": 3, "east": 2}[host] || cfg.listen != "127.0.0.1:19132" || cfg.caFile != "/etc/unheaded/tls/ca.pem" {
			t.Errorf("%s: %+v", dropin, cfg)
		}
		if cfg.beatTo[0].Host != host || cfg.beatKey != "/etc/unheaded/keys/warden-"+host+".key" || cfg.beatIdentity != "warden-"+host || cfg.receipts == "" {
			t.Errorf("%s: the beat: %+v key %s as %s, receipts %q", dropin, cfg.beatTo, cfg.beatKey, cfg.beatIdentity, cfg.receipts)
		}
		if dropin == "east.conf" && (cfg.userUnits != "" || cfg.relayMetrics != "") {
			t.Errorf("east: the readers it has no use for are on: %q %q", cfg.userUnits, cfg.relayMetrics)
		}
	}
}

// dying is a listener that serves until it is told to break.
type dying struct {
	net.Listener
	broken chan struct{}
}

func (d *dying) Accept() (net.Conn, error) {
	<-d.broken
	return nil, errors.New("accept: too many open files in system")
}

// A warden whose health listener stopped ends with an error after its cycle,
// and does not look on unseen: systemd starts it again on that code.
func TestADeadHealthListenerEndsTheWarden(t *testing.T) {
	h := newHost(t)
	h.start(unitRow("app", "enabled"), "--interval", "1h")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	d := &dying{Listener: ln, broken: make(chan struct{})}
	cycles := make(chan struct{}, 10)
	done := make(chan int, 1)
	go func() {
		done <- h.w.watch(t.Context(), d, &health{stale: time.Hour, now: time.Now, started: time.Now()}, func() error { cycles <- struct{}{}; return nil })
	}()
	<-cycles
	select {
	case code := <-done:
		t.Fatalf("exit %d with a listener that serves", code)
	case <-time.After(50 * time.Millisecond):
	}
	close(d.broken)
	select {
	case code := <-done:
		if code != 1 {
			t.Errorf("exit %d, want 1", code)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("still running with a dead health listener")
	}
}
