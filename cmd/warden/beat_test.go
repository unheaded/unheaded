// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"unheaded/pkg/auth"
	"unheaded/pkg/auth/authtest"
	"unheaded/pkg/expectations"
	utls "unheaded/pkg/tls"
	"unheaded/pkg/wardenbeat"
)

// The beat as `warden run` sends it (S-MONITOR-MONITORS Step 133). What a beat
// says of the own mailer is held in pkg/wardenbeat; here: when one goes, that
// it holds the cycle, that no cycle waits for it, and the goodbye.

// post is one beat a fake mailer was sent.
type posted struct {
	to   string
	beat expectations.Beat
}

// fakeMailers takes the beats of a beater.
type fakeMailers struct {
	mu    sync.Mutex
	got   []posted
	reply func(to string) wardenbeat.Reply
	block chan struct{} // not nil: a post waits for it, or for its context
}

func (f *fakeMailers) post(ctx context.Context, to wardenbeat.Target, body []byte) wardenbeat.Reply {
	b, err := expectations.DecodeBeat(strings.NewReader(string(body)))
	if err != nil {
		panic(err)
	}
	f.mu.Lock()
	f.got = append(f.got, posted{to.Host, b})
	block := f.block
	f.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return wardenbeat.Reply{Outcome: wardenbeat.Canceled}
		}
	}
	if f.reply != nil {
		return f.reply(to.Host)
	}
	if to.Host == "west" {
		return wardenbeat.Reply{Outcome: wardenbeat.Taken, Answer: &expectations.BeatAnswer{Path: expectations.AlertPath{State: expectations.PathUnknown, Role: expectations.RolePrimary}}}
	}
	return wardenbeat.Reply{Outcome: wardenbeat.Taken}
}

func (f *fakeMailers) beats(to string) (out []expectations.Beat) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.got {
		if p.to == to {
			out = append(out, p.beat)
		}
	}
	return out
}

const beatTo = "west=127.0.0.1:19133,east=192.0.2.1:19133"

// beating is a host whose warden has a sender with fake mailers behind it.
// state is what systemd says of the whole system.
func beating(t *testing.T, rows string) (*host, *beater, *fakeMailers, *string) {
	t.Helper()
	h := newHost(t)
	h.write("ca.pem", string(testCA(t).CertPEM()), 0)
	h.start(rows, "--beat-to", beatTo, "--ca", h.path("ca.pem"))
	f := &fakeMailers{}
	return h, h.beater(f), f, h.system
}

// beater puts a sender behind the warden, as newBeater does.
func (h *host) beater(f *fakeMailers) *beater {
	state := "running"
	h.system = &state
	h.w.systemctl = func(ctx context.Context, argv []string) ([]byte, error) {
		if strings.Join(argv, " ") == "is-system-running" {
			if state != "running" {
				return []byte(state + "\n"), errors.New("exit status 1") // as systemctl does
			}
			return []byte(state + "\n"), nil
		}
		return h.systemctl(ctx, argv)
	}
	b := newBeaterWith(h.w.cfg, &wardenbeat.Sender{Own: &h.w.cfg.beatTo[0], Peers: h.w.cfg.beatTo[1:], Post: f.post,
		Now: h.w.now, Wait: func(context.Context) {}}, h.w, h.w.stale())
	h.w.beats, h.w.beater = b, b
	return b
}

func testCA(t *testing.T) *utls.CA {
	t.Helper()
	ca, err := utls.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	return ca
}

// Both mailers are told what the last finished cycle found, inside a beat's
// bounds whatever that was: 60 missing are 50 names and a count.
func TestABeatIsTheLastCycle(t *testing.T) {
	rows := unitRow("hand", "manual") + row("page", "ui", "match: cmd/zhen-ui-front\nurl: http://127.0.0.1:1/\nbehind: west/unit/hand") +
		row("unit", "gone", "match: gone.service\nboot: enabled\nmodule: zhen")
	for i := range 60 {
		rows += unitRow(fmt.Sprintf("u%02d", i), "enabled")
	}
	h, b, f, _ := beating(t, rows)
	h.units["hand.service"] = stopped
	h.write("textfile/module_zhen.prom", "unheaded_module_enabled{module=\"zhen\"} 0\n", 0)
	h.finish()
	b.beat(t.Context(), false)
	for _, to := range []string{"west", "east"} {
		got := f.beats(to)
		if len(got) != 1 {
			t.Fatalf("%s got %d beats", to, len(got))
		}
		if g := got[0]; g.Host != "west" || g.BootID != h.boot || g.Missing < 60 || len(g.Findings) != expectations.MaxBeatFindings || g.Leaving || g.Sequence != uint64(t0) {
			t.Errorf("%s was told %+v", to, g)
		}
	}
	h.tick(time.Minute)
	h.units["u00.service"] = running
	h.finish()
	b.beat(t.Context(), false)
	if g := f.beats("east")[1]; g.Rows != h.w.file.WardenHash("west") || len(h.w.file.WardenRows("west")) != g.Checked+g.Off {
		t.Errorf("the beat does not name its %d rows: %+v", len(h.w.file.WardenRows("west")), g)
	}
	if g := f.beats("east")[1]; g.Off != 1 {
		t.Errorf("a row whose module is off is not counted: %+v", g)
	}
}

// Pages that wait for a hand come before the units in a beat's list: the list
// is cut at 50, and a page nobody can open is named every day.
func TestPagesThatWaitComeFirst(t *testing.T) {
	s := snapshot{Host: "west"}
	for i := range 55 {
		s.Rows = append(s.Rows, outcome{Signal: fmt.Sprintf("west/unit/u%d", i), Kind: "unit", State: stateManual})
	}
	s.Rows = append(s.Rows, outcome{Signal: "west/page/ui", Kind: "page", State: stateManual})
	if b := s.beat(); b.Waiting != 56 || len(b.Manual) != expectations.MaxBeatFindings || b.Manual[0] != "west/page/ui" {
		t.Errorf("%d waiting, %d named, the first %s", b.Waiting, len(b.Manual), b.Manual[0])
	}
}

// A mailer that hangs holds up no cycle: Tell comes back at once, and the next
// round tells the newest cycle and not each one in between.
func TestABeatHoldsUpNoCycle(t *testing.T) {
	h, b, f, _ := beating(t, unitRow("app", "enabled"))
	f.block = make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	b.interval = time.Millisecond
	done := make(chan struct{})
	go func() { b.run(ctx); close(done) }()
	h.finish()
	waitFor(t, func() bool { return len(f.beats("west")) == 1 }) // the post hangs now
	returned := make(chan struct{})
	go func() {
		for range 5 {
			h.finish()
		}
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(10 * time.Second):
		t.Fatal("a cycle waits for a mailer that hangs")
	}
	if n := len(f.beats("west")); n != 1 {
		t.Errorf("%d beats while the first one hangs", n)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the sender does not stop while a mailer hangs")
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for range 1000 {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("it did not happen in ten seconds")
}

// A warden that has stopped looking is silent: an old cycle is not told.
func TestAnOldCycleIsNotTold(t *testing.T) {
	h, b, f, _ := beating(t, unitRow("app", "enabled"))
	b.beat(t.Context(), false) // before any cycle
	h.finish()
	h.tick(h.w.stale() + time.Second)
	b.beat(t.Context(), false)
	b.beat(t.Context(), false)
	if len(f.got) != 0 {
		t.Fatalf("an old cycle was told: %+v", f.got)
	}
	if n := strings.Count(h.logs.String(), "too old to be told"); n != 1 {
		t.Errorf("said %d times, want once", n)
	}
	h.finish()
	b.beat(t.Context(), false)
	if len(f.beats("west")) != 1 {
		t.Error("a fresh cycle is not told")
	}
}

// The goodbye goes when the host is shut down, and not when the warden alone
// is stopped or restarted.
func TestAGoodbyeOnlyAtTheHostsOwnShutdown(t *testing.T) {
	for _, state := range []string{"running", "degraded", "maintenance", "starting", "offline", "unknown", ""} {
		h, b, f, system := beating(t, unitRow("app", "enabled"))
		h.finish()
		*system = state
		b.goodbye()
		if len(f.got) != 0 {
			t.Errorf("a stop of the warden while the system is %q sent %+v", state, f.got)
		}
	}
	h, b, f, system := beating(t, unitRow("app", "enabled"))
	h.finish()
	h.tick(h.w.stale() + time.Hour) // however old: it is about the host going
	*system = "stopping"
	b.goodbye()
	for _, to := range []string{"west", "east"} {
		if got := f.beats(to); len(got) != 1 || !got[0].Leaving {
			t.Errorf("%s was told %+v", to, got)
		}
	}
	if !strings.Contains(h.logs.String(), `"taken_by":["west","east"]`) {
		t.Errorf("the journal does not say who took the goodbye:\n%s", h.logs.String())
	}
}

// The whole of it, through run(): the first cycle is told, a stop of the
// process alone says nothing more, a stop with the system stopping says
// goodbye before the process ends, and every beat of a stopping system
// carries it.
func TestRunBeatsAndSaysGoodbye(t *testing.T) {
	for _, tc := range []struct {
		state string
		beats int
	}{{"running", 1}, {"stopping", 2}} {
		h, _, f, system := beating(t, unitRow("app", "enabled"))
		ctx, cancel := context.WithCancel(t.Context())
		code := make(chan int, 1)
		go func() { code <- h.w.run(ctx, io.Discard) }()
		waitFor(t, func() bool { return len(f.beats("east")) == 1 })
		h.w.beater.mu.Lock()
		*system = tc.state
		h.w.beater.mu.Unlock()
		cancel()
		if c := <-code; c != 0 {
			t.Fatalf("exit %d", c)
		}
		got := f.beats("east")
		if len(got) != tc.beats || got[len(got)-1].Leaving != (tc.state == "stopping") {
			t.Errorf("system %s: %d beats, the last %+v", tc.state, len(got), got[len(got)-1])
		}
	}
	h, b, f, system := beating(t, unitRow("app", "enabled"))
	h.finish()
	*system = "stopping"
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { b.run(ctx); close(done) }()
	waitFor(t, func() bool { return len(f.beats("east")) == 1 })
	cancel()
	<-done
	if !f.beats("east")[0].Leaving {
		t.Error("a beat in its turn, sent while the system is stopping, does not say so")
	}
}

// The sequence, the role and the day survive a restart; a file that is none
// is no memory and stops nothing.
func TestTheBeatsRecordSurvivesARestart(t *testing.T) {
	h, b, f, _ := beating(t, unitRow("app", "enabled"))
	h.finish()
	b.beat(t.Context(), false)
	st, err := os.Stat(h.path("state/" + beatStateName))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("beat.json: %v %v", st, err)
	}
	seq := b.sender.Mem.Seq
	h.now = h.now.Add(-time.Hour) // and a clock that was set back
	again := h.beater(f)
	if again.sender.Mem.Seq != seq || again.sender.Mem.Role != expectations.RolePrimary {
		t.Errorf("after a restart: %+v", again.sender.Mem)
	}
	h.finish()
	again.beat(t.Context(), false)
	if got := f.beats("east"); got[1].Sequence != seq+1 {
		t.Errorf("the sequence went from %d to %d", seq, got[1].Sequence)
	}
	for _, bad := range []string{"", "{", `{"schema":"x","seq":1}`, `{"schema":"` + beatStateSchema + `","seq":18446744073709551615}`,
		`{"schema":"` + beatStateSchema + `","seq":1,"role":"king"}`, `{"schema":"` + beatStateSchema + `","seq":1,"more":1}`} {
		h.write("state/"+beatStateName, bad, 0)
		if m := h.beater(f).sender.Mem; m != (wardenbeat.Memory{}) {
			t.Errorf("%q was taken: %+v", bad, m)
		}
	}
	// A record that cannot be written stops no beat.
	h.w.cfg.stateDir = h.path("state/gone")
	last := h.beater(f)
	h.tick(time.Hour)
	_ = h.w.finish(h.w.cycle(t.Context()))
	before := len(f.beats("east"))
	last.beat(t.Context(), false)
	if len(f.beats("east")) != before+1 {
		t.Error("a full disk silenced the warden")
	}
}

// A mailer that does not take the beat is one line in the journal, and one
// when it does again; a peer's silence is never said to be the peer's death.
func TestAFailedBeatIsSaidOnce(t *testing.T) {
	h, b, f, _ := beating(t, unitRow("app", "enabled"))
	h.finish()
	f.reply = func(string) wardenbeat.Reply {
		return wardenbeat.Reply{Outcome: wardenbeat.Silent, Why: "no reply in time"}
	}
	for range 3 {
		b.beat(t.Context(), false)
	}
	f.reply = nil
	b.beat(t.Context(), false)
	b.beat(t.Context(), false)
	logs := h.logs.String()
	if n := strings.Count(logs, "the beat was not taken"); n != 2 {
		t.Errorf("%d lines for two mailers that failed three times:\n%s", n, logs)
	}
	if n := strings.Count(logs, "beats are taken again"); n != 2 {
		t.Errorf("%d lines for two mailers that are back", n)
	}
	west := f.beats("west")
	if p := west[len(west)-1].Path; p.State != expectations.PathUnknown || p.Role != expectations.RolePrimary {
		t.Errorf("the last beat says %+v of the own mailer", p)
	}
}

// Settings that would send a finding nowhere, or to the wrong place, are
// refused; no --beat-to is no sender and no key asked for.
func TestBeatSettings(t *testing.T) {
	h := newHost(t)
	h.write("ca.pem", string(testCA(t).CertPEM()), 0)
	ca := h.path("ca.pem")
	for _, bad := range [][]string{
		{"--beat-to", "127.0.0.1:19133"}, {"--beat-to", "west=127.0.0.1"}, {"--beat-to", "west=mailer:19133"}, {"--beat-to", "west=0.0.0.0:19133"},
		{"--beat-to", "west=127.0.0.1:19133,west=127.0.0.1:19134"}, {"--beat-to", "west=127.0.0.1:0"}, {"--beat-to", "We st=127.0.0.1:19133"},
		{"--beat-to", "west=192.0.2.7:19133"},                      // this host's mailer at an address that is not this host's
		{"--beat-to", "west=127.0.0.1:19133,east=127.0.0.1:19133"}, // the other host's at one that is
		{"--beat-to", beatTo, "--ca", ""},                          // never in the clear
		{"--beat-to", beatTo, "--beat-interval", "20s"},            // a round could outlast it
		{"--beat-to", beatTo, "--beat-timeout", "1m"},
		{"--beat-to", beatTo, "--beat-identity", "warden.west"},
		{"--beat-to", beatTo, "--beat-key", "warden.key"}, {"--receipts", "receipts.jsonl"},
		{"--beat-interval", "0s"}, {"--beat-timeout", "-1s"}, {"--beat-again", "0"},
	} {
		var errout strings.Builder
		if _, code, exit := parseRun(h.args(append([]string{"--ca", ca}, bad...)...), io.Discard, &errout); !exit || code != 2 {
			t.Errorf("warden run %v: exit %v code %d", bad, exit, code)
		}
	}
	cfg := h.config("--beat-to", beatTo, "--ca", ca)
	if cfg.beatInterval != 2*time.Minute || cfg.beatTimeout != 5*time.Second || cfg.beatAgain != 5*time.Second || cfg.beatIdentity != "warden-west" || cfg.beatKey != "/etc/unheaded/keys/warden-west.key" {
		t.Errorf("the defaults: %+v", cfg)
	}
	h.start(unitRow("app", "enabled"))
	if b, err := newBeater(h.w.cfg, h.w, time.Minute); b != nil || err != nil {
		t.Errorf("a sender with no --beat-to: %v %v", b, err)
	}
	// With one, a key that is not there is no start.
	if _, err := newWarden(h.config("--beat-to", beatTo, "--ca", ca, "--beat-key", h.path("no.key")), h.w.log); err == nil || !strings.Contains(err.Error(), "--beat-key") {
		t.Errorf("started without its key: %v", err)
	}
}

// The newest day of the own mailer's receipts, whatever else lies there.
func TestTheNewestReceipt(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "receipts.jsonl")
	newestReceipt := func(file string, wait time.Duration) string {
		w := &warden{cfg: config{receipts: file, readTimeout: wait}, readText: readCapped, now: func() time.Time { return time.Date(2026, 12, 26, 18, 0, 0, 0, time.UTC) }}
		return w.newestReceipt()
	}
	if d := newestReceipt(file, time.Second); d != "" {
		t.Errorf("no file: %q", d)
	}
	raw, err := expectations.EncodeReceipts([]expectations.Receipt{{Day: "2026-12-25", At: 1, MessageID: "0123456789abcdef"}, {Day: "2026-12-26", At: 2, MessageID: "0123456789abcdef"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, append(raw, "{\"day\":\"2027-01-01\",\"at\":3"...), 0o600); err != nil {
		t.Fatal(err)
	}
	if d := newestReceipt(file, time.Second); d != "2026-12-26" {
		t.Errorf("the newest day is %q", d)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink("receipts.jsonl", link); err != nil {
		t.Fatal(err)
	}
	if d := newestReceipt(link, time.Second); d != "" {
		t.Errorf("a link is followed: %q", d)
	}
}

// Over the wire: a real key, a real CA, TLS, the service chain of the mailer.
func TestABeatOverTheWire(t *testing.T) {
	h := newHost(t)
	ca := testCA(t)
	h.write("ca.pem", string(ca.CertPEM()), 0)
	f := authtest.New(t, wardenbeat.Audience("west"), "warden-west")
	sc, err := ca.IssueCert(utls.CertRequest{ServiceName: "alert-mailer", TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	tlsCfg, err := utls.NewServerTLSConfig(utls.ServerConfig{CertPEM: sc.CertPEM, KeyPEM: sc.KeyPEM})
	if err != nil {
		t.Fatal(err)
	}
	chain, err := auth.NewServiceChain(f.Config(wardenbeat.Audience("west"), "warden-west"), auth.ServiceRoutes{})
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan expectations.Beat, 4)
	srv := &http.Server{TLSConfig: utls.ApplyStrict(tlsCfg), ReadHeaderTimeout: 5 * time.Second, Handler: chain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := expectations.DecodeBeat(r.Body)
		if err != nil || r.URL.Path != "/v1/beat/west" {
			http.Error(w, "", http.StatusBadRequest)
			return
		}
		got <- b
		w.WriteHeader(http.StatusNoContent)
	}))}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = utls.Serve(srv, ln) }()
	defer func() { _ = srv.Close() }()
	h.start(unitRow("app", "enabled"))
	w, err := newWarden(h.config("--beat-to", "west="+ln.Addr().String(), "--ca", h.path("ca.pem"), "--beat-key", filepath.Join(f.Keys, "warden-west.key")), h.w.log)
	if err != nil {
		t.Fatal(err)
	}
	w.systemctl = h.systemctl
	w.beater.stopping = func(context.Context) bool { return false }
	if err := w.finish(w.cycle(t.Context())); err != nil {
		t.Fatal(err)
	}
	w.beater.beat(t.Context(), false)
	select {
	case b := <-got:
		if b.Host != "west" || b.Checked == 0 {
			t.Errorf("%+v", b)
		}
	default:
		t.Fatalf("no beat arrived:\n%s", h.logs.String())
	}
}

// The unit's stop time is longer than a goodbye with every mailer hanging and
// the health listener's own end, for the beats' drop-ins too.
func TestTheUnitWaitsForAGoodbye(t *testing.T) {
	raw, err := os.ReadFile("../../deploy/systemd/unheaded-warden.service")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^TimeoutStopSec=(\S+)$`).FindSubmatch(raw)
	if m == nil {
		t.Fatal("the unit has no TimeoutStopSec")
	}
	stop, err := time.ParseDuration(string(m[1]))
	if err != nil {
		t.Fatal(err)
	}
	h := newHost(t)
	h.write("ca.pem", string(testCA(t).CertPEM()), 0)
	if need := h.config("--beat-to", beatTo, "--ca", h.path("ca.pem")).goodbyeBudget() + 5*time.Second; stop <= need {
		t.Errorf("TimeoutStopSec=%s, and a stop may take %s", stop, need)
	}
	after := regexp.MustCompile(`(?m)^After=(.*)$`).FindSubmatch(raw)
	for _, u := range []string{"network-online.target", "unheaded-alert-mailer.service", "dbus.service"} {
		if after == nil || !strings.Contains(string(after[1]), u) {
			t.Errorf("the unit is not ordered after %s: it would be gone before the goodbye", u)
		}
	}
}

// What systemctl prints counts beside an exit code that is not 0: that is how
// it says "stopping".
func TestTheSystemsStateIsReadBesideItsExitCode(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "systemctl")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\necho stopping\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	out, err := realSystemctl(fake, 5*time.Second)(t.Context(), runningArgv)
	if err == nil || strings.TrimSpace(string(out)) != "stopping" {
		t.Errorf("%q %v", out, err)
	}
	raw, _ := json.Marshal(runningArgv)
	if string(raw) != `["is-system-running"]` {
		t.Errorf("the argv is %s", raw)
	}
}

// The goodbye waits for the round in flight: two at once would share the
// sequence and what is known of the own mailer.
func TestTheGoodbyeWaitsForTheRoundInFlight(t *testing.T) {
	h, b, f, system := beating(t, unitRow("app", "enabled"))
	*system = "stopping"
	var mu sync.Mutex
	flying, most := 0, 0
	b.sender.Post = func(ctx context.Context, to wardenbeat.Target, body []byte) wardenbeat.Reply {
		mu.Lock()
		flying++
		most = max(most, flying)
		mu.Unlock()
		defer func() { mu.Lock(); flying--; mu.Unlock() }()
		if len(f.beats("west")) == 0 {
			f.post(ctx, to, body)
			<-ctx.Done()                       // cut by the stop ...
			time.Sleep(300 * time.Millisecond) // ... and slow to come back
			return wardenbeat.Reply{Outcome: wardenbeat.Canceled}
		}
		return f.post(ctx, to, body)
	}
	ctx, cancel := context.WithCancel(t.Context())
	code := make(chan int, 1)
	go func() { code <- h.w.run(ctx, io.Discard) }()
	waitFor(t, func() bool { return len(f.beats("west")) == 1 })
	cancel()
	<-code
	mu.Lock()
	defer mu.Unlock()
	if most != 1 || len(f.beats("east")) != 1 {
		t.Errorf("%d posts at once, east has %d beats", most, len(f.beats("east")))
	}
}

// B4 of the review: the mailer's group is for its receipts. What else it opens
// is out of the warden's sight.
func TestTheMailersGroupOpensTheReceiptsAlone(t *testing.T) {
	for _, host := range []string{"west", "east"} {
		raw, err := os.ReadFile("../../deploy/systemd/unheaded-warden.service.d/" + host + "-beats.conf")
		if err != nil {
			t.Fatal(err)
		}
		if !regexp.MustCompile(`(?m)^SupplementaryGroups=unheaded-alert-mailer$`).Match(raw) {
			t.Fatalf("%s: no group", host)
		}
		hidden := ""
		for _, m := range regexp.MustCompile(`(?m)^InaccessiblePaths=(.*)$`).FindAllSubmatch(raw, -1) {
			hidden += " " + string(m[1]) + " "
		}
		// Every file the mailer's units and its README give the group.
		for _, p := range []string{"/etc/unheaded/tls/alert-mailer", "/etc/unheaded/alert-mailer.env", "/etc/unheaded/alert-mailer"} {
			if !strings.Contains(hidden, " -"+p+" ") {
				t.Errorf("%s-beats.conf leaves %s readable by the warden", host, p)
			}
		}
	}
}
