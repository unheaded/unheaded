// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"unheaded/pkg/auth/authtest"
	"unheaded/pkg/ports"
	pqtls "unheaded/pkg/tls"
)

// The mailer as a host unit (S-MONITOR-MONITORS Step 116): where it may
// listen, what --check-config says and does not do, what /ready says, and
// what the unit file lets it bind.

// secretMark is in every secret a test writes: no output may hold it.
const secretMark = "S3CR3T"

// greeter is a relay that greets and takes nothing; it counts connections.
type greeter struct {
	addr     string
	accepted atomic.Int32
	greeting atomic.Value // string; "" answers nothing
}

func newGreeter(t *testing.T) *greeter {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	g := &greeter{addr: l.Addr().String()}
	g.greeting.Store("220 relay.example ESMTP\r\n")
	var mu sync.Mutex
	var held []net.Conn
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			g.accepted.Add(1)
			if s := g.greeting.Load().(string); s != "" {
				_, _ = c.Write([]byte(s))
				_ = c.Close()
				continue
			}
			mu.Lock()
			held = append(held, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = l.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range held {
			_ = c.Close()
		}
	})
	return g
}

// freeAddr is a loopback address nothing listens on now, for the program under
// test to listen there. Where nobody shall listen: testport.Unheard.
func freeAddr(t *testing.T) string {
	t.Helper()
	given.Lock()
	defer given.Unlock()
	for range 50 {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		a := l.Addr().String()
		_ = l.Close()
		if !given.addrs[a] {
			given.addrs[a] = true
			return a
		}
	}
	t.Fatal("no free address that was not given out before")
	return ""
}

// given is the addresses freeAddr has given out: the kernel may offer a port
// again as soon as it is closed.
var given = struct {
	sync.Mutex
	addrs map[string]bool
}{addrs: map[string]bool{}}

const unitPolicy = `mailer:
  mode: send
  delivery: digest
  max_per_day: 6
  max_per_hour: 3
  digest_at: "09:00"
  timezone: America/Chicago
  immediate_key_window: 1h
%MAILER%
page:
  repeat_interval: 12h
pipeline:
  silent_after: 20m
%REST%
`

// hostEnv is a host's settings for the mailer in mode send: a policy, a
// relay that greets, a password and a webhook token, a state directory.
type hostEnv struct {
	env   map[string]string
	dir   string
	relay *greeter
}

func newHostEnv(t *testing.T) *hostEnv {
	t.Helper()
	h := &hostEnv{env: map[string]string{}, dir: t.TempDir(), relay: newGreeter(t)}
	write := func(name, body string, mode os.FileMode) string {
		p := filepath.Join(h.dir, name)
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	policy := strings.NewReplacer("%MAILER%", "", "%REST%", "").Replace(unitPolicy)
	if err := os.Mkdir(filepath.Join(h.dir, "state"), 0o750); err != nil {
		t.Fatal(err)
	}
	h.env = map[string]string{
		"ALERT_MAILER_POLICY":    write("policy.yaml", policy, 0o644),
		"ALERT_MAILER_STATE_DIR": filepath.Join(h.dir, "state"),
		"SMTP_SMARTHOST":         h.relay.addr,
		"SMTP_USERNAME":          "alerts@example.org",
		"SMTP_PASSWORD_FILE":     write("smtp-password", secretMark+"-relay\n", 0o400),
		"SMTP_STARTTLS":          "true",
		"ALERT_MAIL_FROM":        "alerts@example.org",
		"ALERT_MAIL_TO":          "ops@example.org",
		"WEBHOOK_TOKEN_FILE":     write("webhook-token", strings.Repeat(secretMark+"-hook-", 6)+"\n", 0o400),
	}
	return h
}

func (h *hostEnv) get(k string) string { return h.env[k] }

// policy rewrites the policy with more keys under mailer: and more blocks.
func (h *hostEnv) policy(t *testing.T, mailer, rest string) {
	t.Helper()
	body := strings.NewReplacer("%MAILER%", mailer, "%REST%", rest).Replace(unitPolicy)
	if err := os.WriteFile(h.env["ALERT_MAILER_POLICY"], []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// beats adds what a mailer on host needs to take beats: the senders' keys,
// a certificate of the deployment CA for the listener, the settings. It
// returns the fixture that mints the wardens' tokens and the CA.
func (h *hostEnv) beats(t *testing.T, host, role, peer string) (*authtest.Fixture, *pqtls.CA) {
	t.Helper()
	f := authtest.New(t, beatAudience(host), "warden-west", "warden-east", "kanban-app")
	ca, err := pqtls.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	sc, err := ca.IssueCert(pqtls.CertRequest{ServiceName: "alert-mailer", TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	cert, key := filepath.Join(h.dir, "beat.pem"), filepath.Join(h.dir, "beat-tls.key")
	if err := os.WriteFile(cert, sc.CertPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, sc.KeyPEM, 0o400); err != nil {
		t.Fatal(err)
	}
	caFile := filepath.Join(h.dir, "wardens-ca.pem")
	if err := os.WriteFile(caFile, ca.CertPEM(), 0o444); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"ALERT_MAILER_HOST": host, "ALERT_MAILER_ROLE": role, "ALERT_MAILER_PEER": peer,
		"BEAT_HOSTS": "west,east", "AUTH_ALLOW_CALLERS": "warden-west,warden-east", "AUTH_TRUST_DIR": f.Trust,
		"UNHEADED_TLS_CA_CERT": caFile, "BEAT_TLS_CERT": cert, "BEAT_TLS_KEY_FILE": key, "AUTH_CANARY_FILE": filepath.Join(h.dir, "no-canary"),
	} {
		h.env[k] = v
	}
	return f, ca
}

// load runs loadConfig and returns the config, the exit code when it would
// exit, and both outputs.
func (h *hostEnv) load(t *testing.T, args ...string) (*runConfig, int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	cfg, code, exit := loadConfig(args, h.get, time.Now, &out, &errOut)
	if !exit {
		code = -1
	}
	return cfg, code, out.String(), errOut.String()
}

// 1. --addr may be given more than once, and each is bound.
func TestEveryAddrIsBound(t *testing.T) {
	h := newHostEnv(t)
	a1, a2 := freeAddr(t), freeAddr(t)
	cfg, code, _, errOut := h.load(t, "--addr", a1, "--addr", a2)
	if cfg == nil {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app, err := newApp(ctx, cfg, h.get, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.start(ctx, h.get); err != nil {
		t.Fatal(err)
	}
	defer app.ls.shutdown(time.Second)
	if got := app.ls.addrs("webhooks"); len(got) != 2 {
		t.Fatalf("bound %v, want both addresses", got)
	}
	for _, a := range []string{a1, a2} {
		resp, err := (&http.Client{Timeout: 20 * time.Second}).Get("http://" + a + "/health")
		if err != nil {
			t.Fatalf("%s: %v", a, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s: /health %d", a, resp.StatusCode)
		}
	}
}

// The variable takes the same list, and a flag wins over it.
func TestAddrFromTheEnvironment(t *testing.T) {
	h := newHostEnv(t)
	a1, a2 := freeAddr(t), freeAddr(t)
	h.env["ALERT_MAILER_ADDR"] = a1 + ", " + a2
	if cfg, _, _, _ := h.load(t); cfg == nil || len(cfg.addrs) != 2 {
		t.Errorf("ALERT_MAILER_ADDR: %+v", cfg)
	}
	if cfg, _, _, _ := h.load(t, "--addr", a2); cfg == nil || len(cfg.addrs) != 1 || cfg.addrs[0] != a2 {
		t.Errorf("a flag does not win over the variable: %+v", cfg)
	}
}

// 1. An address that is not loopback or private is refused, and so is the
// unspecified address, outside a container.
func TestListenAddressesAreHeld(t *testing.T) {
	for _, tc := range []struct {
		addr      string
		host      bool // taken on a host
		container bool // taken with --in-container
	}{
		{"127.0.0.1:19130", true, true},
		{"[::1]:19130", true, true},
		{"172.17.0.1:19130", true, true},
		{"192.168.13.2:19130", true, true},
		{"10.10.20.1:19130", true, true},
		{"[fd00:dead:beef::1]:19130", true, true},
		{":19130", false, true},
		{"0.0.0.0:19130", false, true},
		{"[::]:19130", false, true},
		{"[::ffff:0.0.0.0]:19130", false, true},
		{"8.8.8.8:19130", false, false},
		{"100.64.0.1:19130", false, false},
		{"169.254.1.1:19130", false, false},
		{"[2001:db8::1]:19130", false, false},
		{"[fe80::1%eth0]:19130", false, false},
		{"localhost:19130", false, false},
		{"alert-mailer:19130", false, false},
		{"127.0.0.1", false, false},
		{"127.0.0.1:0", false, false},
		{"127.0.0.1:99999", false, false},
		{"127.0.0.1:smtp", false, false},
	} {
		for _, inContainer := range []bool{false, true} {
			err := checkListenAddr("webhook", tc.addr, inContainer)
			want := tc.host
			if inContainer {
				want = tc.container
			}
			if (err == nil) != want {
				t.Errorf("%s (in a container: %t): err %v, want taken=%t", tc.addr, inContainer, err, want)
			}
		}
	}
	// Through the settings: one bad address among good ones refuses the start.
	h := newHostEnv(t)
	for _, args := range [][]string{
		{"--addr", "127.0.0.1:19130", "--addr", ":19130"},
		{"--addr", "8.8.4.4:19130"},
		{"--addr", "127.0.0.1:19130", "--addr", "127.0.0.1:19130"},
	} {
		if cfg, code, _, errOut := h.load(t, args...); cfg != nil || code != exitConfig || !strings.Contains(errOut, "webhook address") {
			t.Errorf("%v: exit %d, %q; want 2 and the address named", args, code, errOut)
		}
	}
	// With no address given: loopback on a host, every interface in a container.
	if cfg, _, _, _ := h.load(t); cfg == nil || cfg.addrs[0] != "127.0.0.1:"+strconv.Itoa(ports.AlertMailer) {
		t.Errorf("default on a host: %+v", cfg)
	}
	if cfg, _, _, _ := h.load(t, "--in-container"); cfg == nil || cfg.addrs[0] != ":"+strconv.Itoa(ports.AlertMailer) {
		t.Errorf("default in a container: %+v", cfg)
	}
	// The heartbeat's and the beats' listeners are held to the same rule.
	h.env["HEARTBEAT_HOSTS"], h.env["HEARTBEAT_TOKEN_FILE"] = "east", h.env["WEBHOOK_TOKEN_FILE"]
	if cfg, code, _, errOut := h.load(t, "--heartbeat-addr", "0.0.0.0:19131"); cfg != nil || code != exitConfig || !strings.Contains(errOut, "heartbeat address") {
		t.Errorf("the heartbeat on every interface: exit %d, %q", code, errOut)
	}
	if cfg, code, _, errOut := h.load(t, "--heartbeat-addr", "127.0.0.1:19130"); cfg != nil || code != exitConfig {
		t.Errorf("the heartbeat on the webhooks' address: exit %d, %q", code, errOut)
	}
	h.beats(t, "west", "primary", "")
	if cfg, code, _, errOut := h.load(t, "--beat-addr", ":19133"); cfg != nil || code != exitConfig || !strings.Contains(errOut, "beat address") {
		t.Errorf("the beats on every interface: exit %d, %q", code, errOut)
	}
}

// A webhook listener off loopback needs the token: on a private address
// without it, whoever is on that network could page.
func TestWebhooksOffLoopbackNeedTheToken(t *testing.T) {
	h := newHostEnv(t)
	if cfg, code, _, errOut := h.load(t, "--addr", "127.0.0.1:19130", "--addr", "172.17.0.1:19130"); cfg == nil {
		t.Fatalf("with the token: exit %d: %s", code, errOut)
	}
	delete(h.env, "WEBHOOK_TOKEN_FILE")
	if cfg, code, _, errOut := h.load(t, "--addr", "127.0.0.1:19130", "--addr", "172.17.0.1:19130"); cfg != nil || code != exitConfig || !strings.Contains(errOut, "WEBHOOK_TOKEN_FILE") {
		t.Errorf("without the token: exit %d, %q; want 2 naming WEBHOOK_TOKEN_FILE", code, errOut)
	}
	if cfg, _, _, _ := h.load(t, "--addr", "127.0.0.1:19130"); cfg == nil {
		t.Error("loopback without a token is refused: it was open before, and said so")
	}
	if cfg, _, _, _ := h.load(t, "--in-container"); cfg == nil {
		t.Error("a container without a token is refused: its publish line decides who reaches it")
	}
}

// 2. --check-config loads the policy, the relay settings and every
// credential file, binds nothing, sends nothing, prints what would run with
// no secret in it, and exits 0 or 2.
func TestCheckConfig(t *testing.T) {
	h := newHostEnv(t)
	// Both addresses are held by someone else: a bind would fail.
	var held []string
	for range 2 {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		held = append(held, l.Addr().String())
	}
	check := func(args ...string) (int, string, string) {
		var out, errOut bytes.Buffer
		code := run(append([]string{"--check-config"}, args...), h.get, &out, &errOut)
		return code, out.String(), errOut.String()
	}
	code, out, errOut := check("--addr", held[0], "--addr", held[1])
	if code != 0 {
		t.Fatalf("exit %d: %s%s", code, out, errOut)
	}
	for _, want := range []string{"mode send, relay configured, 2 listeners", "delivery digest", "digest at 09:00 America/Chicago", "behind the webhook token",
		"heartbeat off", "beats off", held[0], h.relay.addr} {
		if !strings.Contains(out, want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out+errOut, secretMark) {
		t.Errorf("a secret is in the output:\n%s%s", out, errOut)
	}
	if n := h.relay.accepted.Load(); n != 0 {
		t.Errorf("--check-config opened %d connection(s) to the relay", n)
	}
	if entries, err := os.ReadDir(h.env["ALERT_MAILER_STATE_DIR"]); err != nil || len(entries) != 0 {
		t.Errorf("--check-config wrote into the state directory: %v", entries)
	}

	// With beats and Wotan: the role, the senders, the keys.
	f, _ := h.beats(t, "west", "primary", "east")
	h.env["WOTAN_ADDR"], h.env["AUTH_KEY_FILE"] = "https://wotan.example:18000", filepath.Join(f.Keys, "warden-west.key")
	h.env["ALERTS_SIGNING_KEY_FILE"] = filepath.Join(h.dir, "absent.key")
	code, _, errOut = check()
	if code != exitConfig || !strings.Contains(errOut, "ALERTS_SIGNING_KEY_FILE") {
		t.Errorf("a signing key that is not there: exit %d, %q", code, errOut)
	}
	delete(h.env, "WOTAN_ADDR")
	code, out, errOut = check()
	if code != 0 {
		t.Fatalf("with beats: exit %d: %s%s", code, out, errOut)
	}
	for _, want := range []string{"2 listeners", "from east (warden-east), west (warden-west)", "audience alert-mailer-west", "role primary on west, the other mailer on east", "silent after 10m0s"} {
		if !strings.Contains(out, want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out+errOut, secretMark) || strings.Contains(out+errOut, "BEGIN") {
		t.Errorf("a secret is in the output:\n%s%s", out, errOut)
	}

	// Exit 2, each with its cause named and nothing bound or sent.
	for name, tc := range map[string]struct {
		change func(*hostEnv)
		want   string
	}{
		"a password others can read":   {func(h *hostEnv) { _ = os.Chmod(h.env["SMTP_PASSWORD_FILE"], 0o444) }, "SMTP_PASSWORD_FILE"},
		"a password that is not there": {func(h *hostEnv) { h.env["SMTP_PASSWORD_FILE"] = filepath.Join(h.dir, "absent") }, "SMTP_PASSWORD_FILE"},
		"an empty password": {func(h *hostEnv) {
			_ = os.Chmod(h.env["SMTP_PASSWORD_FILE"], 0o600)
			_ = os.WriteFile(h.env["SMTP_PASSWORD_FILE"], []byte("\n"), 0o600)
		}, "SMTP_PASSWORD_FILE"},
		"a token others can read": {func(h *hostEnv) { _ = os.Chmod(h.env["WEBHOOK_TOKEN_FILE"], 0o444) }, "WEBHOOK_TOKEN_FILE"},
		"a policy that does not hold": {func(h *hostEnv) {
			_ = os.WriteFile(h.env["ALERT_MAILER_POLICY"], []byte("mailer: {mode: loud}\n"), 0o644)
		}, "alert policy"},
		"no relay in mode send": {func(h *hostEnv) { delete(h.env, "SMTP_SMARTHOST") }, "SMTP_SMARTHOST"},
		"a sender with no key": {func(h *hostEnv) {
			h.env["BEAT_HOSTS"] = "west,east=warden-north"
			h.env["AUTH_ALLOW_CALLERS"] += ",warden-north"
		}, "holds no key of warden-north"},
		"a state that does not parse": {func(h *hostEnv) {
			_ = os.WriteFile(filepath.Join(h.env["ALERT_MAILER_STATE_DIR"], "state.json"), []byte("{"), 0o600)
		}, "state"},
		"a key for the beats that others can read": {func(h *hostEnv) { _ = os.Chmod(h.env["BEAT_TLS_KEY_FILE"], 0o440) }, "BEAT_TLS"},
		"a readiness interval of nothing":          {func(h *hostEnv) { h.env["ALERT_MAILER_PROBE_INTERVAL"] = "0s" }, "ALERT_MAILER_PROBE_INTERVAL"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHostEnv(t)
			h.beats(t, "west", "primary", "east")
			tc.change(h)
			var out, errOut bytes.Buffer
			code := run([]string{"--check-config"}, h.get, &out, &errOut)
			if code != exitConfig || !strings.Contains(errOut.String(), tc.want) {
				t.Errorf("exit %d, stderr %q; want 2 naming %q", code, errOut.String(), tc.want)
			}
			if strings.Contains(out.String()+errOut.String(), secretMark) {
				t.Errorf("a secret is in the output:\n%s%s", out.String(), errOut.String())
			}
			if n := h.relay.accepted.Load(); n != 0 {
				t.Errorf("opened %d connection(s) to the relay", n)
			}
		})
	}
}

// 3. /ready is 503 until the first tick has saved its state, and 503 when
// the state directory is not writable; it names what does not hold.
func TestReadySaysSomethingTrue(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes into a directory without the write bit")
	}
	h := newHostEnv(t)
	cfg, code, _, errOut := h.load(t, "--addr", freeAddr(t))
	if cfg == nil {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app, err := newApp(ctx, cfg, h.get, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.ls.start(ctx); err != nil { // the listeners; the checks are run by hand below
		t.Fatal(err)
	}
	defer app.ls.shutdown(time.Second)
	ready := func() (int, []string) {
		t.Helper()
		resp, err := (&http.Client{Timeout: 20 * time.Second}).Get("http://" + cfg.addrs[0] + "/ready")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var body struct {
			Status string   `json:"status"`
			Failed []string `json:"failed"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if (resp.StatusCode == http.StatusOK) != (body.Status == "ready") {
			t.Errorf("status %d with %q", resp.StatusCode, body.Status)
		}
		return resp.StatusCode, body.Failed
	}
	// Nothing has been asked yet: not known is not ready.
	if code, failed := ready(); code != http.StatusServiceUnavailable || strings.Join(failed, ",") != "password,policy,relay,state,tick" {
		t.Fatalf("before anything ran: %d %v", code, failed)
	}
	app.probe.local()
	app.probe.relay(ctx)
	if code, failed := ready(); code != http.StatusServiceUnavailable || strings.Join(failed, ",") != "state,tick" {
		t.Fatalf("before the first tick: %d %v, want 503 for state and tick", code, failed)
	}
	if err := app.m.Tick(); err != nil {
		t.Fatal(err)
	}
	if code, failed := ready(); code != http.StatusOK {
		t.Fatalf("after the first tick: %d %v", code, failed)
	}
	if _, err := os.Stat(filepath.Join(cfg.stateDir, "state.json")); err != nil {
		t.Errorf("the first tick wrote no state: %v", err)
	}

	// The state directory loses its write bit: the next write fails, and so
	// does the probe's.
	if err := os.Chmod(cfg.stateDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(cfg.stateDir, 0o750) })
	app.probe.local()
	if code, failed := ready(); code != http.StatusServiceUnavailable || strings.Join(failed, ",") != "state" {
		t.Fatalf("state directory not writable: %d %v", code, failed)
	}
	if err := app.m.Ticket(Webhook{Alerts: []Alert{alert("firing", "overlay", "slow")}}); err == nil {
		t.Error("a ticket was taken though it could not be written down")
	}
	if code, _ := ready(); code != http.StatusServiceUnavailable {
		t.Fatalf("after a failed write: %d", code)
	}
	// Writable again: the next tick writes, and says so.
	if err := os.Chmod(cfg.stateDir, 0o750); err != nil {
		t.Fatal(err)
	}
	app.probe.local()
	if err := app.m.Tick(); err != nil {
		t.Fatal(err)
	}
	if code, failed := ready(); code != http.StatusOK {
		t.Fatalf("writable again: %d %v", code, failed)
	}

	// The relay stops greeting: the probe comes back inside its own limit
	// and the mailer is not ready; the local checks never waited for it.
	h.relay.greeting.Store("")
	app.probe.relayWait = 300 * time.Millisecond
	started := time.Now()
	app.probe.relay(ctx)
	if d := time.Since(started); d > 10*time.Second {
		t.Errorf("the probe of a relay that does not answer took %s", d)
	}
	if code, failed := ready(); code != http.StatusServiceUnavailable || strings.Join(failed, ",") != "relay" {
		t.Fatalf("relay that does not greet: %d %v", code, failed)
	}
	h.relay.greeting.Store("554 no service\r\n")
	app.probe.relay(ctx)
	if code, _ := ready(); code != http.StatusServiceUnavailable {
		t.Error("a relay that refuses in its greeting counts as reachable")
	}
	h.relay.greeting.Store("220 back\r\n")
	app.probe.relay(ctx)
	if code, failed := ready(); code != http.StatusOK {
		t.Fatalf("relay back: %d %v", code, failed)
	}

	// The policy on disk no longer loads: a restart would fail on it.
	if err := os.WriteFile(cfg.policyPath, []byte("mailer: {mode: loud}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	app.probe.local()
	if code, failed := ready(); code != http.StatusServiceUnavailable || strings.Join(failed, ",") != "policy" {
		t.Fatalf("policy that does not load: %d %v", code, failed)
	}
	h.policy(t, "", "")
	// The password file is gone.
	if err := os.Remove(h.env["SMTP_PASSWORD_FILE"]); err != nil {
		t.Fatal(err)
	}
	app.probe.local()
	if code, failed := ready(); code != http.StatusServiceUnavailable || strings.Join(failed, ",") != "password" {
		t.Fatalf("no password file: %d %v", code, failed)
	}
}

// A mail the relay did not take makes the mailer not ready until one is
// taken: "answers, and could not send a mail" is what the registry's row
// for its /ready says.
func TestReadyAfterAMailTheRelayRefused(t *testing.T) {
	m, f, _, _ := newTest(t, "send", 6)
	m.ready = newReadyChecks([]string{readySend, readyState}, readySend, readyState)
	f.err = fmt.Errorf("relay says no")
	if err := page(m, alert("firing", "checkout", "fast")); err == nil {
		t.Fatal("the page was taken though the relay refused")
	}
	if got := strings.Join(m.ready.failed(), ","); got != "send" {
		t.Fatalf("failed = %q, want send", got)
	}
	f.err = nil
	if err := page(m, alert("firing", "checkout", "fast")); err != nil {
		t.Fatal(err)
	}
	if got := m.ready.failed(); len(got) != 0 {
		t.Fatalf("after a mail was taken: %v", got)
	}
}

// An address the host does not hold yet does not stop the others: it is
// tried again, and /ready is 503 until it is bound. (At boot the containers'
// gateway address is not there until Docker is.)
func TestAnAddressNotThereYetIsRetried(t *testing.T) {
	h := newHostEnv(t)
	good := freeAddr(t)
	cfg, code, _, errOut := h.load(t, "--addr", good, "--addr", "10.255.254.253:19130")
	if cfg == nil {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if l, err := net.Listen("tcp", "10.255.254.253:0"); err == nil {
		_ = l.Close()
		t.Skip("this host holds 10.255.254.253")
	} else if !isAddrNotAvail(err) {
		t.Skipf("binding an address the host does not hold fails otherwise here: %v", err)
	}
	cfg.bindRetry = 20 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app, err := newApp(ctx, cfg, h.get, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.ls.start(ctx); err != nil {
		t.Fatalf("an address not there yet stopped the start: %v", err)
	}
	defer app.ls.shutdown(time.Second)
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Get("http://" + good + "/health")
	if err != nil {
		t.Fatalf("the address that is there does not serve: %v", err)
	}
	_ = resp.Body.Close()
	if got := strings.Join(app.ready.failed(), ","); !strings.Contains(got, "listeners") {
		t.Errorf("failed = %q, want listeners among them", got)
	}
	// An address in use is not waited for: it ends the start.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	cfg2, _, _, _ := h.load(t, "--addr", l.Addr().String())
	app2, err := newApp(ctx, cfg2, h.get, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if err := app2.ls.start(ctx); err == nil {
		app2.ls.shutdown(time.Second)
		t.Error("an address in use did not stop the start")
	}
}

func isAddrNotAvail(err error) bool {
	return errors.Is(err, syscall.EADDRNOTAVAIL)
}

// 4. The boot record and the host-state file are read from host paths given
// by their existing variables.
func TestBootFilesComeFromTheirVariables(t *testing.T) {
	h := newHostEnv(t)
	h.env["BOOT_EVENTS_FILE"], h.env["HOST_STATE_FILE"] = "/var/lib/unheaded/boot-event/boots.jsonl", "/var/lib/unheaded/textfile/host_state.prom"
	cfg, code, _, errOut := h.load(t)
	if cfg == nil {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if cfg.settings.BootEventsFile != h.env["BOOT_EVENTS_FILE"] || cfg.settings.HostStateFile != h.env["HOST_STATE_FILE"] {
		t.Errorf("%q %q", cfg.settings.BootEventsFile, cfg.settings.HostStateFile)
	}
	unit := readUnit(t, "")
	for _, want := range []string{"Environment=BOOT_EVENTS_FILE=/var/lib/unheaded/boot-event/boots.jsonl", "Environment=HOST_STATE_FILE=/var/lib/unheaded/textfile/host_state.prom"} {
		if !strings.Contains(unit, want+"\n") {
			t.Errorf("the unit lacks %s", want)
		}
	}
}

func readUnit(t *testing.T, dropin string) string {
	t.Helper()
	path := "../../deploy/systemd/unheaded-alert-mailer.service"
	if dropin != "" {
		path += ".d/" + dropin
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// unitValues is every value a unit file gives a key, comments left out.
func unitValues(unit, key string) []string {
	var out []string
	for _, l := range strings.Split(unit, "\n") {
		if v, ok := strings.CutPrefix(l, key+"="); ok {
			out = append(out, v)
		}
	}
	return out
}

// 5. The unit file denies every bind but the mailer's own ports, has no
// capability, and names no port a relay listens on: DP-710's "send-only, no
// listening relay".
func TestTheUnitIsSendOnly(t *testing.T) {
	unit := readUnit(t, "")
	if got := unitValues(unit, "SocketBindDeny"); len(got) != 1 || got[0] != "any" {
		t.Errorf("SocketBindDeny = %v, want any", got)
	}
	want := []string{"tcp:" + strconv.Itoa(ports.AlertMailer), "tcp:" + strconv.Itoa(ports.AlertMailerHeartbeat), "tcp:" + strconv.Itoa(ports.AlertMailerBeat)}
	if got := unitValues(unit, "SocketBindAllow"); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("SocketBindAllow = %v, want exactly %v", got, want)
	}
	for _, key := range []string{"CapabilityBoundingSet", "AmbientCapabilities"} {
		if got := unitValues(unit, key); len(got) != 1 || got[0] != "" {
			t.Errorf("%s = %q, want it set and empty", key, got)
		}
	}
	for key, want := range map[string]string{"User": "unheaded-alert-mailer", "Group": "unheaded-alert-mailer", "NoNewPrivileges": "yes", "ProtectSystem": "strict",
		"RestrictAddressFamilies": "AF_INET AF_INET6", "ExecStart": "/usr/local/bin/alert-mailer", "StateDirectory": "unheaded/alert-mailer", "WantedBy": "multi-user.target"} {
		if got := unitValues(unit, key); len(got) != 1 || got[0] != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	// No directive of the unit or a drop-in opens a relay's port, and none
	// widens the binds.
	relayPort := regexp.MustCompile(`(^|[^0-9])(25|465|587|2525)($|[^0-9])`)
	for _, file := range []string{"", "west.conf", "west-beats.conf", "east.conf"} {
		text := readUnit(t, file)
		for _, l := range strings.Split(text, "\n") {
			if strings.HasPrefix(l, "#") || l == "" {
				continue
			}
			if strings.Contains(l, "Listen") || strings.Contains(l, "SocketBind") || strings.Contains(l, "_ADDR=") {
				if relayPort.MatchString(l) {
					t.Errorf("%s: %q names a port a relay listens on", file, l)
				}
			}
			if file != "" && (strings.HasPrefix(l, "SocketBind") || strings.HasPrefix(l, "CapabilityBoundingSet") || strings.HasPrefix(l, "AmbientCapabilities") || strings.HasPrefix(l, "User=")) {
				t.Errorf("%s: a drop-in changes %q", file, l)
			}
		}
	}
	// The program itself never listens for mail: no SMTP server in the package.
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), "_test.go") || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		src, _ := os.ReadFile(e.Name())
		if bytes.Contains(src, []byte("textproto.New")) || bytes.Contains(src, []byte("smtp.Server")) {
			t.Errorf("%s: the mailer reads SMTP from a client", e.Name())
		}
	}
}

// The unit runs the settings it is shipped with: its Environment= lines and
// each host's drop-ins are taken by the mailer's own parser, with the
// host's files where the unit names them.
func TestTheUnitsOwnSettingsAreTaken(t *testing.T) {
	for _, tc := range []struct {
		name    string
		dropins []string
		host    string
		role    string
		peer    string
		webhook int
		hb      bool
		beats   bool
	}{
		{"west, as it is moved", []string{"west.conf"}, "west", "primary", "", 2, true, false},
		{"west, once its warden beats", []string{"west.conf", "west-beats.conf"}, "west", "primary", "", 2, true, true},
		{"east", []string{"east.conf"}, "east", "standby", "west", 1, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHostEnv(t)
			f, _ := h.beats(t, tc.host, "", "")
			// The host's files, where the unit names them under a root of the test.
			root, creds := filepath.Join(h.dir, "root"), filepath.Join(h.dir, "creds")
			for _, d := range []string{creds, filepath.Join(root, "etc/unheaded/alerting"), filepath.Join(root, "etc/unheaded/logging"), filepath.Join(root, "etc/unheaded/tls/alert-mailer"), filepath.Join(root, "etc/unheaded/alert-mailer"), filepath.Join(root, "var/lib/unheaded/alert-mailer")} {
				if err := os.MkdirAll(d, 0o750); err != nil {
					t.Fatal(err)
				}
			}
			copyFile := func(from, to string, mode os.FileMode) {
				raw, err := os.ReadFile(from)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(to, raw, mode); err != nil {
					t.Fatal(err)
				}
			}
			copyFile("../../observability/alerting/policy.yaml", filepath.Join(root, "etc/unheaded/alerting/policy.yaml"), 0o644)
			copyFile("../../config/monitoring/expectations.yaml", filepath.Join(root, "etc/unheaded/expectations.yaml"), 0o644)
			copyFile("../../config/logging/sources.yaml", filepath.Join(root, "etc/unheaded/logging/sources.yaml"), 0o644)
			copyFile(h.env["UNHEADED_TLS_CA_CERT"], filepath.Join(root, "etc/unheaded/tls/ca.pem"), 0o644)
			copyFile(h.env["BEAT_TLS_CERT"], filepath.Join(root, "etc/unheaded/tls/alert-mailer/alert-mailer.pem"), 0o644)
			copyFile(h.env["BEAT_TLS_KEY_FILE"], filepath.Join(root, "etc/unheaded/alert-mailer/beat-tls.key"), 0o400)
			copyFile(h.env["SMTP_PASSWORD_FILE"], filepath.Join(creds, "smtp-password"), 0o400)
			copyFile(h.env["WEBHOOK_TOKEN_FILE"], filepath.Join(creds, "webhook-token"), 0o400)
			copyFile(h.env["WEBHOOK_TOKEN_FILE"], filepath.Join(creds, "heartbeat-token"), 0o400)
			if err := os.Rename(f.Trust, filepath.Join(root, "etc/unheaded/trust.d")); err != nil {
				t.Fatal(err)
			}
			// The environment as systemd would make it: the unit, then the
			// drop-ins, then the host's file (the relay and the people).
			env := map[string]string{}
			for _, file := range append([]string{""}, tc.dropins...) {
				for _, v := range unitValues(readUnit(t, file), "Environment") {
					k, val, _ := strings.Cut(v, "=")
					val = strings.ReplaceAll(val, "%d", creds)
					if strings.HasPrefix(val, "/etc/unheaded") || strings.HasPrefix(val, "/var/lib/unheaded") {
						val = root + val
					}
					env[k] = val
				}
			}
			for _, k := range []string{"SMTP_SMARTHOST", "SMTP_USERNAME", "ALERT_MAIL_FROM", "ALERT_MAIL_TO"} {
				env[k] = h.env[k]
			}
			var out, errOut bytes.Buffer
			cfg, code, exit := loadConfig(nil, func(k string) string { return env[k] }, time.Now, &out, &errOut)
			if exit {
				t.Fatalf("the unit's own settings are refused (exit %d): %s", code, errOut.String())
			}
			if cfg.role.host != tc.host || cfg.role.role != tc.role || cfg.role.peer != tc.peer {
				t.Errorf("role %+v, want %s %s peer %q", cfg.role, tc.role, tc.host, tc.peer)
			}
			if len(cfg.addrs) != tc.webhook || (cfg.hb != nil) != tc.hb || (cfg.beat != nil) != tc.beats {
				t.Errorf("%d webhook listeners, heartbeat %t, beats %t; want %d, %t, %t", len(cfg.addrs), cfg.hb != nil, cfg.beat != nil, tc.webhook, tc.hb, tc.beats)
			}
			if cfg.stateDir != root+"/var/lib/unheaded/alert-mailer" || cfg.policyPath != root+"/etc/unheaded/alerting/policy.yaml" {
				t.Errorf("state %q, policy %q", cfg.stateDir, cfg.policyPath)
			}
			// Every address the unit asks for is one its SocketBindAllow lets it bind.
			allowed := map[string]bool{}
			for _, v := range unitValues(readUnit(t, ""), "SocketBindAllow") {
				allowed[strings.TrimPrefix(v, "tcp:")] = true
			}
			asked := append([]string{}, cfg.addrs...)
			if cfg.hb != nil {
				asked = append(asked, cfg.hbAddr)
			}
			if cfg.beat != nil {
				asked = append(asked, cfg.beatAddrs...)
			}
			for _, a := range asked {
				if _, port, _ := net.SplitHostPort(a); !allowed[port] {
					t.Errorf("the settings ask for %s, which the unit may not bind", a)
				}
			}
			// And --check-config on the same settings holds, with no secret said.
			out.Reset()
			if code := cfg.report(func(k string) string { return env[k] }, &out, &errOut); code != 0 {
				t.Errorf("--check-config: exit %d: %s", code, errOut.String())
			}
			if strings.Contains(out.String()+errOut.String(), secretMark) {
				t.Errorf("a secret is in the output:\n%s", out.String())
			}
		})
	}
}

// Every setting has its line in the wiki page that owns the mailer, with its
// default.
func TestEverySettingIsInTheWiki(t *testing.T) {
	raw, err := os.ReadFile("../../wiki/Alerting.md")
	if err != nil {
		t.Fatal(err)
	}
	wiki := string(raw)
	for name, def := range map[string]string{
		"ALERT_MAILER_ADDR": "127.0.0.1:19130", "ALERT_MAILER_HEARTBEAT_ADDR": "127.0.0.1:19131", "ALERT_MAILER_BEAT_ADDR": "127.0.0.1:19133",
		"ALERT_MAILER_POLICY": "/etc/alert-mailer/policy.yaml", "ALERT_MAILER_STATE_DIR": "/var/lib/alert-mailer", "--in-container": "",
		"--check-config": "", "ALERT_MAILER_HOST": "", "ALERT_MAILER_ROLE": "primary", "ALERT_MAILER_PEER": "", "BEAT_HOSTS": "",
		"BEAT_TLS_CERT": "", "BEAT_TLS_KEY_FILE": "", "BEAT_CLOCK_SKEW": "5m", "BEAT_MIN_INTERVAL": "10s", "BEAT_INTERVAL": "2m", "BEAT_MAX_CONNS": "16",
		"ALERT_MAILER_PROBE_INTERVAL": "1m", "ALERT_MAILER_RELAY_PROBE_INTERVAL": "10m", "ALERT_MAILER_RELAY_PROBE_TIMEOUT": "5s",
		"ALERT_MAILER_BIND_RETRY": "15s", "SMTP_TIMEOUT": "30s", "beat.silent_after": "10m", "beat.immediate": "false", "mailer.standby_delay": "30m",
		"AUTH_ALLOW_CALLERS": "", "AUTH_TRUST_DIR": "/etc/unheaded/trust.d", "ALERT_STACK_PROJECT": "monitoring", "BEAT_MAX_CONNS_PER_SOURCE": "4",
		"beat.planned_max": "24h", "mailer.immediate_past_cap": "4", "mailer.daily_line": "when-open", "mailer.known_gaps_on": "monday", "canary.alert": "none", "canary.window_utc": "none",
		"ALERT_MAILER_REGISTRY": "unset", "ALERT_MAILER_LOG_SOURCES": "unset",
	} {
		found := false
		for _, l := range strings.Split(wiki, "\n") {
			if strings.Contains(l, "`"+name+"`") && (def == "" || strings.Contains(l, "`"+def+"`")) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("wiki/Alerting.md has no line for `%s` with its default `%s`", name, def)
		}
	}
}

// The relay's deadline is a setting, and it bounds each leg.
func TestSMTPTimeoutIsASetting(t *testing.T) {
	h := newHostEnv(t)
	if cfg, _, _, _ := h.load(t); cfg == nil || cfg.sender.timeout != 30*time.Second {
		t.Fatalf("default: %+v", cfg)
	}
	h.env["SMTP_TIMEOUT"] = "7s"
	if cfg, _, _, _ := h.load(t); cfg == nil || cfg.sender.timeout != 7*time.Second {
		t.Fatalf("SMTP_TIMEOUT=7s: %+v", cfg)
	}
	for _, bad := range []string{"0s", "soon", "10m"} {
		h.env["SMTP_TIMEOUT"] = bad
		if cfg, code, _, errOut := h.load(t); cfg != nil || code != exitConfig || !strings.Contains(errOut, "SMTP_TIMEOUT") {
			t.Errorf("SMTP_TIMEOUT=%s: exit %d, %q", bad, code, errOut)
		}
	}
	// A relay that takes the connection and says nothing costs one timeout,
	// not for ever.
	h.relay.greeting.Store("")
	s := &smtpSender{addr: h.relay.addr, host: "127.0.0.1", from: "a@example.org", to: []string{"b@example.org"}, timeout: 300 * time.Millisecond}
	started := time.Now()
	if err := s.Send(Message{Subject: "x"}); err == nil {
		t.Error("a relay that says nothing took the mail")
	}
	if d := time.Since(started); d > 10*time.Second {
		t.Errorf("Send waited %s on a relay that says nothing", d)
	}
}

// notYet makes h's beats' certificate one that is valid from tomorrow.
func notYet(t *testing.T, h *hostEnv) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(24 * time.Hour), NotAfter: time.Now().Add(48 * time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, c, c, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.env["BEAT_TLS_CERT"], pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(h.env["BEAT_TLS_KEY_FILE"]); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.env["BEAT_TLS_KEY_FILE"], pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: raw}), 0o400); err != nil {
		t.Fatal(err)
	}
}

// expired replaces the beats' certificate of h by one of the same CA kind
// that has already ended.
func expired(t *testing.T, h *hostEnv) {
	t.Helper()
	ca, err := pqtls.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	sc, err := ca.IssueCert(pqtls.CertRequest{ServiceName: "alert-mailer", TTL: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.env["BEAT_TLS_CERT"], sc.CertPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(h.env["BEAT_TLS_KEY_FILE"], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.env["BEAT_TLS_KEY_FILE"], sc.KeyPEM, 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(h.env["BEAT_TLS_KEY_FILE"], 0o400); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
}
