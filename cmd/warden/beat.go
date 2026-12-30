// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

// The beat (ADR-116 R3, S-MONITOR-MONITORS Step 133; wiki/Service-Warden.md
// "The beat"). Every --beat-interval the warden tells the mailers of --beat-to
// what its last finished cycle found. pkg/wardenbeat holds what a beat says of
// the own mailer; this file holds when one goes, and what is kept.
//
// The sender runs beside the cycles and never in one: a mailer that does not
// answer costs the sender its time and no row its look. It takes the newest
// finished cycle; one that is too old is not told, because a warden that has
// stopped looking must read as silent and not as in order.
//
// At the host's own shutdown, and not at a stop or a restart of the warden
// alone, the last thing it does is a goodbye: the own mailer is asked once
// more and the other host gets a beat with leaving: true, so that a planned
// night is not taken for a death.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"unheaded/pkg/auth"
	"unheaded/pkg/expectations"
	"unheaded/pkg/statefile"
	"unheaded/pkg/wardenbeat"
)

const (
	beatStateName   = "beat.json"
	beatStateSchema = "unheaded.warden.beat/v1"
	maxBeatState    = 4 << 10
	// maxBeatTo bounds the mailers a warden beats.
	maxBeatTo = 8
	// stoppingWait bounds the question whether the whole host is stopping: it
	// is asked before every beat and inside the unit's stop time.
	stoppingWait = 3 * time.Second
)

// runningArgv asks systemd for the state of the whole system. It answers
// "stopping" from the moment a shutdown or a reboot is queued.
var runningArgv = []string{"is-system-running"}

// beatDoc is beat.json.
type beatDoc struct {
	Schema string `json:"schema"`
	wardenbeat.Memory
}

// parseBeatTo reads --beat-to: west=127.0.0.1:19133,east=192.0.2.1:19133.
func parseBeatTo(v string) ([]wardenbeat.Target, error) {
	var out []wardenbeat.Target
	seen := map[string]bool{}
	for _, p := range splitList(v, ",") {
		host, addr, _ := strings.Cut(p, "=")
		ap, err := netip.ParseAddrPort(addr)
		if err != nil || ap.Port() == 0 || ap.Addr().IsUnspecified() || ap.Addr().IsMulticast() || ap.Addr().Zone() != "" ||
			!expectations.ValidSignal(host+"/unit/x") {
			return nil, fmt.Errorf("%q is not <host>=<address>:<port>", p)
		}
		if seen[host] {
			return nil, fmt.Errorf("%s is named twice", host)
		}
		seen[host] = true
		out = append(out, wardenbeat.Target{Host: host, Addr: addr})
	}
	if len(out) > maxBeatTo {
		return nil, fmt.Errorf("%d mailers, at most %d", len(out), maxBeatTo)
	}
	return out, nil
}

// checkBeat holds the beat's settings to each other. Nothing is sent, and
// nothing asked, while --beat-to is empty.
func (c config) checkBeat() error {
	if len(c.beatTo) == 0 {
		return nil
	}
	for _, t := range c.beatTo {
		addr := netip.MustParseAddrPort(t.Addr).Addr()
		switch {
		case t.Host == c.host && !c.local(addr):
			return fmt.Errorf("--beat-to: %s is this host, and %s is neither loopback nor in --local-addrs", t.Host, addr)
		case t.Host != c.host && c.local(addr):
			return fmt.Errorf("--beat-to: %s is another host, and %s is this one's own address", t.Host, addr)
		}
	}
	if !auth.ValidKeyName(c.beatIdentity) {
		return fmt.Errorf("--beat-identity: %q is not a key's name", c.beatIdentity)
	}
	if c.caFile == "" {
		return errors.New("--beat-to is set and --ca is not: a beat goes over TLS or not at all")
	}
	if round := 2*c.beatTimeout + c.beatAgain + time.Duration(len(c.beatTo))*c.beatTimeout + stoppingWait; round >= c.beatInterval {
		return fmt.Errorf("--beat-interval %s: a round may take %s (--beat-timeout, --beat-again), and one must end before the next begins", c.beatInterval, round)
	}
	return nil
}

// goodbyeBudget is the longest a goodbye may take: the question to systemd and
// one post to each mailer. The unit's TimeoutStopSec is longer than this and
// the health listener's own stop (TestTheUnitWaitsForAGoodbye).
func (c config) goodbyeBudget() time.Duration {
	return stoppingWait + time.Duration(len(c.beatTo))*c.beatTimeout
}

// beater sends the beats of a running warden.
type beater struct {
	sender   *wardenbeat.Sender
	log      zerolog.Logger
	now      func() time.Time
	interval time.Duration
	stale    time.Duration // a cycle that ended longer ago is not told
	skew     time.Duration // nor one that ended further ahead
	stopping func(context.Context) bool
	budget   time.Duration // of a goodbye

	mu     sync.Mutex
	latest *snapshot
	first  chan struct{} // closed with the first finished cycle

	said       map[string]string // what the journal last said of a target
	saveFailed bool
}

// newBeater makes the sender --beat-to asks for, or nil when it is empty.
func newBeater(cfg config, w *warden, stale time.Duration) (*beater, error) {
	if len(cfg.beatTo) == 0 {
		return nil, nil
	}
	pool, err := loadCA(cfg.caFile)
	if err != nil {
		return nil, err
	}
	cert, err := loadPair(cfg)
	if err != nil {
		return nil, err
	}
	client, err := wardenbeat.NewClient(cfg.beatIdentity, cfg.beatKey, pool, cert, cfg.beatTimeout)
	if err != nil {
		return nil, fmt.Errorf("--beat-key: %w", err)
	}
	s := &wardenbeat.Sender{
		Now: w.now,
		Post: func(ctx context.Context, to wardenbeat.Target, body []byte) wardenbeat.Reply {
			return client.Post(ctx, to, cfg.host, body)
		},
		Wait: func(ctx context.Context) {
			t := time.NewTimer(cfg.beatAgain)
			defer t.Stop()
			select {
			case <-t.C:
			case <-ctx.Done():
			}
		},
	}
	for _, t := range cfg.beatTo {
		if t.Host == cfg.host {
			s.Own = &t
		} else {
			s.Peers = append(s.Peers, t)
		}
	}
	if cfg.receipts != "" {
		s.Receipt = w.newestReceipt
	}
	return newBeaterWith(cfg, s, w, stale), nil
}

// newBeaterWith is newBeater with its sender given.
func newBeaterWith(cfg config, s *wardenbeat.Sender, w *warden, stale time.Duration) *beater {
	b := &beater{sender: s, log: w.log, now: w.now, interval: cfg.beatInterval, stale: stale, skew: cfg.clockSkew, budget: cfg.goodbyeBudget(),
		first: make(chan struct{}), said: map[string]string{}}
	b.stopping = func(ctx context.Context) bool {
		ctx, cancel := context.WithTimeout(ctx, stoppingWait)
		defer cancel()
		// Any state but "running" is an exit code of its own: the word counts.
		out, _ := w.systemctl(ctx, runningArgv)
		return strings.TrimSpace(string(out)) == "stopping"
	}
	s.Mem = loadBeatState(cfg.stateDir, w.log)
	s.Save = func(m wardenbeat.Memory) {
		raw, err := json.Marshal(beatDoc{Schema: beatStateSchema, Memory: m})
		if err == nil {
			err = statefile.WriteFile(filepath.Join(cfg.stateDir, beatStateName), raw, 0o600)
		}
		if err != nil && !b.saveFailed {
			b.log.Error().Err(err).Msg("the beat's own record cannot be written: the beat goes all the same")
		}
		b.saveFailed = err != nil
	}
	return b
}

// loadBeatState reads beat.json. A file that is none is no memory: the
// sequence then begins from the clock, and the digest day from the receipts.
func loadBeatState(dir string, log zerolog.Logger) wardenbeat.Memory {
	raw, _, err := readCapped(dir, beatStateName, maxBeatState)
	if errors.Is(err, fs.ErrNotExist) {
		return wardenbeat.Memory{}
	}
	var doc beatDoc
	if err == nil {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		err = dec.Decode(&doc)
	}
	// A sequence past any clock would never be passed again.
	if err != nil || doc.Schema != beatStateSchema || doc.Seq > 1<<53 ||
		(doc.Role != "" && doc.Role != expectations.RolePrimary && doc.Role != expectations.RoleStandby) {
		log.Error().Str("file", beatStateName).Msg("the beat's own record is not one and is not used: what the mailer said before this start is not known")
		return wardenbeat.Memory{}
	}
	return doc.Memory
}

// newestReceipt is the last day the own mailer has a receipt for, or "": the
// file is another account's, so it is read under its bound and in its time. A
// receipt of a day to come was written under a clock that was wrong; it does
// not hide the newer ones after it.
func (w *warden) newestReceipt() string {
	file := w.cfg.receipts
	raw, ok := bounded(context.Background(), w, "receipts", func() []byte {
		raw, _, err := w.readText(filepath.Dir(file), filepath.Base(file), expectations.MaxReceiptsBytes)
		if err != nil {
			return nil
		}
		return raw
	})
	if !ok {
		return ""
	}
	newest, now := "", w.now()
	receipts, _ := expectations.ParseReceipts(raw)
	for _, r := range receipts {
		if wardenbeat.Plausible(r.Day, now) {
			newest = max(newest, r.Day)
		}
	}
	return newest
}

// Tell hands over a finished cycle. It never waits.
func (b *beater) Tell(s snapshot) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.latest == nil {
		close(b.first)
	}
	b.latest = &s
}

// newest is the last finished cycle, and whether it may be told: one that is
// too old may not, but in a goodbye, which is about the host going and not
// about what was found.
func (b *beater) newest(leaving bool) (snapshot, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.latest == nil {
		return snapshot{}, false
	}
	return *b.latest, leaving || recent(time.Unix(b.latest.Ended, 0), b.now(), b.stale, b.skew)
}

// run sends a beat after the first finished cycle and one an interval after
// that, until ctx ends.
func (b *beater) run(ctx context.Context) {
	select {
	case <-b.first:
	case <-ctx.Done():
		return
	}
	t := time.NewTicker(b.interval)
	defer t.Stop()
	for {
		b.beat(ctx, b.stopping(ctx))
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// beat sends one round of what the last cycle found, and says which hosts'
// mailers took it.
func (b *beater) beat(ctx context.Context, leaving bool) (taken []string) {
	s, ok := b.newest(leaving)
	if !ok {
		b.say("cycle", "stale", func(e *zerolog.Event) { e.Msg("no beat: no cycle has finished, or the last one is too old to be told") })
		return nil
	}
	b.say("cycle", "", nil)
	results, err := b.sender.Round(ctx, s.beat(), leaving)
	if err != nil {
		b.say("form", "bad", func(e *zerolog.Event) { e.Err(err).Msg("no beat: what the cycle found makes none") })
		return nil
	}
	b.say("form", "", nil)
	for _, r := range results {
		switch r.Reply.Outcome {
		case wardenbeat.Canceled:
		case wardenbeat.Taken:
			taken = append(taken, r.Target.Host)
			b.say(r.Target.Host, "", func(e *zerolog.Event) { e.Str("mailer", r.Target.Host).Msg("beats are taken again") })
		default:
			b.say(r.Target.Host, r.Reply.Why, func(e *zerolog.Event) {
				e.Str("mailer", r.Target.Host).Str("reason", r.Reply.Why).Bool("own", r.Own).Msg("the beat was not taken")
			})
		}
	}
	return taken
}

// say writes one line when what is wrong with a thing changes, and none while
// it stays as it is. An empty word is "in order".
func (b *beater) say(what, word string, line func(*zerolog.Event)) {
	was := b.said[what]
	if was == word {
		return
	}
	b.said[what] = word
	switch {
	case word != "":
		line(b.log.Warn())
	case line != nil:
		line(b.log.Info())
	}
}

// goodbye is the last beat of a host that is being shut down. A warden that is
// only stopped or restarted sends none: its silence is a silence.
func (b *beater) goodbye() {
	ctx, cancel := context.WithTimeout(context.Background(), b.budget)
	defer cancel()
	if !b.stopping(ctx) {
		return
	}
	b.log.Info().Strs("taken_by", b.beat(ctx, true)).Msg("the host is being shut down: said goodbye")
}
