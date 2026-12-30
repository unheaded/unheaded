// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"unheaded/pkg/auth/authtest"
	"unheaded/pkg/expectations"
	"unheaded/pkg/metrics"
	pqtls "unheaded/pkg/tls"
)

// Beats (S-MONITOR-MONITORS Step 120), with a clock the test owns.

const (
	beatBootA = "0f3c9f0e-7b1a-4c56-9d1e-2a4b6c8d0e1f"
	beatBootB = "1a2b3c4d-0000-4c56-9d1e-2a4b6c8d0e1f"
)

// beatRig is a mailer on west that takes beats from west and east, on a real
// TLS listener, with the keys of the two wardens and of a service that is
// trusted and has no business here.
type beatRig struct {
	t      *testing.T
	h      *hostEnv
	f      *authtest.Fixture
	c      *clock
	cfg    *runConfig
	beats  *Beats
	m      *Mailer
	mail   *fakeSender
	url    string
	client *http.Client
	reg    *metrics.Registry
}

func newBeatRig(t *testing.T) *beatRig {
	t.Helper()
	r := &beatRig{t: t, h: newHostEnv(t), c: &clock{time.Date(2026, 12, 25, 10, 0, 0, 0, chicago)}, mail: &fakeSender{}, reg: metrics.NewRegistry()}
	var ca *pqtls.CA
	r.f, ca = r.h.beats(t, "west", "primary", "")
	cfg, code, _, errOut := r.h.load(t)
	if cfg == nil {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	r.cfg = cfg
	var err error
	if r.m, err = NewMailer(cfg.settings, r.mail, cfg.stateDir, r.c.now); err != nil {
		t.Fatal(err)
	}
	r.m.role = cfg.role
	r.beats = newBeats(cfg.beat, cfg.settings.beatWindows(), cfg.stateDir, r.c.now)
	r.m.beats = r.beats
	for _, c := range r.beats.collectors() {
		r.reg.MustRegister(c)
	}
	h, err := r.beats.handler(r.m.beatAnswer)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := r.beats.server(h)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = pqtls.Serve(srv, newLimitListener(ln, cfg.beat.maxConns, cfg.beat.maxPerSrc, nil)) }()
	t.Cleanup(func() { _ = srv.Close() })
	r.url = "https://" + ln.Addr().String()
	r.client = &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		TLSClientConfig:   pqtls.ApplyStrict(&tls.Config{RootCAs: ca.CertPool(), Certificates: []tls.Certificate{wardenCert(t, ca)}, MinVersion: tls.VersionTLS13}),
		DisableKeepAlives: true,
	}}
	return r
}

// beatOf is a beat of host in good order.
func beatOf(host, boot string, seq uint64) expectations.Beat {
	return expectations.Beat{Host: host, BootID: boot, Sequence: seq, Checked: 212, Path: expectations.AlertPath{State: expectations.PathUnknown}}
}

func encode(t *testing.T, b expectations.Beat) []byte {
	t.Helper()
	raw, err := b.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// post sends one request to the beats' listener.
func (r *beatRig) post(path, authz string, body []byte) (int, []byte) {
	r.t.Helper()
	req, err := http.NewRequest(http.MethodPost, r.url+path, bytes.NewReader(body))
	if err != nil {
		r.t.Fatal(err)
	}
	if authz != "" {
		req.Header.Set("Authorization", authz)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.client.Do(req)
	if err != nil {
		r.t.Fatalf("POST %s: %v", path, err)
	}
	defer resp.Body.Close()
	got, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return resp.StatusCode, got
}

// token is a service token of caller for this mailer.
func (r *beatRig) token(caller string) string { return r.f.Bearer(caller, beatAudience("west")) }

// send is one beat of host from its own warden, a minute after the last.
func (r *beatRig) send(b expectations.Beat) (int, []byte) {
	r.t.Helper()
	r.c.t = r.c.t.Add(time.Minute)
	return r.post("/v1/beat/"+b.Host, r.token("warden-"+b.Host), encode(r.t, b))
}

func (r *beatRig) refused(reason string) float64 {
	return r.beats.refused.WithLabels(metrics.Labels{"reason": reason}).Value()
}

// series is the value of one series on /metrics.
func (r *beatRig) series(name string) float64 {
	r.t.Helper()
	for _, l := range strings.Split(r.metrics(), "\n") {
		if v, ok := strings.CutPrefix(l, name+" "); ok {
			f, err := strconv.ParseFloat(v, 64)
			if err != nil {
				r.t.Fatal(err)
			}
			return f
		}
	}
	r.t.Fatalf("/metrics has no %s", name)
	return 0
}

func (r *beatRig) metrics() string {
	var buf strings.Builder
	if err := r.reg.Gather(&buf); err != nil {
		r.t.Fatal(err)
	}
	return buf.String()
}

// 1. A beat is taken only with a service token whose subject is the warden
// of the host in the path, minted for this mailer, for a host BEAT_HOSTS
// names, with a body that names the same host. Anything else is 401 or 403
// and counted.
func TestBeatIsTakenOnlyFromItsOwnWarden(t *testing.T) {
	r := newBeatRig(t)
	good := encode(t, beatOf("west", beatBootA, 1))
	for _, tc := range []struct {
		name   string
		path   string
		authz  string
		body   []byte
		status int
		reason string
	}{
		{"no token", "/v1/beat/west", "", good, 401, refAuth},
		{"the webhook token", "/v1/beat/west", "Bearer " + strings.Repeat("k", 64), good, 401, refAuth},
		{"a token for the bare service name", "/v1/beat/west", r.f.Bearer("warden-west", "alert-mailer"), good, 403, refCaller},
		{"a token for the other host's mailer", "/v1/beat/west", r.f.Bearer("warden-west", beatAudience("east")), good, 403, refCaller},
		{"a token signed by a key nobody trusts", "/v1/beat/west", r.f.StrangerBearer("warden-west", beatAudience("west")), good, 401, refAuth},
		{"a trusted service that is no warden", "/v1/beat/west", r.token("kanban-app"), good, 403, refCaller},
		{"the other host's warden", "/v1/beat/west", r.token("warden-east"), good, 403, refSender},
		{"a host nobody expects", "/v1/beat/north", r.token("warden-west"), encode(t, beatOf("north", beatBootA, 1)), 403, refHost},
		{"a body for another host than the path", "/v1/beat/west", r.token("warden-west"), encode(t, beatOf("east", beatBootA, 1)), 403, refHost},
	} {
		before := r.refused(tc.reason)
		status, _ := r.post(tc.path, tc.authz, tc.body)
		if status != tc.status {
			t.Errorf("%s: %d, want %d", tc.name, status, tc.status)
		}
		if got := r.refused(tc.reason) - before; got != 1 {
			t.Errorf("%s: counted %v under %q, want 1", tc.name, got, tc.reason)
		}
	}
	if v := r.beats.of("west", r.c.now()); !v.LastSeen.IsZero() {
		t.Fatal("a refused beat moved west's last-seen time")
	}
	// The one that holds.
	if status, _ := r.post("/v1/beat/west", r.token("warden-west"), good); status != http.StatusOK {
		t.Fatalf("west's own warden: %d", status)
	}
	if status, _ := r.post("/v1/beat/east", r.token("warden-east"), encode(t, beatOf("east", beatBootA, 1))); status != http.StatusNoContent {
		t.Fatalf("east's own warden: %d", status)
	}
	if got := r.beats.accepted.WithLabels(metrics.Labels{"host": "west"}).Value(); got != 1 {
		t.Errorf("accepted for west = %v", got)
	}
	var total float64
	for _, reason := range beatRefusals {
		total += r.refused(reason)
	}
	if total != 9 {
		t.Errorf("%v refusals counted in all, want 9: one each", total)
	}
}

// The beats' listener serves the beat and nothing else: no webhook, no
// status, no metrics, with a token or without; and never over plain HTTP or
// to a client that offers no post-quantum key exchange.
func TestTheBeatListenerServesNothingElse(t *testing.T) {
	r := newBeatRig(t)
	for _, path := range []string{"/v1/alerts/page", "/v1/alerts/ticket", "/v1/alerts/pipeline", "/v1/status", "/v1/outbox", "/heartbeat/east", "/v1/beat", "/v1/beat/west/more"} {
		if status, _ := r.post(path, r.token("warden-west"), []byte(`{"version":"4","alerts":[]}`)); status != http.StatusNotFound && status != http.StatusMethodNotAllowed {
			t.Errorf("POST %s with a warden's token: %d, want 404", path, status)
		}
		if status, _ := r.post(path, "", nil); status/100 == 2 {
			t.Errorf("POST %s with no token: %d", path, status)
		}
	}
	for _, path := range []string{"/v1/beat/west", "/metrics", "/v1/status"} {
		req, _ := http.NewRequest(http.MethodGet, r.url+path, nil)
		req.Header.Set("Authorization", r.token("warden-west"))
		resp, err := r.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode/100 == 2 {
			t.Errorf("GET %s: %d", path, resp.StatusCode)
		}
	}
	if len(r.m.Status(false).Day) == 0 || r.m.Gauges().OpenTickets != 0 || !r.m.PipelineLast().IsZero() {
		t.Error("something reached the mailer through the beats' listener")
	}
	// Plain HTTP gets no answer a client can read as one.
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Post(strings.Replace(r.url, "https://", "http://", 1)+"/v1/beat/west", "application/json", bytes.NewReader(encode(t, beatOf("west", beatBootA, 1))))
	if err == nil {
		_ = resp.Body.Close()
		if resp.StatusCode/100 == 2 {
			t.Errorf("a beat over plain HTTP: %d", resp.StatusCode)
		}
	}
	// A client with classical key exchange only is not served.
	classical := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{
		RootCAs: r.client.Transport.(*http.Transport).TLSClientConfig.RootCAs, MinVersion: tls.VersionTLS13, CurvePreferences: []tls.CurveID{tls.X25519, tls.CurveP256}}}}
	if resp, err := classical.Post(r.url+"/v1/beat/west", "application/json", nil); err == nil {
		_ = resp.Body.Close()
		t.Error("a client with no post-quantum key exchange was served")
	}
	if v := r.beats.of("west", r.c.now()); !v.LastSeen.IsZero() {
		t.Error("one of these moved west's last-seen time")
	}
}

// 2. The body is expectations.Beat, at most 16 KiB, strict fields; boot id
// and sequence must move forward; last seen is the mailer's own clock.
func TestBeatBodyIsHeldToItsBounds(t *testing.T) {
	r := newBeatRig(t)
	tok := func() string { return r.token("warden-west") }
	step := func() { r.c.t = r.c.t.Add(time.Minute) }

	// Over the bound, and not read whole.
	big := append(encode(t, beatOf("west", beatBootA, 1)), bytes.Repeat([]byte(" "), 1<<20)...)
	// The server answers and closes without reading the megabyte, so the
	// client may see its own write fail before it sees the 413: either way
	// the beat is not taken, and it is counted.
	req, _ := http.NewRequest(http.MethodPost, r.url+"/v1/beat/west", bytes.NewReader(big))
	req.Header.Set("Authorization", tok())
	if resp, err := r.client.Do(req); err == nil {
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Errorf("a megabyte: %d, want 413", resp.StatusCode)
		}
	}
	for deadline := time.Now().Add(20 * time.Second); r.refused(refSize) != 1; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("a megabyte was counted %v times under size, want once", r.refused(refSize))
		}
	}
	counted := &countingReader{r: bytes.NewReader(big)}
	if status, reason := r.beats.take("west", counted); status != http.StatusRequestEntityTooLarge || reason != refSize || counted.n > expectations.MaxBeatBytes+1 {
		t.Errorf("take read %d bytes of a megabyte (%d, %s); at most %d may be read", counted.n, status, reason, expectations.MaxBeatBytes+1)
	}
	// Not in the form Encode writes.
	good := string(encode(t, beatOf("west", beatBootA, 1)))
	for name, body := range map[string]string{
		"an unknown field": strings.Replace(good, `{"host"`, `{"note":"x","host"`, 1),
		"not JSON":         "west is fine",
		"nothing":          "",
		"two objects":      good + good,
		"a count left out": strings.Replace(good, `"missing":0,`, "", 1),
		"nothing checked":  strings.Replace(good, `"checked":212`, `"checked":0`, 1),
	} {
		before := r.refused(refMalformed)
		if status, _ := r.post("/v1/beat/west", tok(), []byte(body)); status != http.StatusBadRequest || r.refused(refMalformed)-before != 1 {
			t.Errorf("%s: %d, %v counted", name, status, r.refused(refMalformed)-before)
		}
	}
	// Another host's signal in west's beat.
	foreign := beatOf("west", beatBootA, 1)
	foreign.Missing, foreign.Findings = 1, []expectations.BeatFinding{{Signal: "east/unit/unheaded-warden", Since: r.c.t.Unix() - 600}}
	if status, _ := r.post("/v1/beat/west", tok(), encode(t, foreign)); status != http.StatusBadRequest || r.refused(refForeign) != 1 {
		t.Errorf("a signal of east in west's beat: %d, %v counted", status, r.refused(refForeign))
	}
	waiting := beatOf("west", beatBootA, 1)
	waiting.Waiting, waiting.Manual = 1, []string{"east/unit/unheaded-hop"}
	if status, _ := r.post("/v1/beat/west", tok(), encode(t, waiting)); status != http.StatusBadRequest || r.refused(refForeign) != 2 {
		t.Errorf("a waiting row of east in west's beat: %d", status)
	}
	// From the future, by more than the skew allowed.
	for name, change := range map[string]func(*expectations.Beat){
		"a finding since an hour from now": func(b *expectations.Beat) {
			b.Missing, b.Findings = 1, []expectations.BeatFinding{{Signal: "west/unit/unheaded-tyrin", Since: r.c.t.Add(time.Hour).Unix()}}
		},
		"a receipt an hour from now": func(b *expectations.Beat) {
			b.Path = expectations.AlertPath{State: expectations.PathOK, LastReceipt: r.c.t.Add(time.Hour).Unix()}
		},
		"a digest of the day after tomorrow": func(b *expectations.Beat) { b.DigestDay = r.c.t.Add(72 * time.Hour).Format(time.DateOnly) },
	} {
		b := beatOf("west", beatBootA, 1)
		change(&b)
		before := r.refused(refFuture)
		if status, _ := r.post("/v1/beat/west", tok(), encode(t, b)); status != http.StatusBadRequest || r.refused(refFuture)-before != 1 {
			t.Errorf("%s: %d, %v counted", name, status, r.refused(refFuture)-before)
		}
	}
	if v := r.beats.of("west", r.c.now()); !v.LastSeen.IsZero() {
		t.Fatal("a refused beat moved west's last-seen time")
	}

	// Taken: last seen is this mailer's clock, whatever times the beat holds.
	old := beatOf("west", beatBootA, 5)
	old.Missing, old.Findings = 1, []expectations.BeatFinding{{Signal: "west/unit/unheaded-tyrin", Since: 1700000000}}
	old.Path = expectations.AlertPath{State: expectations.PathOK, LastReceipt: r.c.t.Add(3 * time.Minute).Unix()} // inside the skew
	step()
	if status, _ := r.post("/v1/beat/west", tok(), encode(t, old)); status != http.StatusOK {
		t.Fatalf("a beat that holds: %d", status)
	}
	if v := r.beats.of("west", r.c.now()); !v.LastSeen.Equal(r.c.t) {
		t.Errorf("last seen %v, want the mailer's clock %v", v.LastSeen, r.c.t)
	}
	// A replay: the same beat, an earlier sequence, the same sequence.
	for name, seq := range map[string]uint64{"the same beat again": 5, "an earlier sequence": 4} {
		step()
		before := r.refused(refReplay)
		if status, _ := r.post("/v1/beat/west", tok(), encode(t, beatOf("west", beatBootA, seq))); status != http.StatusConflict || r.refused(refReplay)-before != 1 {
			t.Errorf("%s: %d, %v counted", name, status, r.refused(refReplay)-before)
		}
	}
	seen := r.beats.of("west", r.c.now()).LastSeen
	// Forward in the same boot; a new boot from 1; then the old boot is a replay
	// whatever its sequence.
	step()
	if status, _ := r.post("/v1/beat/west", tok(), encode(t, beatOf("west", beatBootA, 6))); status != http.StatusOK {
		t.Errorf("the next sequence: %d", status)
	}
	step()
	if status, _ := r.post("/v1/beat/west", tok(), encode(t, beatOf("west", beatBootB, 1))); status != http.StatusOK {
		t.Errorf("a new boot: %d", status)
	}
	step()
	before := r.refused(refReplay)
	if status, _ := r.post("/v1/beat/west", tok(), encode(t, beatOf("west", beatBootA, 9999))); status != http.StatusConflict || r.refused(refReplay)-before != 1 {
		t.Errorf("a beat of the boot before: %d", status)
	}
	if !r.beats.of("west", r.c.now()).LastSeen.After(seen) {
		t.Error("the beats that hold did not move the last-seen time")
	}
	// The day the sender's mailer last dealt with never goes back: a later
	// beat that carries an earlier day, or none, takes nothing away.
	day := func(d string, seq uint64) {
		t.Helper()
		b := beatOf("west", beatBootB, seq)
		b.DigestDay = d
		step()
		if status, _ := r.post("/v1/beat/west", tok(), encode(t, b)); status != http.StatusOK {
			t.Fatalf("a beat with digest day %q: %d", d, status)
		}
	}
	day("2026-12-25", 10)
	day("2026-12-24", 11)
	day("", 12)
	if v := r.beats.of("west", r.c.now()); v.DigestDay != "2026-12-25" {
		t.Errorf("the digest day went back to %q", v.DigestDay)
	}
	// Sooner than BEAT_MIN_INTERVAL after the last one taken.
	step()
	if status, _ := r.post("/v1/beat/west", tok(), encode(t, beatOf("west", beatBootB, 20))); status != http.StatusOK {
		t.Fatalf("the next beat: %d", status)
	}
	r.c.t = r.c.t.Add(2 * time.Second)
	if status, _ := r.post("/v1/beat/west", tok(), encode(t, beatOf("west", beatBootB, 21))); status != http.StatusTooManyRequests || r.refused(refRate) != 1 {
		t.Errorf("two seconds after the last: %d, %v counted", status, r.refused(refRate))
	}
	// A clock that was set back does not shut the host out for the step.
	r.c.t = r.c.t.Add(-time.Hour)
	if status, _ := r.post("/v1/beat/west", tok(), encode(t, beatOf("west", beatBootB, 21))); status != http.StatusOK {
		t.Errorf("after the clock went back an hour: %d", status)
	}
}

// lockedBuffer is a log sink the handlers and the test may write at once.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

// What was remembered survives a restart: a replay is still one, and the
// last beat is still the last. A record that cannot be read is put aside,
// said, and costs nothing but the memory.
func TestBeatsAreRememberedAcrossARestart(t *testing.T) {
	r := newBeatRig(t)
	if status, _ := r.send(beatOf("west", beatBootA, 7)); status != http.StatusOK {
		t.Fatal(status)
	}
	seen := r.c.t
	file := filepath.Join(r.cfg.stateDir, "beats.json")
	if st, err := os.Stat(file); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("beats.json: %v, mode %v; want 0600", err, st.Mode().Perm())
	}
	r.c.t = r.c.t.Add(3 * time.Minute)
	again := newBeats(r.cfg.beat, r.cfg.settings.beatWindows(), r.cfg.stateDir, r.c.now)
	if status, reason := again.take("west", bytes.NewReader(encode(t, beatOf("west", beatBootA, 7)))); status != http.StatusConflict || reason != refReplay {
		t.Errorf("the same beat after a restart: %d %s, want a replay", status, reason)
	}
	v := again.of("west", r.c.now())
	if !v.LastSeen.Equal(seen) {
		t.Errorf("last seen after a restart %v, want %v", v.LastSeen, seen)
	}
	// Heard before this start and not since: not known to be in order.
	if v.State != beatUnknown {
		t.Errorf("state after a restart with no beat yet: %s, want unknown", v.State)
	}
	if b, at, ok := again.newest("west"); !ok || b.Sequence != 7 || !at.Equal(seen) {
		t.Errorf("the newest beat was not kept: %+v %v %t", b, at, ok)
	}

	// A mailer that was down for longer than the window could hear nothing
	// meanwhile: after its start the host is not known, and not silent
	// until a whole window has passed with no beat.
	r.c.t = r.c.t.Add(45 * time.Minute)
	late := newBeats(r.cfg.beat, r.cfg.settings.beatWindows(), r.cfg.stateDir, r.c.now)
	if v := late.of("west", r.c.now()); v.State != beatUnknown {
		t.Errorf("at a start 48 minutes after the last beat: %s, want unknown", v.State)
	}
	r.c.t = r.c.t.Add(9 * time.Minute)
	if v := late.of("west", r.c.now()); v.State != beatUnknown {
		t.Errorf("nine minutes after that start: %s, want unknown", v.State)
	}
	r.c.t = r.c.t.Add(2 * time.Minute)
	if v := late.of("west", r.c.now()); v.State != beatSilent || !v.SilentSince.Equal(r.c.t.Add(-11*time.Minute)) {
		t.Errorf("eleven minutes after that start: %s since %v, want silent since the start", v.State, v.SilentSince)
	}

	// Damaged: put aside, said, and the mailer runs.
	for name, body := range map[string]string{
		"torn":           `{"schema":"unheaded.alert-mailer.beats/v1","hosts":{"west":{"last_seen":"2026-`,
		"another schema": `{"schema":"something/v9","hosts":{}}`,
		"an unknown key": `{"schema":"unheaded.alert-mailer.beats/v1","hosts":{},"more":1}`,
	} {
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(file + ".refused")
		b := newBeats(r.cfg.beat, r.cfg.settings.beatWindows(), r.cfg.stateDir, r.c.now)
		if _, err := os.Stat(file + ".refused"); err != nil || !b.fileRefused {
			t.Errorf("%s: not put aside (%v, refused %t)", name, err, b.fileRefused)
		}
		if status, _ := b.take("west", bytes.NewReader(encode(t, beatOf("west", beatBootA, 8)))); status != http.StatusNoContent {
			t.Errorf("%s: the next beat was not taken: %d", name, status)
		}
	}
	// A record from a host no longer watched, a path state and a role nobody
	// has: dropped, never believed.
	stale := `{"schema":"unheaded.alert-mailer.beats/v1","hosts":{"north":{"last_seen":"2026-12-25T10:00:00Z","path_since":"0001-01-01T00:00:00Z"},` +
		`"west":{"last_seen":"2026-12-25T10:00:00Z","path_since":"0001-01-01T00:00:00Z","path":"fine","role":"chief","digest_day":"soon"}}}`
	if err := os.WriteFile(file, []byte(stale), 0o600); err != nil {
		t.Fatal(err)
	}
	b := newBeats(r.cfg.beat, r.cfg.settings.beatWindows(), r.cfg.stateDir, r.c.now)
	if _, kept := b.hosts["north"]; kept || b.hosts["west"].Path != "" || b.hosts["west"].Role != "" || b.hosts["west"].DigestDay != "" {
		t.Errorf("stale or malformed fields were kept: %+v", b.hosts["west"])
	}
}

// The mailer answers its own host's warden with its role, its road to a
// mail and the last day it dealt with; the other host's warden gets nothing.
func TestTheMailerAnswersItsOwnWarden(t *testing.T) {
	r := newBeatRig(t)
	status, body := r.send(beatOf("west", beatBootA, 1))
	if status != http.StatusOK {
		t.Fatal(status)
	}
	a, err := expectations.DecodeBeatAnswer(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	// No receipt yet, inside the window after the start: not asked, not down.
	if a.Path.Role != expectations.RolePrimary || a.Path.State != expectations.PathUnknown || a.DigestDay != "" {
		t.Errorf("before any receipt or digest: %+v", a)
	}
	if err := r.m.PipelineSeen(); err != nil {
		t.Fatal(err)
	}
	receipt := r.c.t
	if _, body = r.send(beatOf("west", beatBootA, 2)); true {
		if a, err = expectations.DecodeBeatAnswer(bytes.NewReader(body)); err != nil || a.Path.State != expectations.PathOK || a.Path.LastReceipt != receipt.Unix() {
			t.Errorf("after a receipt: %+v %v", a, err)
		}
	}
	// The pipeline goes silent: the mailer says so itself.
	r.c.t = r.c.t.Add(30 * time.Minute)
	if _, body = r.send(beatOf("west", beatBootA, 3)); true {
		if a, err = expectations.DecodeBeatAnswer(bytes.NewReader(body)); err != nil || a.Path.State != expectations.PathNoReceipt {
			t.Errorf("thirty minutes after the last receipt: %+v %v", a, err)
		}
	}
	// A digest was dealt with: the day is in the answer.
	r.c.t = time.Date(2026, 12, 26, 9, 0, 0, 0, chicago)
	if err := r.m.Tick(); err != nil {
		t.Fatal(err)
	}
	if _, body = r.send(beatOf("west", beatBootA, 4)); true {
		if a, err = expectations.DecodeBeatAnswer(bytes.NewReader(body)); err != nil || a.DigestDay != "2026-12-26" {
			t.Errorf("after the digest was due: %+v %v", a, err)
		}
	}
	// East's warden learns nothing here.
	if status, body := r.send(beatOf("east", beatBootA, 1)); status != http.StatusNoContent || len(body) != 0 {
		t.Errorf("east's warden: %d %q", status, body)
	}
}

// A beat is taken while the mailer waits for its relay: the beats have a
// lock of their own, and the answer to the warden does not wait either.
func TestABeatIsTakenWhileTheRelayHangs(t *testing.T) {
	r := newBeatRig(t)
	stuck := &stuckSender{entered: make(chan struct{}, 1), release: make(chan struct{})}
	r.m.send = stuck
	done := make(chan error, 1)
	go func() { done <- page(r.m, immediateAlert()) }()
	// The policy of the rig is delivery: digest with no immediate list, so
	// the page is kept; a ticket's digest is what reaches the relay.
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	r.c.t = time.Date(2026, 12, 26, 9, 1, 0, 0, chicago)
	go func() { done <- r.m.Tick() }()
	select {
	case <-stuck.entered:
	case <-time.After(20 * time.Second):
		t.Fatal("the digest never reached the relay")
	}
	started := time.Now()
	if status, _ := r.post("/v1/beat/west", r.token("warden-west"), encode(t, beatOf("west", beatBootA, 1))); status != http.StatusOK {
		t.Errorf("a beat while the relay hangs: %d", status)
	}
	if d := time.Since(started); d > 10*time.Second {
		t.Errorf("the beat waited %s for the relay", d)
	}
	if !strings.Contains(r.metrics(), `unheaded_beat_state{host="west",state="ok"} 1`) {
		t.Error("the state gauge waited for the relay, or does not show the beat")
	}
	close(stuck.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func immediateAlert() Alert {
	return Alert{Status: "firing", Fingerprint: "hd", Labels: map[string]string{"alertname": "HostDown", "urgency": "page"},
		Annotations: map[string]string{"summary": "a host is down"}, StartsAt: time.Date(2026, 12, 25, 9, 55, 0, 0, chicago)}
}

// 3. and 4. The judgement is the mailer's: no beat from a host for
// beat.silent_after records "<host> silent since <time>" once and "back"
// once; a beat that says the sender's mailer has no receipt, or did not
// answer its warden, records "<host> up, alert path down".
func TestTheMailerJudgesASilentHost(t *testing.T) {
	r := newBeatRig(t)
	outcomes := func(what string) (n int) {
		for _, e := range r.m.Status(true).Outbox {
			if e.Subject == "[page] "+what && e.Outcome == "digest" {
				n++
			}
		}
		return n
	}
	tick := func(minutes int) {
		t.Helper()
		for range minutes {
			r.c.t = r.c.t.Add(time.Minute)
			if err := r.m.Tick(); err != nil {
				t.Fatal(err)
			}
		}
	}
	// After the 09:00 digest of the 25th: nothing is mailed today.
	if status, _ := r.send(beatOf("east", beatBootA, 1)); status != http.StatusNoContent {
		t.Fatal(status)
	}
	lastBeat := r.c.t
	tick(10)
	if outcomes("east silent") != 0 {
		t.Fatal("east is silent before the window has passed")
	}
	tick(2)
	if outcomes("east silent") != 1 {
		t.Fatalf("after 12 minutes without a beat: %d records of east silent, want 1", outcomes("east silent"))
	}
	if !strings.Contains(r.metrics(), `unheaded_beat_state{host="east",state="silent"} 1`) || !strings.Contains(r.metrics(), `unheaded_beat_state{host="east",state="ok"} 0`) {
		t.Errorf("the state gauge does not say silent:\n%s", r.metrics())
	}
	tick(120)
	if outcomes("east silent") != 1 {
		t.Fatalf("east silent was recorded %d times in two hours, want once", outcomes("east silent"))
	}
	if len(subjects(r.mail)) != 0 {
		t.Fatalf("a silent host mailed at once under delivery: digest: %q", subjects(r.mail))
	}
	// The next digest leads with it, in the mailer's own words and clock.
	r.c.t = time.Date(2026, 12, 26, 9, 0, 0, 0, chicago)
	if err := r.m.Tick(); err != nil {
		t.Fatal(err)
	}
	sent := r.mail.sent
	if len(sent) != 1 || !strings.Contains(sent[0].Subject, ", east silent") ||
		!strings.Contains(sent[0].Body, "east silent since "+lastBeat.In(chicago).Format("Jan 2 15:04 MST")+": no beat from its warden for over 10m0s. Nothing is known about east's signals.") {
		t.Fatalf("the digest does not lead with the silent host: %+v", sent)
	}
	// Still silent the day after: the digest goes again while it is open.
	r.c.t = time.Date(2026, 12, 27, 9, 0, 0, 0, chicago)
	if err := r.m.Tick(); err != nil {
		t.Fatal(err)
	}
	if len(r.mail.sent) != 2 {
		t.Fatalf("an open outage did not send the next day's digest: %d mails", len(r.mail.sent))
	}
	// Back: once, and resolved in the next digest.
	if status, _ := r.send(beatOf("east", beatBootA, 2)); status != http.StatusNoContent {
		t.Fatal(status)
	}
	back := r.c.t
	tick(30)
	if outcomes("east back") != 1 {
		t.Fatalf("east back was recorded %d times, want once", outcomes("east back"))
	}
	if !strings.Contains(r.metrics(), `unheaded_beat_state{host="east",state="silent"} 1`) {
		// Thirty minutes on with one beat: silent again, a second outage.
		t.Errorf("thirty minutes after one beat east is not silent again")
	}
	if outcomes("east silent") != 2 {
		t.Fatalf("a second outage was not recorded: %d", outcomes("east silent"))
	}
	r.c.t = time.Date(2026, 12, 28, 9, 0, 0, 0, chicago)
	if err := r.m.Tick(); err != nil {
		t.Fatal(err)
	}
	last := r.mail.sent[len(r.mail.sent)-1]
	if !strings.Contains(last.Body, "east: silent since "+lastBeat.In(chicago).Format("Jan 2 15:04")+", in order again at "+back.In(chicago).Format("Jan 2 15:04")) {
		t.Errorf("the digest does not say east was back:\n%s", last.Body)
	}

	// Alert path down: east beats, and says its mailer does not answer.
	down := beatOf("east", beatBootA, 3)
	down.Path.State = expectations.PathNoAnswer
	if status, _ := r.send(down); status != http.StatusNoContent {
		t.Fatal(status)
	}
	since := r.c.t
	tick(1)
	if outcomes("east up, alert path down") != 1 {
		t.Fatalf("alert path down: %d records, want 1", outcomes("east up, alert path down"))
	}
	if !strings.Contains(r.metrics(), `unheaded_beat_state{host="east",state="path-down"} 1`) {
		t.Error("the state gauge does not say path-down")
	}
	noReceipt := beatOf("east", beatBootA, 4)
	noReceipt.Path = expectations.AlertPath{State: expectations.PathNoReceipt, LastReceipt: since.Add(-time.Hour).Unix()}
	if status, _ := r.send(noReceipt); status != http.StatusNoContent {
		t.Fatal(status)
	}
	tick(1)
	if outcomes("east up, alert path down") != 1 {
		t.Fatalf("the same outage was recorded again when its cause changed: %d", outcomes("east up, alert path down"))
	}
	_, lines := r.m.beatDigest(r.c.now())
	if want := "east up, alert path down since " + since.In(chicago).Format("Jan 2 15:04 MST") + ": its mailer has had no receipt from Alertmanager since " +
		since.Add(-time.Hour).In(chicago).Format("Jan 2 15:04 MST"); !strings.Contains(strings.Join(lines, "\n"), want) {
		t.Errorf("the lines %q lack %q", lines, want)
	}
	// West's own warden says west's alert path is down: that is the mailer's
	// own pipeline check to say, not its warden's.
	own := beatOf("west", beatBootA, 1)
	own.Path.State = expectations.PathNoAnswer
	if status, _ := r.send(own); status != http.StatusOK {
		t.Fatal(status)
	}
	tick(1)
	if outcomes("west up, alert path down") != 0 {
		t.Error("the mailer took its own warden's word for its own alert path")
	}
}

// A host that never beats is silent one window after the start, not at
// once and not never; and a last-seen time ahead of the clock does not make
// a host unhearable.
func TestSilenceIsCountedFromTheStart(t *testing.T) {
	r := newBeatRig(t)
	if v := r.beats.of("east", r.c.now()); v.State != beatUnknown {
		t.Fatalf("at the start: %s, want unknown", v.State)
	}
	if got := r.series(`unheaded_beat_last_seen_timestamp_seconds{host="east"}`); got != float64(r.c.t.Unix()) {
		t.Errorf("the last-seen gauge is %v, want the start %d until the first beat", got, r.c.t.Unix())
	}
	r.c.t = r.c.t.Add(9 * time.Minute)
	if v := r.beats.of("east", r.c.now()); v.State != beatUnknown {
		t.Fatalf("nine minutes in: %s, want unknown", v.State)
	}
	r.c.t = r.c.t.Add(2 * time.Minute)
	if v := r.beats.of("east", r.c.now()); v.State != beatSilent {
		t.Fatalf("eleven minutes in: %s, want silent", v.State)
	}
	// A record from a clock that ran a day ahead: heard "now", so neither
	// silent at once nor hidden for the day.
	r.beats.mu.Lock()
	r.beats.hosts["west"].LastSeen = r.c.t.Add(24 * time.Hour)
	r.beats.mu.Unlock()
	if v := r.beats.of("west", r.c.now()); v.State == beatSilent {
		t.Fatalf("a last-seen time a day ahead reads as %s at once", v.State)
	}
	r.c.t = r.c.t.Add(11 * time.Minute)
	if v := r.beats.of("west", r.c.now()); v.State != beatSilent {
		t.Errorf("eleven minutes later it reads as %s, want silent: the step must not hide the host for a day", v.State)
	}
}

// 5. The beat's two series are exported beside the old heartbeat's, which
// behaves as before.
func TestBeatSeriesBesideTheHeartbeat(t *testing.T) {
	r := newBeatRig(t)
	hb, c := newHeartbeatTest(t)
	r.reg.MustRegister(hb.Gauge())
	if rec := beat(hb, "POST", "east", testToken()); rec.Code != http.StatusNoContent {
		t.Fatalf("the old heartbeat: %d", rec.Code)
	}
	if status, _ := r.send(beatOf("east", beatBootA, 1)); status != http.StatusNoContent {
		t.Fatal(status)
	}
	text := r.metrics()
	if got := r.series(`unheaded_heartbeat_last_seen_timestamp_seconds{host="east"}`); got != float64(c.t.Unix()) {
		t.Errorf("the heartbeat's gauge is %v, want %d", got, c.t.Unix())
	}
	if got := r.series(`unheaded_beat_last_seen_timestamp_seconds{host="east"}`); got != float64(r.c.t.Unix()) {
		t.Errorf("the beat's gauge is %v, want %d", got, r.c.t.Unix())
	}
	for _, want := range []string{
		`unheaded_beat_state{host="east",state="ok"} 1`, `unheaded_beat_state{host="east",state="silent"} 0`,
		`unheaded_beat_state{host="west",state="unknown"} 1`, `unheaded_beat_accepted_total{host="east"} 1`,
		`unheaded_beat_refused_total{reason="replay"} 0`, `unheaded_beat_state_file_refused 0`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("/metrics lacks %s", want)
		}
	}
	// A beat does not move the heartbeat's gauge, nor the heartbeat the beat's.
	if strings.Count(text, "unheaded_beat_state{") != 2*len(beatStates) || strings.Count(text, "unheaded_beat_last_seen_timestamp_seconds{") != 2 {
		t.Errorf("a request made a series:\n%s", text)
	}
}

// Nothing a sender wrote reaches a log line, a label or a mail: every
// refusal is said in this program's words, and a log line stays one line of
// JSON whatever the path and the body held.
func TestNothingOfABeatReachesALogOrAMail(t *testing.T) {
	r := newBeatRig(t)
	logged := &lockedBuffer{}
	prev := log.Logger
	log.Logger = zerolog.New(logged)
	t.Cleanup(func() { log.Logger = prev })

	const mark = "INJECTED"
	hostile := []string{
		`{"host":"west\r\nSubject: ` + mark + `","boot_id":"` + beatBootA + `","seq":1,"checked":1,"missing":0,"unknown":0,"waiting":0,"alert_path":{"state":"unknown"}}`,
		`{"host":"west","boot_id":"` + mark + `","seq":1,"checked":1,"missing":0,"unknown":0,"waiting":0,"alert_path":{"state":"unknown"}}`,
		`{"host":"west","boot_id":"` + beatBootA + `","seq":1,"checked":1,"missing":1,"unknown":0,"waiting":0,"findings":[{"signal":"west/unit/` + mark + `\nX-Injected: 1","since":1798160000}],"alert_path":{"state":"unknown"}}`,
		`{"host":"west","boot_id":"` + beatBootA + `","seq":1,"checked":1,"missing":0,"unknown":0,"waiting":0,"alert_path":{"state":"` + mark + `"}}`,
		`{"host":"west","boot_id":"` + beatBootA + `","seq":1,"checked":1,"missing":0,"unknown":0,"waiting":0,"alert_path":{"state":"unknown","role":"` + mark + `"}}`,
		`{"host":"west","boot_id":"` + beatBootA + `","seq":1,"checked":1,"missing":0,"unknown":0,"waiting":0,"alert_path":{"state":"unknown"},"digest_day":"` + mark + `"}`,
		mark,
	}
	for _, body := range hostile {
		if status, got := r.post("/v1/beat/west", r.token("warden-west"), []byte(body)); status/100 == 2 || bytes.Contains(got, []byte(mark)) {
			t.Errorf("%.60s: %d %q", body, status, got)
		}
	}
	for _, path := range []string{"/v1/beat/" + mark, "/v1/beat/west%0d%0aSubject:%20" + mark, "/v1/beat/..%2f" + mark} {
		if status, got := r.post(path, r.token("warden-west"), []byte(hostile[0])); status/100 == 2 || bytes.Contains(got, []byte(mark)) {
			t.Errorf("%s: %d %q", path, status, got)
		}
	}
	// A beat that holds, and the mails it leads to. (One tick first: today's
	// digest is dealt with before anything is open.)
	_ = r.m.Tick()
	bad := beatOf("east", beatBootA, 1)
	bad.Path = expectations.AlertPath{State: expectations.PathNoAnswer}
	r.send(bad)
	for range 3 {
		r.c.t = r.c.t.Add(time.Minute)
		_ = r.m.Tick()
	}
	r.c.t = time.Date(2026, 12, 26, 9, 0, 0, 0, chicago)
	_ = r.m.Tick()
	if len(r.mail.sent) != 1 {
		t.Fatalf("%d mails, want the digest", len(r.mail.sent))
	}
	wire := string(format("alerts@example.org", []string{"ops@example.org"}, r.mail.sent[0], r.c.t))
	head, _, _ := strings.Cut(wire, "\r\n\r\n")
	if strings.Contains(wire, mark) || strings.Contains(head, "X-Injected") || strings.Count(head, "Subject:") != 1 {
		t.Errorf("a sender's text is in the mail:\n%s", wire)
	}
	for _, e := range r.m.Status(true).Outbox {
		if strings.Contains(e.Subject+e.Body, mark) {
			t.Errorf("a sender's text is in the outbox: %q", e.Subject)
		}
	}
	if strings.Contains(r.metrics(), mark) {
		t.Error("a sender's text is in a label")
	}
	// The log: what this program wrote never repeats the sender (the auth
	// chain's own audit line names the path it refused, escaped, on stderr).
	if strings.Contains(logged.String(), mark) {
		t.Errorf("a sender's text is in the log:\n%s", logged.String())
	}
	sc := bufio.NewScanner(strings.NewReader(logged.String()))
	for sc.Scan() {
		var v map[string]any
		if err := json.Unmarshal(sc.Bytes(), &v); err != nil {
			t.Errorf("a log line is not one JSON object: %q", sc.Text())
		}
	}
}

// BEAT_HOSTS binds each host to the one identity that may speak for it; a
// setting that would let one key write two hosts' beats, or leave the
// listener without TLS or without its senders' keys, refuses the start.
func TestBeatSettingsAreHeld(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*hostEnv)
		want   string
	}{
		"one sender for two hosts":     {func(h *hostEnv) { h.env["BEAT_HOSTS"] = "west=warden-west,east=warden-west" }, "one key for two hosts"},
		"a host twice":                 {func(h *hostEnv) { h.env["BEAT_HOSTS"] = "west,west" }, "twice"},
		"a host name that is none":     {func(h *hostEnv) { h.env["BEAT_HOSTS"] = "West" }, "not a host name"},
		"a sender that is no key name": {func(h *hostEnv) { h.env["BEAT_HOSTS"] = "west=../x" }, "not a key name"},
		"a sender not allowed":         {func(h *hostEnv) { h.env["AUTH_ALLOW_CALLERS"] = "warden-west" }, "AUTH_ALLOW_CALLERS"},
		"no certificate":               {func(h *hostEnv) { delete(h.env, "BEAT_TLS_CERT") }, "never taken over plain HTTP"},
		"a key that is not the certificate's": {func(h *hostEnv) {
			_ = os.Chmod(h.env["BEAT_TLS_KEY_FILE"], 0o600)
			_ = os.WriteFile(h.env["BEAT_TLS_KEY_FILE"], []byte("x"), 0o600)
		}, "BEAT_TLS"},
		"no trust directory":                 {func(h *hostEnv) { h.env["AUTH_TRUST_DIR"] = filepath.Join(h.dir, "absent") }, "AUTH_TRUST_DIR"},
		"no host of its own":                 {func(h *hostEnv) { delete(h.env, "ALERT_MAILER_HOST") }, "ALERT_MAILER_HOST"},
		"a role nobody has":                  {func(h *hostEnv) { h.env["ALERT_MAILER_ROLE"] = "chief" }, "ALERT_MAILER_ROLE"},
		"a peer that sends no beat":          {func(h *hostEnv) { h.env["ALERT_MAILER_PEER"] = "north" }, "not among BEAT_HOSTS"},
		"itself as its peer":                 {func(h *hostEnv) { h.env["ALERT_MAILER_PEER"] = "west" }, "own host"},
		"a standby with no peer":             {func(h *hostEnv) { h.env["ALERT_MAILER_ROLE"] = "standby" }, "ALERT_MAILER_PEER"},
		"a peer and no role said":            {func(h *hostEnv) { h.env["ALERT_MAILER_PEER"] = "east"; delete(h.env, "ALERT_MAILER_ROLE") }, "say which of the two"},
		"a standby with no beats":            {func(h *hostEnv) { h.env["ALERT_MAILER_ROLE"] = "standby"; delete(h.env, "BEAT_HOSTS") }, "BEAT_HOSTS"},
		"a peer with no beats":               {func(h *hostEnv) { h.env["ALERT_MAILER_PEER"] = "east"; delete(h.env, "BEAT_HOSTS") }, "BEAT_HOSTS"},
		"a skew that is none":                {func(h *hostEnv) { h.env["BEAT_CLOCK_SKEW"] = "2h" }, "BEAT_CLOCK_SKEW"},
		"a floor above the pace":             {func(h *hostEnv) { h.env["BEAT_MIN_INTERVAL"] = "5m" }, "BEAT_MIN_INTERVAL"},
		"no connection at all":               {func(h *hostEnv) { h.env["BEAT_MAX_CONNS"] = "0" }, "BEAT_MAX_CONNS"},
		"silent before two beats are missed": {func(h *hostEnv) { h.env["BEAT_INTERVAL"] = "6m" }, "under two beat intervals"},
		"a standby that could write while the primary may": {func(h *hostEnv) {
			h.env["ALERT_MAILER_PEER"] = "east"
			h.policy(t, "  standby_delay: 10m", "")
		}, "mailer.standby_delay"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHostEnv(t)
			h.beats(t, "west", "primary", "")
			tc.change(h)
			cfg, code, _, errOut := h.load(t)
			if cfg != nil || code != exitConfig || !strings.Contains(errOut, tc.want) {
				t.Errorf("exit %d, %q; want 2 naming %q", code, errOut, tc.want)
			}
			if strings.Contains(errOut, secretMark) {
				t.Errorf("a secret is in the refusal: %s", errOut)
			}
		})
	}
	// And what holds: the short form, the long form, a peer.
	h := newHostEnv(t)
	h.beats(t, "west", "primary", "east")
	h.env["BEAT_HOSTS"], h.env["AUTH_ALLOW_CALLERS"] = "west=warden-west, east=kanban-app", "warden-west,kanban-app"
	cfg, code, _, errOut := h.load(t)
	if cfg == nil || cfg.beat.hosts["east"] != "kanban-app" || cfg.beat.audience != "alert-mailer-west" || cfg.role.peer != "east" {
		t.Fatalf("exit %d %s: %+v", code, errOut, cfg)
	}
}

// The policy's three keys, read by the mailer alone: a window of nothing is
// refused.
func TestLoadSettingsBeat(t *testing.T) {
	for _, tc := range []struct{ mailer, rest, wantErr string }{
		{"", "", ""},
		{"  standby_delay: 45m", "beat:\n  silent_after: 6m\n  immediate: true\n", ""},
		{"", "beat:\n  silent_after: 0s\n", "beat.silent_after"},
		{"", "beat:\n  silent_after: 30s\n", "beat.silent_after"},
		{"", "beat:\n  silent_after: 2d\n", "beat.silent_after"},
		{"", "beat:\n  silent_after: soon\n", "beat.silent_after"},
		{"  standby_delay: 0s", "", "mailer.standby_delay"},
		{"  standby_delay: 5m", "", "mailer.standby_delay"},
		{"  standby_delay: 7h", "", "mailer.standby_delay"},
	} {
		h := newHostEnv(t)
		h.policy(t, tc.mailer, tc.rest)
		s, err := loadSettings(h.env["ALERT_MAILER_POLICY"])
		switch {
		case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
			t.Errorf("%q %q: err %v, want one naming %s", tc.mailer, tc.rest, err, tc.wantErr)
		case tc.wantErr == "" && err != nil:
			t.Errorf("%q %q: %v", tc.mailer, tc.rest, err)
		case tc.wantErr == "" && tc.mailer == "" && (s.BeatSilentAfter != 10*time.Minute || s.StandbyDelay != 30*time.Minute || s.BeatImmediate):
			t.Errorf("defaults: %s %s %t, want 10m, 30m, false", s.BeatSilentAfter, s.StandbyDelay, s.BeatImmediate)
		case tc.wantErr == "" && tc.mailer != "" && (s.BeatSilentAfter != 6*time.Minute || s.StandbyDelay != 45*time.Minute || !s.BeatImmediate):
			t.Errorf("as written: %s %s %t", s.BeatSilentAfter, s.StandbyDelay, s.BeatImmediate)
		}
	}
}

// At most BEAT_MAX_CONNS connections are held at once: a client that opens
// more and says nothing does not shut out a warden for longer than the
// server's own read limit.
func TestBeatConnectionsAreBounded(t *testing.T) {
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer inner.Close()
	l := newLimitListener(inner, 2, 0, nil)
	accepted := make(chan net.Conn, 8)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			accepted <- c
		}
	}()
	var held []net.Conn
	for range 4 {
		c, err := net.Dial("tcp", inner.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
	}
	for range 2 {
		select {
		case c := <-accepted:
			held = append(held, c)
		case <-time.After(20 * time.Second):
			t.Fatal("fewer than two connections were taken")
		}
	}
	select {
	case <-accepted:
		t.Fatal("a third connection was taken while two are held")
	case <-time.After(200 * time.Millisecond):
	}
	_ = held[0].Close()
	_ = held[0].Close() // twice: one slot, not two
	select {
	case c := <-accepted:
		held = append(held, c)
	case <-time.After(20 * time.Second):
		t.Fatal("closing one did not let the next in")
	}
	select {
	case <-accepted:
		t.Fatal("closing one connection twice freed two slots")
	case <-time.After(200 * time.Millisecond):
	}
	for _, c := range held {
		_ = c.Close()
	}
}

// The handler by itself, as the fuzz target drives it: the auth chain in
// front, a recorder behind.
func beatHandlerForTest(t testing.TB) (*Beats, http.Handler, *authtest.Fixture, *clock) {
	t.Helper()
	f := authtest.New(t, beatAudience("west"), "warden-west", "warden-east")
	c := &clock{time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)}
	cfg := &beatConfig{hosts: map[string]string{"west": "warden-west", "east": "warden-east"}, order: []string{"east", "west"}, self: "west",
		audience: beatAudience("west"), trustDir: f.Trust, canary: filepath.Join(t.TempDir(), "none"), skew: 5 * time.Minute, minInterval: 10 * time.Second, interval: 2 * time.Minute, maxConns: 16}
	b := newBeats(cfg, beatWindows{10 * time.Minute, 24 * time.Hour}, t.TempDir(), c.now)
	h, err := b.handler(func() expectations.BeatAnswer {
		return expectations.BeatAnswer{Path: expectations.AlertPath{State: expectations.PathUnknown, Role: expectations.RolePrimary}}
	})
	if err != nil {
		t.Fatal(err)
	}
	return b, h, f, c
}

// The strict profile is on the listener's config, and the certificate pool
// of the test is the CA's: the rig's TLS is the real one.
func TestBeatListenerIsStrictTLS(t *testing.T) {
	r := newBeatRig(t)
	conn, err := tls.Dial("tcp", strings.TrimPrefix(r.url, "https://"), r.client.Transport.(*http.Transport).TLSClientConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	cs := conn.ConnectionState()
	if cs.Version != tls.VersionTLS13 || !pqtls.IsCNSA(cs.CurveID) {
		t.Errorf("TLS %x with group %v: want 1.3 and an ML-KEM-1024 group", cs.Version, cs.CurveID)
	}
	// The process's TLS variables are the Wotan client's: set to nonsense,
	// the beats' listener is built as before.
	t.Setenv("UNHEADED_TLS_ENABLED", "true")
	t.Setenv("UNHEADED_TLS_CERT", "/nonexistent")
	t.Setenv("UNHEADED_TLS_KEY_FILE", "/nonexistent")
	if _, err := r.beats.server(http.NotFoundHandler()); err != nil {
		t.Errorf("the beats' listener read the process's TLS variables: %v", err)
	}
}

// wardenCert is what a warden shows the beats' listener.
func wardenCert(t *testing.T, ca *pqtls.CA) tls.Certificate {
	t.Helper()
	sc, err := ca.IssueCert(pqtls.CertRequest{ServiceName: "warden", TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	c, err := tls.X509KeyPair(sc.CertPEM, sc.KeyPEM)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// The beats' listener asks a warden for a certificate like any service of ours
// (ADR-168 D8), and says which setting it lacks.
func TestBeatsNeedACertificate(t *testing.T) {
	r := newBeatRig(t)
	tr := r.client.Transport.(*http.Transport).Clone()
	tr.TLSClientConfig.Certificates = nil
	bare := &http.Client{Timeout: 5 * time.Second, Transport: tr}
	if resp, err := bare.Post(r.url+"/v1/beat/west", "application/json", strings.NewReader("{}")); err == nil {
		_ = resp.Body.Close()
		t.Errorf("without a certificate: status %d, want no connection", resp.StatusCode)
	}
	resp, err := r.client.Post(r.url+"/v1/beat/west", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatalf("with one: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("with a certificate and no token: %d, want 401: the token is still asked for", resp.StatusCode)
	}
	for k, v := range map[string]string{pqtls.EnvCACert: "", pqtls.EnvMTLS: "yes", pqtls.EnvClientNames: "*"} {
		old := r.h.env[k]
		r.h.env[k] = v
		if cfg, _, _, errOut := r.h.load(t); cfg != nil || !strings.Contains(errOut, k) {
			t.Errorf("%s=%q: started, or an error that does not name it: %q", k, v, errOut)
		}
		r.h.env[k] = old
	}
}
