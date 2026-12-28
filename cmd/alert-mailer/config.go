// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

// What the mailer runs as: its flags, its environment and the policy, read
// once and checked whole before anything is bound or sent. --check-config
// stops there and prints it (report), so a host can be asked what a unit
// would do before the unit exists.
//
// The same binary runs in the compose stack and as a host unit
// (deploy/systemd/unheaded-alert-mailer.service). The difference is where it
// may listen. On a host every listener is on an address the settings name,
// and each must be loopback or private: the unspecified address would put
// the webhooks on every interface the host has. In a container the network
// namespace is the container's own and the publish line of the compose file
// decides who reaches it, so --in-container allows the unspecified address
// (the image's entry point gives the flag).

import (
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"unheaded/pkg/auth"
	"unheaded/pkg/cmdline"
	"unheaded/pkg/expectations"
	"unheaded/pkg/ports"
	"unheaded/pkg/wotansig"
)

// The bounds of a secret file and of a certificate chain read at the start.
const (
	secretFileMax = 64 << 10
	certFileMax   = 1 << 20
)

// exitConfig is the status for a setting, a policy or a credential file that
// does not hold: no restart mends it (the unit's RestartPreventExitStatus).
const exitConfig = 2

// addrList is a flag given more than once, or once with commas.
type addrList []string

func (a *addrList) String() string { return strings.Join(*a, ",") }

func (a *addrList) Set(v string) error {
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			*a = append(*a, p)
		}
	}
	return nil
}

// runConfig is everything main needs.
type runConfig struct {
	policyPath  string
	stateDir    string
	addrs       []string // the webhook listeners
	hbAddr      string   // the old heartbeat's listener (used with HEARTBEAT_HOSTS)
	beatAddrs   []string // the beats' listeners (used with BEAT_HOSTS)
	inContainer bool
	checkOnly   bool

	settings   Settings
	sender     *smtpSender // nil: no relay settings (dry-run only)
	webhookSum *[32]byte   // nil: the /v1/ routes are open
	hb         *Heartbeats // nil: HEARTBEAT_HOSTS unset
	role       roleConfig
	beat       *beatConfig // nil: BEAT_HOSTS unset
	wotan      bool        // WOTAN_ADDR set: alerts.critical is published
	registry   registryFiles

	probeEvery      time.Duration // the local readiness checks
	relayProbeEvery time.Duration // one connection to the relay
	relayProbeWait  time.Duration
	bindRetry       time.Duration // an address the host does not hold yet
}

// roleConfig is who this mailer is among the hosts (standby.go).
type roleConfig struct {
	role string // expectations.RolePrimary or RoleStandby
	host string // this mailer's own host, "" when it takes no beats
	peer string // the host of the other mailer, "" when there is none
}

// spec is the program for --help, --version and --man.
var spec = cmdline.Spec{
	Name:    "alert-mailer",
	Purpose: "Send alert mail for Alertmanager page and ticket routes; the only mailer in the Kingdom (ADR-100).",
	Examples: []string{
		"alert-mailer --policy observability/alerting/policy.yaml",
		"alert-mailer --addr 127.0.0.1:19130 --addr 172.17.0.1:19130 --check-config",
	},
	Details: "Every flag has a variable (ALERT_MAILER_ADDR, ALERT_MAILER_HEARTBEAT_ADDR, ALERT_MAILER_BEAT_ADDR, ALERT_MAILER_POLICY, " +
		"ALERT_MAILER_STATE_DIR); a flag wins. The relay comes from the environment: SMTP_SMARTHOST, SMTP_USERNAME, SMTP_PASSWORD_FILE, " +
		"ALERT_MAIL_FROM, ALERT_MAIL_TO. Every setting: wiki/Alerting.md. Exit 2: a setting, the policy or a credential file does not hold.",
}

// loadConfig reads the flags, the environment and the policy. exit is true
// when the process should end with code: after --help or --version (0), or
// after one line on stderr about what does not hold (2).
func loadConfig(args []string, getenv func(string) string, now func() time.Time, stdout, stderr io.Writer) (cfg *runConfig, code int, exit bool) {
	fs := flag.NewFlagSet("alert-mailer", flag.ContinueOnError)
	var addrs addrList
	fs.Var(&addrs, "addr", "listen address of the webhooks, host:port; may be given more than once (default 127.0.0.1:19130; :19130 with --in-container)")
	policy := fs.String("policy", "", "observability/alerting/policy.yaml (default /etc/alert-mailer/policy.yaml)")
	stateDir := fs.String("state-dir", "", "where state.json and beats.json live (default /var/lib/alert-mailer)")
	hbAddr := fs.String("heartbeat-addr", "", "listen address of POST /heartbeat/{host}, used only when HEARTBEAT_HOSTS is set (default 127.0.0.1:19131; :19131 with --in-container)")
	var beatAddrs addrList
	fs.Var(&beatAddrs, "beat-addr", "listen address of POST /v1/beat/{host} over TLS, used only when BEAT_HOSTS is set; may be given more than once (default 127.0.0.1:19133)")
	inContainer := fs.Bool("in-container", false, "the network namespace is a container's own: the unspecified address may be bound")
	check := fs.Bool("check-config", false, "load the policy, the settings and every credential file, print what would run, bind and send nothing; exit 0 or 2")
	if code, exit := cmdline.ParseSet(fs, spec, args, stdout, stderr); exit {
		return nil, code, true
	}
	fail := func(err error) (*runConfig, int, bool) {
		// One line, whatever was joined.
		fmt.Fprintf(stderr, "alert-mailer: %s\n", strings.ReplaceAll(err.Error(), "\n", "; "))
		return nil, exitConfig, true
	}
	pick := func(flagValue, env, def string) string {
		if flagValue != "" {
			return flagValue
		}
		if v := strings.TrimSpace(getenv(env)); v != "" {
			return v
		}
		return def
	}
	anyAddr := ""
	if *inContainer {
		anyAddr = ":"
	} else {
		anyAddr = "127.0.0.1:"
	}
	cfg = &runConfig{
		policyPath:  pick(*policy, "ALERT_MAILER_POLICY", "/etc/alert-mailer/policy.yaml"),
		stateDir:    pick(*stateDir, "ALERT_MAILER_STATE_DIR", "/var/lib/alert-mailer"),
		hbAddr:      pick(*hbAddr, "ALERT_MAILER_HEARTBEAT_ADDR", anyAddr+strconv.Itoa(ports.AlertMailerHeartbeat)),
		beatAddrs:   beatAddrs,
		inContainer: *inContainer,
		checkOnly:   *check,
		addrs:       addrs,
	}
	if len(cfg.addrs) == 0 {
		var fromEnv addrList
		_ = fromEnv.Set(getenv("ALERT_MAILER_ADDR"))
		cfg.addrs = fromEnv
	}
	if len(cfg.addrs) == 0 {
		cfg.addrs = []string{anyAddr + strconv.Itoa(ports.AlertMailer)}
	}
	if len(cfg.beatAddrs) == 0 {
		var fromEnv addrList
		_ = fromEnv.Set(getenv("ALERT_MAILER_BEAT_ADDR"))
		cfg.beatAddrs = fromEnv
	}
	if len(cfg.beatAddrs) == 0 {
		// Never the unspecified address, in a container either: a beat's
		// listener is on an address somebody chose.
		cfg.beatAddrs = []string{"127.0.0.1:" + strconv.Itoa(ports.AlertMailerBeat)}
	}

	var err error
	if cfg.settings, err = loadSettings(cfg.policyPath); err != nil {
		return fail(fmt.Errorf("alert policy: %w", err))
	}
	if err := bootFilesFromEnv(&cfg.settings, getenv); err != nil {
		return fail(err)
	}
	// A deadline that is none is refused in every mode, never replaced.
	if _, err := durationFromEnv(getenv, "SMTP_TIMEOUT", 30*time.Second, time.Second, 2*time.Minute); err != nil {
		return fail(err)
	}
	smtpCfg, smtpErr := smtpFromEnv(getenv)
	switch {
	case cfg.settings.Mode == "send" && smtpErr != nil:
		return fail(fmt.Errorf("mode send needs the relay settings: %w", smtpErr))
	case smtpErr == nil:
		cfg.sender = smtpCfg
	}
	if cfg.webhookSum, err = webhookTokenFromEnv(getenv); err != nil {
		return fail(fmt.Errorf("WEBHOOK_TOKEN_FILE: %w", err))
	}
	if cfg.hb, err = heartbeatFromEnv(getenv, now); err != nil {
		return fail(fmt.Errorf("heartbeat: %w", err))
	}
	if cfg.role, cfg.beat, err = beatFromEnv(getenv); err != nil {
		return fail(err)
	}
	if cfg.beat != nil {
		if err := cfg.beat.checkWindows(cfg.settings, cfg.role.peer); err != nil {
			return fail(err)
		}
	}
	if cfg.registry, err = registryFromEnv(getenv); err != nil {
		return fail(err)
	}
	cfg.wotan = strings.TrimSpace(getenv("WOTAN_ADDR")) != ""
	for _, d := range []struct {
		env      string
		into     *time.Duration
		def      time.Duration
		min, max time.Duration
	}{
		{"ALERT_MAILER_PROBE_INTERVAL", &cfg.probeEvery, time.Minute, 5 * time.Second, 30 * time.Minute},
		{"ALERT_MAILER_RELAY_PROBE_INTERVAL", &cfg.relayProbeEvery, 10 * time.Minute, time.Minute, 6 * time.Hour},
		{"ALERT_MAILER_RELAY_PROBE_TIMEOUT", &cfg.relayProbeWait, 5 * time.Second, time.Second, 30 * time.Second},
		{"ALERT_MAILER_BIND_RETRY", &cfg.bindRetry, 15 * time.Second, time.Second, 10 * time.Minute},
	} {
		if *d.into, err = durationFromEnv(getenv, d.env, d.def, d.min, d.max); err != nil {
			return fail(err)
		}
	}
	if err := cfg.checkListeners(); err != nil {
		return fail(err)
	}
	return cfg, 0, false
}

// durationFromEnv reads a duration setting; unset is def, and a value that
// is no duration inside its bounds is an error that names it, never def.
func durationFromEnv(getenv func(string) string, env string, def, lo, hi time.Duration) (time.Duration, error) {
	v := strings.TrimSpace(getenv(env))
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < lo || d > hi {
		return 0, fmt.Errorf("%s %q: want a duration from %s to %s", env, v, lo, hi)
	}
	return d, nil
}

// checkListenAddr holds one listen address to the rule of this file's
// header: a literal address with a port, loopback or private; the
// unspecified address only in a container.
func checkListenAddr(what, addr string, inContainer bool) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%s address %q: want host:port", what, addr)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("%s address %q: want a port from 1 to 65535", what, addr)
	}
	unspecified := host == ""
	var ip netip.Addr
	if !unspecified {
		if ip, err = netip.ParseAddr(host); err != nil || ip.Zone() != "" {
			return fmt.Errorf("%s address %q: want a literal address without a zone, not a name", what, addr)
		}
		ip = ip.Unmap()
		unspecified = ip.IsUnspecified()
	}
	switch {
	case unspecified && inContainer:
		return nil
	case unspecified:
		return fmt.Errorf("%s address %q binds every interface of the host: name the addresses (loopback, the containers' gateway, the link to the other host)", what, addr)
	case ip.IsLoopback() || ip.IsPrivate():
		return nil
	}
	return fmt.Errorf("%s address %q is neither loopback nor a private address: the mailer does not listen on a public one", what, addr)
}

// loopbackAddr reports whether a checked listen address is loopback.
func loopbackAddr(addr string) bool {
	host, _, _ := net.SplitHostPort(addr)
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}

// checkListeners holds every listener that will be started to
// checkListenAddr, refuses one address given twice, and refuses the webhooks
// on an address of the host that is not loopback while they carry no token:
// whoever reaches that address could page, ticket and mark the pipeline seen.
func (c *runConfig) checkListeners() error {
	seen := map[string]string{}
	one := func(what, addr string) error {
		if err := checkListenAddr(what, addr, c.inContainer); err != nil {
			return err
		}
		if prev, dup := seen[addr]; dup {
			return fmt.Errorf("%s address %q is also the %s address", what, addr, prev)
		}
		seen[addr] = what
		return nil
	}
	for _, a := range c.addrs {
		if err := one("webhook", a); err != nil {
			return err
		}
		if c.webhookSum == nil && !c.inContainer && !loopbackAddr(a) {
			return fmt.Errorf("webhook address %q is not loopback and WEBHOOK_TOKEN_FILE is not set: the /v1/ routes would be open to that network", a)
		}
	}
	if c.hb != nil {
		if err := one("heartbeat", c.hbAddr); err != nil {
			return err
		}
	}
	if c.beat != nil {
		for _, a := range c.beatAddrs {
			if err := one("beat", a); err != nil {
				return err
			}
		}
	}
	return nil
}

// mailSender is the relay as the Mailer takes it: nil with no relay settings.
func (c *runConfig) mailSender() Sender {
	if c.sender == nil {
		return nil
	}
	return c.sender
}

// listenerCount is how many sockets a start would bind.
func (c *runConfig) listenerCount() int {
	n := len(c.addrs)
	if c.hb != nil {
		n++
	}
	if c.beat != nil {
		n += len(c.beatAddrs)
	}
	return n
}

// report is --check-config: what would run, with no secret in it. Every
// credential file a start would read is read here as the start reads it, and
// more strictly where the start leaves a file for later (the relay's
// password is read at each send). It returns 0, or 2 with what does not hold
// on stderr.
func (c *runConfig) report(getenv func(string) string, stdout, stderr io.Writer) int {
	var bad []string
	for _, k := range c.settings.Unread {
		bad = append(bad, fmt.Sprintf("%s: %s is no key of the policy: misspelt, or of a newer version", c.policyPath, k))
	}
	relay := "not configured"
	if c.sender != nil {
		relay = "configured"
	}
	fmt.Fprintf(stdout, "mode %s, relay %s, %d listeners\n", c.settings.Mode, relay, c.listenerCount())
	fmt.Fprintf(stdout, "policy %s: delivery %s, digest at %02d:%02d %s, at most %d a day and %d an hour\n", c.policyPath, deliveryWord(c.settings),
		c.settings.DigestH, c.settings.DigestM, c.settings.Loc, c.settings.MaxPerDay, c.settings.MaxPerHour)
	if c.sender != nil {
		login := "no login"
		if c.sender.user != "" {
			login = "a login, its password from " + c.sender.passFile
			if err := checkSecretFile(c.sender.passFile, 1); err != nil {
				bad = append(bad, "SMTP_PASSWORD_FILE: "+err.Error())
			}
		}
		fmt.Fprintf(stdout, "relay %s, STARTTLS %t, %s, %d recipient(s), each leg %s at most\n", c.sender.addr, c.sender.startTLS, login, len(c.sender.to), c.sender.timeout)
	}
	gate := "open: WEBHOOK_TOKEN_FILE is not set"
	if c.webhookSum != nil {
		gate = "behind the webhook token"
	}
	fmt.Fprintf(stdout, "webhooks on %s, %s\n", strings.Join(c.addrs, ", "), gate)
	if c.hb != nil {
		fmt.Fprintf(stdout, "heartbeat on %s for %s, behind the heartbeat token\n", c.hbAddr, strings.Join(c.hb.names(), ", "))
	} else {
		fmt.Fprintln(stdout, "heartbeat off: HEARTBEAT_HOSTS is not set")
	}
	if c.beat != nil {
		var who []string
		for _, h := range c.beat.order {
			who = append(who, h+" ("+c.beat.hosts[h]+")")
		}
		fmt.Fprintf(stdout, "beats on %s over TLS (strict profile) from %s, audience %s; silent after %s\n", strings.Join(c.beatAddrs, ", "), strings.Join(who, ", "), c.beat.audience, c.settings.BeatSilentAfter)
		for _, h := range c.beat.order {
			if !c.beat.hasKey(c.beat.hosts[h]) {
				bad = append(bad, fmt.Sprintf("AUTH_TRUST_DIR %s holds no key of %s: no beat of %s would be taken", c.beat.trustDir, c.beat.hosts[h], h))
			}
		}
	} else {
		fmt.Fprintln(stdout, "beats off: BEAT_HOSTS is not set")
	}
	if c.role.host != "" || c.role.peer != "" || c.role.role != expectations.RolePrimary {
		peer := "no other mailer"
		if c.role.peer != "" {
			peer = "the other mailer on " + c.role.peer
		}
		fmt.Fprintf(stdout, "role %s on %s, %s; a standby's digest waits %s, an alert path gone is mailed at once: %t\n", c.role.role, c.role.host, peer, c.settings.StandbyDelay, c.settings.BeatImmediate)
	}
	line := "in a digest that goes anyway"
	if c.settings.DailyLine == lineAlways {
		line = "every day"
	}
	named := "names nothing: ALERT_MAILER_REGISTRY is not set"
	if c.registry.registry != "" {
		named = "names what is missing from " + c.registry.registry
		if f, err := c.registry.load(); err != nil {
			bad = append(bad, "ALERT_MAILER_REGISTRY: "+strings.ReplaceAll(err.Error(), "\n", "; "))
		} else if c.beat != nil {
			for _, h := range c.beat.order {
				if len(f.WatchedFrom(h)) == 0 {
					bad = append(bad, fmt.Sprintf("ALERT_MAILER_REGISTRY: %s holds no signal of %s, which BEAT_HOSTS names", c.registry.registry, h))
				}
			}
		}
	}
	fmt.Fprintf(stdout, "daily line %s; it %s\n", line, named)
	if c.settings.Canary != "" {
		fmt.Fprintf(stdout, "delivery canary %s, due %02d:%02d to %02d:%02d UTC\n", c.settings.Canary,
			int(c.settings.CanaryFrom.Hours()), int(c.settings.CanaryFrom.Minutes())%60, int(c.settings.CanaryUntil.Hours()), int(c.settings.CanaryUntil.Minutes())%60)
	}
	if c.wotan {
		fmt.Fprintln(stdout, "alerts.critical published on Wotan")
		// The two keys a start would load; no client is made here.
		keyFile := strings.TrimSpace(getenv("AUTH_KEY_FILE"))
		if keyFile == "" {
			keyFile = filepath.Join(auth.DefaultKeyDir, "alert-mailer.key")
		}
		if _, _, err := auth.LoadPrivateKey(keyFile); err != nil {
			bad = append(bad, "AUTH_KEY_FILE: "+err.Error())
		}
		if p := strings.TrimSpace(getenv("ALERTS_SIGNING_KEY_FILE")); p == "" {
			bad = append(bad, "ALERTS_SIGNING_KEY_FILE is not set: alerts.critical would be refused, never sent unsigned")
		} else if _, err := wotansig.LoadSignerFile(p); err != nil {
			bad = append(bad, "ALERTS_SIGNING_KEY_FILE: "+err.Error())
		}
	}
	switch st, err := statFile(c.stateDir); {
	case errors.Is(err, os.ErrNotExist):
		fmt.Fprintf(stdout, "state %s: not there yet (the unit's StateDirectory= makes it)\n", c.stateDir)
	case err != nil:
		bad = append(bad, "state directory: "+err.Error())
	case !st.IsDir():
		bad = append(bad, "state directory "+c.stateDir+" is not a directory")
	default:
		fmt.Fprintf(stdout, "state %s\n", c.stateDir)
		if _, err := NewMailer(c.settings, c.mailSender(), c.stateDir, time.Now); err != nil {
			bad = append(bad, "state: "+err.Error())
		}
	}
	if len(bad) > 0 {
		sort.Strings(bad)
		for _, b := range bad {
			fmt.Fprintf(stderr, "alert-mailer: %s\n", b)
		}
		return exitConfig
	}
	return 0
}

func deliveryWord(s Settings) string {
	if s.digestOnly() {
		return "digest"
	}
	return "immediate"
}

// checkSecretFile is the token files' rule for a file a start does not read
// itself: there, not readable by others, at least min bytes.
func checkSecretFile(path string, min int) error {
	st, err := statFile(path)
	if err != nil {
		return err
	}
	if st.Mode().Perm()&0o007 != 0 {
		return fmt.Errorf("%s is readable by others (mode %o): chmod 0400", path, st.Mode().Perm())
	}
	data, err := readBounded(path, secretFileMax)
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(data))) < min {
		return fmt.Errorf("%s holds fewer than %d bytes", path, min)
	}
	return nil
}

// loadKeyPair reads a certificate and its key; the key file must not be
// readable by group or others.
func loadKeyPair(certFile, keyFile string) (certPEM, keyPEM []byte, err error) {
	st, err := statFile(keyFile)
	if err != nil {
		return nil, nil, err
	}
	if st.Mode().Perm()&0o077 != 0 {
		return nil, nil, fmt.Errorf("%s is readable by group or others (mode %o): chmod 0400", keyFile, st.Mode().Perm())
	}
	if certPEM, err = readBounded(certFile, certFileMax); err != nil {
		return nil, nil, err
	}
	if keyPEM, err = readBounded(keyFile, secretFileMax); err != nil {
		return nil, nil, err
	}
	if _, err := tls.X509KeyPair(certPEM, keyPEM); err != nil {
		return nil, nil, errors.New("the certificate and the key are not a pair")
	}
	return certPEM, keyPEM, nil
}
