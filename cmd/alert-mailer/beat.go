// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

// Beats (ADR-116 R3, S-MONITOR-MONITORS D1 and D6; ADR-150 "what east must
// have and run", item 4). Every beat interval a host's warden posts one
// expectations.Beat to its own host's mailer and to the other host's:
//
//	POST /v1/beat/{host}    TLS 1.3, the strict profile, the deployment CA;
//	                        Authorization: Bearer <the warden's service token>
//
// The mailer records when it last heard from each host by its own clock and
// judges silence by itself (standby.go): no Prometheus is asked, so the
// judgement stands on a host that has none and while the stack is down.
//
// A beat is hostile input. It is taken only
//   - on the beats' own listener, which serves this route and no other;
//   - with a service token (ADR-103) whose audience is this mailer on this
//     host (alert-mailer-<host>), so a token a warden minted for the other
//     host's mailer opens nothing here, and whose subject is the one identity
//     BEAT_HOSTS binds to the host of the path, so one host's warden cannot
//     speak for another;
//   - for a host BEAT_HOSTS names, with a body that names the same host and
//     no signal of another host BEAT_HOSTS names;
//   - at most MaxBeatBytes long, in the exact form expectations.Beat encodes;
//   - not sooner than BEAT_MIN_INTERVAL after the last one taken for the host,
//     but for one goodbye (Beat.Leaving);
//   - with no time ahead of this mailer's clock by more than BEAT_CLOCK_SKEW;
//   - with a boot id and sequence that move forward: a beat of an earlier
//     boot, or one not past the last sequence of this boot, is a replay.
//
// Everything else is refused with a status and counted under one fixed word
// (unheaded_beat_refused_total{reason}). Nothing a sender wrote reaches a
// label or a mail, nor a log line of this file: a host is named from this
// mailer's own settings, a state by this file's words, a time by this
// mailer's clock. Two things outside this file do log what a caller sent,
// before any token is checked: the shared auth chain writes the request's
// path (decoded, at most 512 bytes, JSON-escaped, so no line is forged) when
// it refuses, and net/http writes a line for a handshake that failed. The
// second goes through this file's errorLog: counted
// (unheaded_beat_server_errors_total) and at most one line a minute.
//
// The token is the sender's service token and not a shared one, as the old
// /heartbeat/{host} route has: a beat carries findings, and a shared secret
// over plain HTTP would let either host, or whoever read the file, write the
// other's. Off unless BEAT_HOSTS names hosts.

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	stdlog "log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"unheaded/pkg/auth"
	"unheaded/pkg/expectations"
	"unheaded/pkg/metrics"
	pqtls "unheaded/pkg/tls"
	"unheaded/pkg/wardenbeat"
)

// What the mailer holds a host to be, by its beats.
const (
	beatUnknown  = "unknown"   // no beat since this start, and the window has not passed
	beatOK       = "ok"        // beating, and its alert path is in order or not this mailer's to judge
	beatPathDown = "path-down" // beating; its own mailer has no pipeline receipt, or does not answer its warden
	beatSilent   = "silent"    // no beat for beat.silent_after
	beatAway     = "away"      // its warden said goodbye at a shutdown, under beat.planned_max ago
)

var beatStates = []string{beatUnknown, beatOK, beatPathDown, beatSilent, beatAway}

// Why a beat was refused: the values of the reason label, and no other.
const (
	refAuth      = "auth"      // no token, or one whose signature, key or lifetime does not hold
	refCaller    = "caller"    // a signed token the chain refuses: minted for another audience, or of a caller not allowed
	refHost      = "host"      // a host this mailer does not expect, or a body for another host than the path
	refSender    = "sender"    // a caller that may not speak for this host
	refRate      = "rate"      // sooner than BEAT_MIN_INTERVAL after the last one
	refSize      = "size"      // over MaxBeatBytes
	refMalformed = "malformed" // not a beat in the form Encode writes
	refForeign   = "foreign"   // names a signal of another host
	refFuture    = "future"    // carries a time ahead of this mailer's clock
	refReplay    = "replay"    // an earlier boot, or a sequence that does not move forward
)

var beatRefusals = []string{refAuth, refCaller, refHost, refSender, refRate, refSize, refMalformed, refForeign, refFuture, refReplay}

const (
	// beatBootsKept is how many earlier boot ids of a host are remembered as
	// replays.
	beatBootsKept = 32
	// beatsFileMax bounds beats.json: a host's record holds one beat.
	beatsFileMax = 4 << 20
	beatsSchema  = "unheaded.alert-mailer.beats/v1"
)

// beatConfig is the environment's part of the beats.
type beatConfig struct {
	hosts               map[string]string // watched host: the one identity that may speak for it
	order               []string          // the hosts, sorted
	self                string            // this mailer's own host
	audience            string            // what a token for this mailer is minted for
	trustDir            string
	certPEM             []byte
	keyPEM              []byte
	certFrom, certUntil time.Time          // the certificate's dates: /ready says when it has ended
	callers             *pqtls.ClientCerts // whose certificate the listener takes (ADR-168 D8)
	canary              string

	skew        time.Duration // BEAT_CLOCK_SKEW
	minInterval time.Duration // BEAT_MIN_INTERVAL
	interval    time.Duration // BEAT_INTERVAL: the wardens' own, as this mailer is told
	maxConns    int           // BEAT_MAX_CONNS
	maxPerSrc   int           // BEAT_MAX_CONNS_PER_SOURCE
}

// checkWindows holds the policy's windows to the beats' pace. A host is not
// silent before two beats are missed. And the standby's rule (standby.go)
// stands on the primary's time being over before the standby's begins by
// more than a beat takes to carry the primary's word across: half of
// mailer.standby_delay must cover one beat interval and the clock
// difference allowed between the hosts.
//
// With another mailer named the whole of the standby's rule must fit in the
// day it is about: the standby's time begins at digest_at + standby_delay
// and it may wait beat.silent_after more for the primary's word. Past
// midnight the day has turned, the standby asks about the new day, and
// nobody sends the old one's digest.
func (c *beatConfig) checkWindows(s Settings, peer string) error {
	if s.BeatSilentAfter < 2*c.interval {
		return fmt.Errorf("beat.silent_after %s is under two beat intervals (BEAT_INTERVAL %s): one late beat would read as a silent host", s.BeatSilentAfter, c.interval)
	}
	if peer == "" {
		return nil
	}
	if s.StandbyDelay/2 < c.interval+c.skew {
		return fmt.Errorf("mailer.standby_delay %s: half of it must cover a beat interval and the clock difference allowed (BEAT_INTERVAL %s + BEAT_CLOCK_SKEW %s), or the standby could write while the primary still may",
			s.StandbyDelay, c.interval, c.skew)
	}
	due := time.Duration(s.DigestH)*time.Hour + time.Duration(s.DigestM)*time.Minute
	if end := due + s.StandbyDelay + s.BeatSilentAfter; end >= 24*time.Hour {
		return fmt.Errorf("mailer.digest_at %02d:%02d with mailer.standby_delay %s and beat.silent_after %s ends at or past midnight: with two mailers the standby's time must end inside the day, or on a day the primary cannot send nobody does. Set digest_at earlier",
			s.DigestH, s.DigestM, s.StandbyDelay, s.BeatSilentAfter)
	}
	return nil
}

// certWindow is the time a certificate is valid in.
func certWindow(certPEM []byte) (notBefore, notAfter time.Time, err error) {
	block, _ := pem.Decode(certPEM)
	if block == nil {
		return notBefore, notAfter, errors.New("no PEM block")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return notBefore, notAfter, errors.New("not a certificate")
	}
	return cert.NotBefore, cert.NotAfter, nil
}

// beatAudience is what a warden mints its token for when it beats the mailer
// on host: never the bare service name, which both mailers would share.
func beatAudience(host string) string { return wardenbeat.Audience(host) }

// beatSender is the identity a bare host name in BEAT_HOSTS stands for.
func beatSender(host string) string { return wardenbeat.Identity(host) }

// beatFromEnv reads the role and the beats' settings. With BEAT_HOSTS unset
// it returns no beat config: the mailer takes no beat and judges no host.
//
//	ALERT_MAILER_HOST   this mailer's own host (needed with BEAT_HOSTS)
//	ALERT_MAILER_ROLE   primary or standby; primary when unset, and with
//	                    ALERT_MAILER_PEER it must be set
//	ALERT_MAILER_PEER   the host of the other mailer, or unset
//	BEAT_HOSTS          west,east or west=warden-west,east=warden-east
//	AUTH_ALLOW_CALLERS  must list every sender of BEAT_HOSTS
//	AUTH_TRUST_DIR      the senders' public keys (default /etc/unheaded/trust.d)
//	BEAT_TLS_CERT, BEAT_TLS_KEY_FILE   the listener's certificate and key
//	UNHEADED_TLS_CA_CERT               the CA a warden's own certificate is checked against
//	UNHEADED_TLS_MTLS_ENABLED          true (default), ask or false: whether one is required
//	UNHEADED_TLS_CLIENT_NAMES          the names it may carry; unset, any the CA signed
//	BEAT_CLOCK_SKEW (5m), BEAT_MIN_INTERVAL (10s), BEAT_INTERVAL (2m), BEAT_MAX_CONNS (16)
func beatFromEnv(getenv func(string) string) (roleConfig, *beatConfig, error) {
	get := func(k string) string { return strings.TrimSpace(getenv(k)) }
	role := roleConfig{role: expectations.RolePrimary, host: get("ALERT_MAILER_HOST"), peer: get("ALERT_MAILER_PEER")}
	switch v := get("ALERT_MAILER_ROLE"); v {
	case "":
		// With another mailer there is no default: a standby that nobody
		// named would be a second primary.
		if role.peer != "" {
			return role, nil, errors.New("ALERT_MAILER_PEER names another mailer and ALERT_MAILER_ROLE is not set: say which of the two this one is, primary or standby")
		}
	case expectations.RolePrimary, expectations.RoleStandby:
		role.role = v
	default:
		return role, nil, fmt.Errorf("ALERT_MAILER_ROLE %q: want primary or standby", v)
	}
	for k, v := range map[string]string{"ALERT_MAILER_HOST": role.host, "ALERT_MAILER_PEER": role.peer} {
		if v != "" && !heartbeatHostRE.MatchString(v) {
			return role, nil, fmt.Errorf("%s %q is not a host name (want %s)", k, v, heartbeatHostRE)
		}
	}
	raw := get("BEAT_HOSTS")
	if raw == "" {
		// Without beats there is nothing to decide by.
		if role.role == expectations.RoleStandby {
			return role, nil, errors.New("ALERT_MAILER_ROLE=standby needs BEAT_HOSTS and ALERT_MAILER_PEER: a standby decides by the beats of the primary's host")
		}
		if role.peer != "" {
			return role, nil, errors.New("ALERT_MAILER_PEER is set without BEAT_HOSTS: the other mailer is known only by its host's beats")
		}
		return role, nil, nil
	}
	c := &beatConfig{hosts: map[string]string{}, self: role.host, canary: get("AUTH_CANARY_FILE")}
	speaksFor := map[string]string{}
	for _, part := range strings.Split(raw, ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		host, sender, named := strings.Cut(part, "=")
		if !named {
			sender = beatSender(host)
		}
		switch {
		case !heartbeatHostRE.MatchString(host):
			return role, nil, fmt.Errorf("BEAT_HOSTS: %q is not a host name (want %s)", host, heartbeatHostRE)
		case !auth.ValidKeyName(sender):
			return role, nil, fmt.Errorf("BEAT_HOSTS: the sender of %s is not a key name", host)
		case c.hosts[host] != "":
			return role, nil, fmt.Errorf("BEAT_HOSTS names %s twice", host)
		case speaksFor[sender] != "":
			return role, nil, fmt.Errorf("BEAT_HOSTS: %s would speak for %s and for %s: one key for two hosts lets either write the other's beat", sender, speaksFor[sender], host)
		}
		c.hosts[host], speaksFor[sender] = sender, host
		c.order = append(c.order, host)
	}
	sort.Strings(c.order)
	switch {
	case len(c.order) == 0:
		return role, nil, errors.New("BEAT_HOSTS names no host")
	case role.host == "":
		return role, nil, errors.New("BEAT_HOSTS is set without ALERT_MAILER_HOST: the mailer must know which host is its own")
	case role.peer == role.host && role.peer != "":
		return role, nil, errors.New("ALERT_MAILER_PEER is this mailer's own host")
	case role.peer != "" && c.hosts[role.peer] == "":
		return role, nil, fmt.Errorf("ALERT_MAILER_PEER %s is not among BEAT_HOSTS: the other mailer is known only by its host's beats", role.peer)
	case role.role == expectations.RoleStandby && role.peer == "":
		return role, nil, errors.New("ALERT_MAILER_ROLE=standby needs ALERT_MAILER_PEER, the primary's host")
	case role.peer != "" && c.hosts[role.host] == "":
		// With another mailer named, the other one reads "its mailer does
		// not answer its own warden" as this mailer's word that it sent
		// nothing, and sends the day's digest too (review 2026-12-25, M2).
		// A mailer that would refuse its own warden's beats does not start.
		both := []string{role.host, role.peer}
		if role.role == expectations.RoleStandby {
			both = []string{role.peer, role.host}
		}
		return role, nil, fmt.Errorf("BEAT_HOSTS does not name %s, this mailer's own host, and ALERT_MAILER_PEER names another mailer: %s's own warden would be refused here, and the mailer on %s would read that as \"sent nothing\" and send a second digest. Set BEAT_HOSTS=%s (and warden-%s in AUTH_ALLOW_CALLERS)",
			role.host, role.host, role.peer, strings.Join(both, ","), role.host)
	}
	c.audience = beatAudience(role.host)
	allowed := map[string]bool{}
	for _, a := range strings.Split(getenv("AUTH_ALLOW_CALLERS"), ",") {
		allowed[strings.TrimSpace(a)] = true
	}
	for _, h := range c.order {
		if !allowed[c.hosts[h]] {
			return role, nil, fmt.Errorf("BEAT_HOSTS: %s speaks for %s and is not in AUTH_ALLOW_CALLERS", c.hosts[h], h)
		}
	}
	if c.trustDir = get("AUTH_TRUST_DIR"); c.trustDir == "" {
		c.trustDir = auth.DefaultTrustDir
	}
	if _, err := auth.NewTrustDir(c.trustDir); err != nil {
		return role, nil, fmt.Errorf("AUTH_TRUST_DIR: %w", err)
	}
	if own := c.hosts[role.host]; role.peer != "" && !c.hasKey(own) {
		return role, nil, fmt.Errorf("AUTH_TRUST_DIR %s holds no public key of %s, which speaks for %s, this mailer's own host: its beats would be refused here, and the mailer on %s would read that as \"sent nothing\" and send a second digest. Put %s.pub there",
			c.trustDir, own, role.host, role.peer, own)
	}
	if c.canary == "" {
		c.canary = auth.DefaultCanaryFile
	}
	certFile, keyFile := get("BEAT_TLS_CERT"), get("BEAT_TLS_KEY_FILE")
	if certFile == "" || keyFile == "" {
		return role, nil, errors.New("BEAT_HOSTS is set without BEAT_TLS_CERT and BEAT_TLS_KEY_FILE: a beat is never taken over plain HTTP")
	}
	var err error
	if c.certPEM, c.keyPEM, err = loadKeyPair(certFile, keyFile); err != nil {
		return role, nil, fmt.Errorf("BEAT_TLS_CERT, BEAT_TLS_KEY_FILE: %w", err)
	}
	if c.callers, err = pqtls.ListenerClientCertsFrom("alert-mailer-beats", getenv); err != nil {
		return role, nil, fmt.Errorf("the beats' listener takes a warden's client certificate: %w", err)
	}
	// A certificate outside its dates is a listener no warden speaks to:
	// every host would read as silent, this mailer's own among them.
	if c.certFrom, c.certUntil, err = certWindow(c.certPEM); err != nil {
		return role, nil, fmt.Errorf("BEAT_TLS_CERT %s: %w", certFile, err)
	}
	switch now := time.Now(); {
	case now.After(c.certUntil):
		return role, nil, fmt.Errorf("BEAT_TLS_CERT %s ended %s: no warden would speak to this listener. Issue a new certificate", certFile, c.certUntil.UTC().Format(time.RFC3339))
	case now.Before(c.certFrom):
		return role, nil, fmt.Errorf("BEAT_TLS_CERT %s is not valid before %s (this host's clock says %s): no warden would speak to this listener", certFile, c.certFrom.UTC().Format(time.RFC3339), now.UTC().Format(time.RFC3339))
	}
	if c.skew, err = durationFromEnv(getenv, "BEAT_CLOCK_SKEW", 5*time.Minute, 0, time.Hour); err != nil {
		return role, nil, err
	}
	if c.minInterval, err = durationFromEnv(getenv, "BEAT_MIN_INTERVAL", 10*time.Second, 0, 10*time.Minute); err != nil {
		return role, nil, err
	}
	if c.interval, err = durationFromEnv(getenv, "BEAT_INTERVAL", 2*time.Minute, 10*time.Second, time.Hour); err != nil {
		return role, nil, err
	}
	if c.minInterval >= c.interval {
		return role, nil, fmt.Errorf("BEAT_MIN_INTERVAL %s is not under BEAT_INTERVAL %s: every beat would come too soon", c.minInterval, c.interval)
	}
	c.maxConns = 16
	if v := get("BEAT_MAX_CONNS"); v != "" {
		if c.maxConns, err = strconv.Atoi(v); err != nil || c.maxConns < 1 || c.maxConns > 256 {
			return role, nil, fmt.Errorf("BEAT_MAX_CONNS %q: want 1 to 256", v)
		}
	}
	// One address may hold only a few of them: a peer that opens connections
	// and says nothing cannot shut the other host's warden out.
	c.maxPerSrc = 4
	if v := get("BEAT_MAX_CONNS_PER_SOURCE"); v != "" {
		if c.maxPerSrc, err = strconv.Atoi(v); err != nil || c.maxPerSrc < 1 || c.maxPerSrc > c.maxConns {
			return role, nil, fmt.Errorf("BEAT_MAX_CONNS_PER_SOURCE %q: want 1 to BEAT_MAX_CONNS (%d)", v, c.maxConns)
		}
	}
	if c.maxPerSrc > c.maxConns {
		c.maxPerSrc = c.maxConns
	}
	return role, c, nil
}

// hasKey reports whether the trust directory holds a key filed under name.
func (c *beatConfig) hasKey(name string) bool {
	entries, err := os.ReadDir(c.trustDir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if n, _, _ := strings.Cut(e.Name(), "."); n == name && strings.HasSuffix(e.Name(), ".pub") {
			return true
		}
	}
	return false
}

// hostBeat is what the mailer remembers of one host's beats. Every time in
// it is this mailer's clock but LastReceipt, which is shown and never judged.
type hostBeat struct {
	LastSeen    time.Time          `json:"last_seen"`              // zero: never
	BootID      string             `json:"boot_id,omitempty"`      // the boot of the last beat taken
	Seq         uint64             `json:"seq,omitempty"`          // its sequence
	OldBoots    []string           `json:"old_boots,omitempty"`    // boots before BootID: a beat of one is a replay
	Path        string             `json:"path,omitempty"`         // alert_path.state of the last beat
	PathSince   time.Time          `json:"path_since"`             // since when Path says the road is down
	LastReceipt int64              `json:"last_receipt,omitempty"` // the sender's mailer's last pipeline receipt
	Refused     int64              `json:"refused,omitempty"`      // since when the sender's mailer's relay refuses (alert_path.since)
	Owed        int                `json:"owed,omitempty"`         // mails that go at once and wait on the sender's host
	Role        string             `json:"role,omitempty"`         // what the sender's mailer last said it is
	Word        bool               `json:"word,omitempty"`         // the last beat carries its mailer's word: an answer (it names a role), or that there was none
	DigestDay   string             `json:"digest_day,omitempty"`   // the latest day the sender's mailer has dealt with; never goes back
	Open        int                `json:"open,omitempty"`         // alerts the sender's mailer holds open
	Leaving     bool               `json:"leaving,omitempty"`      // the last beat was a goodbye: the host was being shut down
	GoodbyeAt   time.Time          `json:"goodbye_at"`             // when the first goodbye in a row of this boot came
	Newest      *expectations.Beat `json:"newest,omitempty"`       // the last beat whole, for the daily line
}

// relayDown reports whether a path state says that the sender's relay does
// not take its mail, or does not answer for it.
func relayDown(state string) bool {
	return state == expectations.PathNoRelay || state == expectations.PathRelaySilent
}

// beatWindows is what a host's beats are judged by.
type beatWindows struct {
	silentAfter time.Duration // beat.silent_after
	plannedMax  time.Duration // beat.planned_max
}

func (s Settings) beatWindows() beatWindows { return beatWindows{s.BeatSilentAfter, s.BeatPlannedMax} }

// pathDown reports whether a path state says the sender's road to a mail is
// broken. Unknown is not asked yet, and says nothing.
func pathDown(state string) bool {
	return state == expectations.PathNoReceipt || state == expectations.PathNoAnswer || relayDown(state)
}

// state judges one host at now. started is when this mailer started: it
// could hear nothing before, so silence is counted from the later of the
// last beat and the start, and never from a time ahead of now (a clock that
// was set back must not make a host unhearable for as long as the step).
//
// other says that h is another host than this mailer's own: its alert path is
// judged by its beats, and it can be away. A host that was shut down in order
// says so in its last beat (expectations.Beat.Leaving) and is then away and
// not silent until plannedMax has passed, whether or not this mailer started
// since; a host that died said nothing. Mail that goes at once and waits on a
// host that is being shut down is still said.
func (h *hostBeat) state(now, started time.Time, win beatWindows, other bool) string {
	//
	// Both bounds count from the first goodbye: one a day does not keep a host
	// away for ever, and one that beats on with its goodbye for longer than a
	// silence takes is not going anywhere and is judged like any other.
	first := h.GoodbyeAt
	if first.IsZero() {
		first = h.LastSeen
	}
	if other && h.Leaving && now.Sub(first) <= win.plannedMax && h.LastSeen.Sub(first) <= win.silentAfter {
		if relayDown(h.Path) && h.Owed > 0 {
			return beatPathDown
		}
		return beatAway
	}
	since := h.LastSeen
	if started.After(since) {
		since = started
	}
	if since.After(now) {
		since = now
	}
	if now.Sub(since) > win.silentAfter {
		return beatSilent
	}
	// Inside the window. A host not heard since this start is not known to
	// be in order, whatever the last beat before the start said.
	if h.LastSeen.IsZero() || h.LastSeen.Before(started) {
		return beatUnknown
	}
	if other && pathDown(h.Path) {
		return beatPathDown
	}
	return beatOK
}

// beatView is one host as the judge sees it.
type beatView struct {
	Host         string
	State        string
	LastSeen     time.Time // zero: never
	SilentSince  time.Time // the later of the last beat and this start
	PathSince    time.Time
	Path         string
	LastReceipt  int64
	RefusedSince int64 // the sender's mailer's own word: since when its relay refuses
	Owed         int   // and how many mails that go at once wait there
	Open         int   // and how many alerts its mailer holds open
	Role         string
	Leaving      bool // the last beat was a goodbye
	Word         bool // the last beat carries the word of the host's mailer, or says the mailer gave none
	DigestDay    string
}

// Beats holds the last beat of each expected host. Its lock is its own: a
// beat is taken, and the gauges are read, while the mailer waits for its
// relay.
type Beats struct {
	cfg      *beatConfig
	win      beatWindows
	now      func() time.Time
	started  time.Time
	file     string
	accepted *metrics.CounterVec
	refused  *metrics.CounterVec
	// turnedAway: connections closed unread because their source address
	// already held BEAT_MAX_CONNS_PER_SOURCE. serverErrors: lines net/http
	// wrote about the listener (a failed handshake, a header too long).
	turnedAway   *metrics.Counter
	serverErrors *metrics.Counter
	saved        func(ok bool) // readiness: whether the last write of the file held
	noSync       bool          // tests: beats.json is written without waiting for the disk

	mu          sync.Mutex
	hosts       map[string]*hostBeat
	fileRefused bool
	refusedAt   []time.Time // when the door last refused a request, the newest last, at most refusalsKept
}

// refusalsKept is how many refusals the keeper remembers the time of.
const refusalsKept = 64

// noteRefusal counts one refused request under its reason and remembers
// when: a host that reads as silent while its beats are refused at the door
// (its clock, its key, this mailer's settings) is not a dead host, and the
// line about it says so.
func (b *Beats) noteRefusal(reason string) {
	b.refused.WithLabels(metrics.Labels{"reason": reason}).Inc()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refusedAt = append(b.refusedAt, b.now())
	if n := len(b.refusedAt); n > refusalsKept {
		b.refusedAt = b.refusedAt[n-refusalsKept:]
	}
}

// refusedSince is how many requests the door refused at or after t, as far
// as it remembers, and when the last one was.
func (b *Beats) refusedSince(t time.Time) (n int, last time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, at := range b.refusedAt {
		if !at.Before(t) {
			n++
			last = at
		}
	}
	return n, last
}

// beatsFile is beats.json.
type beatsFile struct {
	Schema string               `json:"schema"`
	Hosts  map[string]*hostBeat `json:"hosts"`
}

// newBeats loads what was remembered. A file that cannot be read as this
// program wrote it is put aside (beats.json.refused) and said: the mailer
// starts with nothing remembered, which costs the replay memory and nothing
// else, and mail does not wait for a damaged file.
func newBeats(cfg *beatConfig, win beatWindows, stateDir string, now func() time.Time) *Beats {
	b := &Beats{
		cfg: cfg, win: win, now: now, started: now(), file: filepath.Join(stateDir, "beats.json"),
		accepted: metrics.NewCounterVec("unheaded_beat_accepted_total", "Beats taken, by the host they speak for", nil, []string{"host"}),
		refused: metrics.NewCounterVec("unheaded_beat_refused_total",
			"Beats refused: auth (no token, or one that does not verify), caller (minted for another audience, or not allowed), host (not expected, or the body names another), sender (may not speak for the host), rate, size, malformed, foreign (another host's signal), future, replay", nil, []string{"reason"}),
		turnedAway: metrics.NewCounter("unheaded_beat_connections_turned_away_total",
			"Connections to the beats' listener closed unread: their source address already held BEAT_MAX_CONNS_PER_SOURCE", nil),
		serverErrors: metrics.NewCounter("unheaded_beat_server_errors_total",
			"Lines net/http wrote about the beats' listener (a handshake that failed, a header too long); at most one a minute reaches the journal", nil),
		saved: func(bool) {},
		hosts: map[string]*hostBeat{},
	}
	for _, h := range cfg.order {
		b.hosts[h] = &hostBeat{}
		b.accepted.WithLabels(metrics.Labels{"host": h})
	}
	for _, r := range beatRefusals {
		b.refused.WithLabels(metrics.Labels{"reason": r})
	}
	raw, err := readBounded(b.file, beatsFileMax)
	if errors.Is(err, os.ErrNotExist) {
		return b
	}
	var f beatsFile
	if err == nil {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err = dec.Decode(&f); err == nil && f.Schema != beatsSchema {
			err = errors.New("another schema")
		}
	}
	if err != nil {
		b.fileRefused = true
		_ = setAside(b.file, ".refused")
		log.Error().Str("file", b.file).Msg("the record of beats cannot be read and is put aside as .refused: nothing is remembered of earlier beats")
		return b
	}
	for host, h := range f.Hosts {
		if _, expected := b.hosts[host]; !expected || h == nil {
			continue // a host no longer watched
		}
		if h.Newest != nil && (h.Newest.Validate() != nil || h.Newest.Host != host) {
			h.Newest = nil
		}
		if len(h.OldBoots) > beatBootsKept {
			h.OldBoots = h.OldBoots[len(h.OldBoots)-beatBootsKept:]
		}
		if !pathKnown(h.Path) {
			h.Path = ""
		}
		if h.Role != expectations.RolePrimary && h.Role != expectations.RoleStandby {
			h.Role = ""
		}
		if _, err := time.Parse(time.DateOnly, h.DigestDay); err != nil {
			h.DigestDay = ""
		}
		b.hosts[host] = h
	}
	return b
}

func pathKnown(s string) bool {
	switch s {
	case "", expectations.PathOK, expectations.PathNoReceipt, expectations.PathNoRelay, expectations.PathRelaySilent, expectations.PathNoAnswer, expectations.PathUnknown:
		return true
	}
	return false
}

// save writes beats.json beside the mailer's state. Called with b.mu held.
func (b *Beats) save() {
	data, err := json.Marshal(beatsFile{Schema: beatsSchema, Hosts: b.hosts})
	if err == nil {
		err = replaceFile(b.file, data, 0o600, !b.noSync)
	}
	b.saved(err == nil)
	if err != nil {
		log.Error().Err(err).Msg("the record of beats was not written")
	}
}

// views is every expected host as judged at now, in the order of their names.
func (b *Beats) views(now time.Time) []beatView {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]beatView, 0, len(b.cfg.order))
	for _, host := range b.cfg.order {
		out = append(out, b.view(host, now))
	}
	return out
}

// view is one host; called with b.mu held. A host this mailer does not watch
// is unknown.
func (b *Beats) view(host string, now time.Time) beatView {
	h := b.hosts[host]
	if h == nil {
		return beatView{Host: host, State: beatUnknown}
	}
	// A last beat ahead of the clock: the clock was set back, or the record
	// is from one that ran ahead. When the host was really heard is not
	// known; it counts as heard now, so that silence runs from here and the
	// step neither raises a finding at once nor hides the host for as long
	// as the step.
	if h.LastSeen.After(now) {
		h.LastSeen = now
		h.Newest = nil // and what it found is not known to be what is there now
	}
	since := h.LastSeen
	if b.started.After(since) {
		since = b.started
	}
	// The mailer's own pipeline check speaks for its own host's alert path;
	// its warden only repeats what the mailer told it.
	return beatView{Host: host, State: h.state(now, b.started, b.win, host != b.cfg.self), LastSeen: h.LastSeen, SilentSince: since, Leaving: h.Leaving,
		PathSince: h.PathSince, Path: h.Path, LastReceipt: h.LastReceipt, RefusedSince: h.Refused, Owed: h.Owed, Open: h.Open, Role: h.Role, Word: h.Word, DigestDay: h.DigestDay}
}

// of is one host as judged at now.
func (b *Beats) of(host string, now time.Time) beatView {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.view(host, now)
}

// newest is the last beat taken for host and when, for the daily line.
func (b *Beats) newest(host string) (expectations.Beat, time.Time, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	h := b.hosts[host]
	if h == nil || h.Newest == nil {
		return expectations.Beat{}, time.Time{}, false
	}
	return *h.Newest, h.LastSeen, true
}

// tooSoon reports whether a beat for host comes before the last one taken
// is BEAT_MIN_INTERVAL old. A last-seen time ahead of now is a clock that
// was set back, not a reason to refuse for as long as the step.
func (b *Beats) tooSoon(host string, now time.Time) bool {
	h := b.hosts[host]
	return h != nil && !h.LastSeen.IsZero() && !h.LastSeen.After(now) && now.Sub(h.LastSeen) < b.cfg.minInterval
}

// take judges one body for host, whose sender is already known to be the one
// that may speak for it, and records it when it holds. It returns the status
// to answer with and, when refused, the reason.
func (b *Beats) take(host string, body io.Reader) (status int, reason string) {
	// Without Go's monotonic reading: that clock stands still while a host
	// sleeps, and a beat from before the sleep would be young after it.
	now := b.now().Round(0)
	// Read outside the lock: a sender that sends slowly holds up nobody.
	raw, err := io.ReadAll(io.LimitReader(body, expectations.MaxBeatBytes+1))
	if err != nil {
		return http.StatusBadRequest, refMalformed
	}
	if len(raw) > expectations.MaxBeatBytes {
		return http.StatusRequestEntityTooLarge, refSize
	}
	beat, err := expectations.DecodeBeat(bytes.NewReader(raw))
	if err != nil {
		return http.StatusBadRequest, refMalformed
	}
	if beat.Host != host {
		return http.StatusForbidden, refHost
	}
	for _, f := range beat.Findings {
		if b.foreign(host, f.Signal) {
			return http.StatusBadRequest, refForeign
		}
	}
	for _, s := range beat.Manual {
		if b.foreign(host, s) {
			return http.StatusBadRequest, refForeign
		}
	}
	if beatFromTheFuture(beat, now, b.cfg.skew) {
		return http.StatusBadRequest, refFuture
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	h := b.hosts[host]
	if h == nil {
		return http.StatusForbidden, refHost
	}
	// A goodbye comes when the host is stopped and not in its turn: held to
	// the pace, one shutdown in twelve would read as a death. One is taken
	// out of turn, and not a second.
	if b.tooSoon(host, now) && (!beat.Leaving || h.Leaving) {
		return http.StatusTooManyRequests, refRate
	}
	switch {
	case beat.BootID == h.BootID && beat.Sequence <= h.Seq:
		return http.StatusConflict, refReplay
	case beat.BootID != h.BootID && contains(h.OldBoots, beat.BootID):
		return http.StatusConflict, refReplay
	}
	if beat.BootID != h.BootID {
		if h.BootID != "" {
			h.OldBoots = append(h.OldBoots, h.BootID)
			if n := len(h.OldBoots); n > beatBootsKept {
				h.OldBoots = h.OldBoots[n-beatBootsKept:]
			}
		}
		h.BootID = beat.BootID
		h.Leaving = false
	}
	h.Seq = beat.Sequence
	// The mailer's own clock, never a time the sender wrote.
	h.LastSeen = now
	if down := pathDown(beat.Path.State); down && !pathDown(h.Path) {
		h.PathSince = now
	} else if !down {
		h.PathSince = time.Time{}
	}
	h.Path, h.LastReceipt, h.Refused, h.Owed, h.Open = beat.Path.State, beat.Path.LastReceipt, beat.Path.Since, beat.Path.Owed, beat.Path.Open
	switch {
	case !beat.Leaving:
		h.GoodbyeAt = time.Time{}
	case !h.Leaving:
		h.GoodbyeAt = now
	}
	h.Leaving = beat.Leaving
	// A warden that has not asked its mailer yet says "unknown" and names
	// no role: such a beat shows the host alive and says nothing of its mailer.
	h.Word = beat.Path.State == expectations.PathNoAnswer || beat.Path.Role != ""
	if beat.Path.Role != "" {
		h.Role = beat.Path.Role
	}
	if beat.DigestDay > h.DigestDay {
		h.DigestDay = beat.DigestDay
	}
	h.Newest = &beat
	b.accepted.WithLabels(metrics.Labels{"host": host}).Inc()
	b.save()
	return http.StatusNoContent, ""
}

// foreign reports whether a signal is of another host that has a warden of its
// own here. A warden also answers for hosts that have none (west for the
// Pi-hole and the devices that log to its relay: watched_by in the registry),
// and a beat that names one of theirs is no reason to call west silent. The
// daily line looks each signal up among the rows that are the sender's.
func (b *Beats) foreign(host, signal string) bool {
	of, _, _ := strings.Cut(signal, "/")
	return of != host && b.cfg.hosts[of] != ""
}

// beatFromTheFuture reports whether b carries a time ahead of now by more
// than skew. The digest day is a day as its mailer counts days: no zone's
// today begins more than a day after now.
func beatFromTheFuture(b expectations.Beat, now time.Time, skew time.Duration) bool {
	limit := now.Add(skew).Unix()
	for _, f := range b.Findings {
		if f.Since > limit {
			return true
		}
	}
	if b.Path.LastReceipt > limit || b.Path.Since > limit {
		return true
	}
	if b.DigestDay != "" {
		day, err := time.Parse(time.DateOnly, b.DigestDay)
		if err != nil || day.After(now.Add(skew+24*time.Hour)) {
			return true
		}
	}
	return false
}

// collectors is what /metrics shows of the beats: the last beat of each host
// (this start until the first one, as the heartbeat's gauge), the state the
// mailer holds each host in, and the two counters. The gauges are computed
// when read, under the beats' own lock.
func (b *Beats) collectors() []metrics.Collector {
	out := []metrics.Collector{b.accepted, b.refused, b.turnedAway, b.serverErrors,
		metrics.NewFuncGauge("unheaded_beat_state_file_refused", "1 when beats.json could not be read at this start and was put aside", nil, func() float64 {
			b.mu.Lock()
			defer b.mu.Unlock()
			if b.fileRefused {
				return 1
			}
			return 0
		})}
	for _, host := range b.cfg.order {
		out = append(out, metrics.NewFuncGauge("unheaded_beat_last_seen_timestamp_seconds",
			"Unix time of the last beat taken from each expected host's warden, by this mailer's clock (this start until the first one)",
			metrics.Labels{"host": host}, func() float64 {
				return float64(b.of(host, b.now()).SilentSince.Unix())
			}))
		for _, state := range beatStates {
			out = append(out, metrics.NewFuncGauge("unheaded_beat_state",
				"1 on the state this mailer holds each expected host in by its beats: unknown, ok, path-down, silent, away (shut down with a goodbye)",
				metrics.Labels{"host": host, "state": state}, func() float64 {
					if b.of(host, b.now()).State == state {
						return 1
					}
					return 0
				}))
		}
	}
	return out
}

// countedKey marks, in a request's context, that the beat handler has
// counted its own refusal.
type countedKey struct{}

// handler serves POST /v1/beat/{host} and nothing else, behind the service
// auth chain. answer is what the mailer tells its own host's warden; the
// other host's warden gets no body.
func (b *Beats) handler(answer func() expectations.BeatAnswer) (http.Handler, error) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/beat/{host}", func(w http.ResponseWriter, r *http.Request) {
		refuse := func(status int, reason string) {
			if c, ok := r.Context().Value(countedKey{}).(*bool); ok {
				*c = true
			}
			b.noteRefusal(reason)
			http.Error(w, http.StatusText(status), status)
		}
		host := r.PathValue("host")
		sender, expected := b.cfg.hosts[host]
		if !expected {
			refuse(http.StatusForbidden, refHost)
			return
		}
		id := auth.IdentityFromContext(r.Context())
		if id == nil || id.Extra["auth_method"] != "eddsa" || id.Subject != sender {
			refuse(http.StatusForbidden, refSender)
			return
		}
		if status, reason := b.take(host, http.MaxBytesReader(w, r.Body, expectations.MaxBeatBytes+1)); reason != "" {
			refuse(status, reason)
			return
		}
		if host != b.cfg.self {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		body, err := answer().Encode()
		if err != nil {
			// The beat is taken; the warden learns nothing new this round.
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	})
	allow := make([]string, 0, len(b.cfg.order))
	for _, h := range b.cfg.order {
		allow = append(allow, b.cfg.hosts[h])
	}
	// Service tokens and nothing else: no API key, no user token.
	cfg := auth.LoadServiceAuthConfig(b.cfg.audience).ServiceTokensOnly(b.cfg.trustDir, allow)
	cfg.CanaryFile = b.cfg.canary
	chain, err := auth.NewServiceChain(cfg, auth.ServiceRoutes{})
	if err != nil {
		return nil, err
	}
	guarded := chain(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		counted := false
		rec := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		guarded.ServeHTTP(rec, r.WithContext(context.WithValue(r.Context(), countedKey{}, &counted)))
		if counted {
			return
		}
		// Refused before the beat's own handler: by the chain.
		switch rec.status {
		case http.StatusUnauthorized:
			b.noteRefusal(refAuth)
		case http.StatusForbidden:
			b.noteRefusal(refCaller)
		}
	}), nil
}

// statusWriter remembers the status a handler answered with.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (s *statusWriter) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

// server is the beats' listener: TLS 1.3 with the strict key-exchange
// profile and this listener's own certificate (BEAT_TLS_CERT), and a
// warden that shows its own as b.cfg.callers says; no keep-alive, so one beat is
// one connection and BEAT_MAX_CONNS bounds what a flood can hold.
func (b *Beats) server(h http.Handler) (*http.Server, error) {
	tlsCfg, err := pqtls.NewServerTLSConfig(pqtls.ServerConfig{CertPEM: b.cfg.certPEM, KeyPEM: b.cfg.keyPEM})
	if err != nil {
		return nil, err
	}
	pqtls.ApplyStrict(tlsCfg)
	b.cfg.callers.Install(tlsCfg)
	srv := &http.Server{
		Handler:           h,
		TLSConfig:         tlsCfg,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       10 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	srv.SetKeepAlivesEnabled(false)
	srv.ErrorLog = stdlog.New(&errorLog{now: b.now, count: b.serverErrors.Inc, every: time.Minute}, "", 0)
	return srv, nil
}

// errorLog is where net/http writes about the beats' listener: a handshake
// that failed, a header too long. Anyone who can reach the port can make
// such a line, so each is counted and at most one in every interval is
// written, with how many were not.
type errorLog struct {
	now   func() time.Time
	count func()
	every time.Duration

	mu      sync.Mutex
	last    time.Time
	dropped int
}

func (e *errorLog) Write(p []byte) (int, error) {
	e.count()
	e.mu.Lock()
	defer e.mu.Unlock()
	if now := e.now(); e.last.IsZero() || now.Sub(e.last) >= e.every {
		line := strings.TrimSpace(string(p))
		if len(line) > 256 {
			line = line[:256]
		}
		log.Warn().Str("line", line).Int("not_written_since_last", e.dropped).Msg("beats' listener")
		e.last, e.dropped = now, 0
	} else {
		e.dropped++
	}
	return len(p), nil
}

// limitListener takes at most n connections at once; the next waits in the
// kernel's queue until one is closed. Of the n, one source address holds at
// most perSource (0: no bound): one more from it is closed unread, so a peer
// that opens connections and says nothing cannot fill the door against the
// other host's warden.
type limitListener struct {
	net.Listener
	slots      chan struct{}
	perSource  int
	turnedAway func()

	mu   sync.Mutex
	held map[string]int
}

func newLimitListener(l net.Listener, n, perSource int, turnedAway func()) net.Listener {
	return &limitListener{Listener: l, slots: make(chan struct{}, n), perSource: perSource, turnedAway: turnedAway, held: map[string]int{}}
}

func (l *limitListener) Accept() (net.Conn, error) {
	for {
		l.slots <- struct{}{}
		c, err := l.Listener.Accept()
		if err != nil {
			<-l.slots
			return nil, err
		}
		src := ""
		if ap, err := netip.ParseAddrPort(c.RemoteAddr().String()); err == nil {
			src = ap.Addr().Unmap().String()
		}
		l.mu.Lock()
		over := l.perSource > 0 && l.held[src] >= l.perSource
		if !over {
			l.held[src]++
		}
		l.mu.Unlock()
		if over {
			if l.turnedAway != nil {
				l.turnedAway()
			}
			_ = c.Close()
			<-l.slots
			continue
		}
		return &limitConn{Conn: c, release: func() {
			l.mu.Lock()
			if l.held[src]--; l.held[src] <= 0 {
				delete(l.held, src)
			}
			l.mu.Unlock()
			<-l.slots
		}}, nil
	}
}

type limitConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *limitConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}
