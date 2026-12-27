// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/expectations"
	"unheaded/pkg/metrics"
)

// FuzzBeat drives the beats' listener (the one route of alert-mailer both
// hosts' wardens reach) with an arbitrary method, host path segment, token,
// and body. Invariants: no panic; a beat is taken only as POST, for an
// expected host, with that host's own warden's token for this mailer, and a
// body that is that host's beat in the form Encode writes, names no signal of
// the other host and has no time ahead of the clock; nothing else moves a last-seen time, counts as taken
// or makes a series; and no body over the bound is read whole.
// S-MONITOR-MONITORS Step 124: go test ./cmd/alert-mailer/ -run '^$' -fuzz '^FuzzBeat$' -fuzztime 60s
func FuzzBeat(f *testing.F) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	good := func(host string, change func(*expectations.Beat)) []byte {
		b := expectations.Beat{Host: host, BootID: beatBootA, Sequence: 3, Checked: 212, Missing: 1,
			Findings: []expectations.BeatFinding{{Signal: host + "/unit/unheaded-tyrin", Since: now.Unix() - 600}},
			Path:     expectations.AlertPath{State: expectations.PathOK, LastReceipt: now.Unix() - 60, Role: expectations.RolePrimary}, DigestDay: "2026-12-25"}
		if change != nil {
			change(&b)
		}
		raw, err := b.Encode()
		if err != nil {
			f.Fatal(err)
		}
		return raw
	}
	// token: 0 none, 1 west's warden, 2 east's warden, 3 west's warden for the
	// other mailer, 4 the fuzzer's own text.
	f.Add("POST", "west", uint8(1), "", good("west", nil))
	f.Add("POST", "east", uint8(2), "", good("east", nil))
	f.Add("POST", "west", uint8(2), "", good("west", nil))
	f.Add("POST", "west", uint8(3), "", good("west", nil))
	f.Add("POST", "west", uint8(0), "", good("west", nil))
	f.Add("POST", "west", uint8(4), "Bearer x.y.z", good("west", nil))
	f.Add("GET", "west", uint8(1), "", good("west", nil))
	f.Add("POST", "north", uint8(1), "", good("north", nil))
	f.Add("POST", "west", uint8(1), "", good("east", nil))
	f.Add("POST", "../v1/alerts/page", uint8(1), "", []byte(`{"version":"4","alerts":[]}`))
	f.Add("POST", "west%0d%0aSubject: x", uint8(1), "", good("west", nil))
	f.Add("POST", "west", uint8(1), "", append(good("west", nil), bytes.Repeat([]byte(" "), 64<<10)...))
	f.Add("POST", "west", uint8(1), "", bytes.Repeat([]byte(`{"host":`), 4096))
	f.Add("POST", "west", uint8(1), "", good("west", func(b *expectations.Beat) { b.Findings[0].Since = now.Unix() + 86400 }))
	f.Add("POST", "west", uint8(1), "", good("west", func(b *expectations.Beat) { b.Findings[0].Signal = "east/unit/unheaded-tyrin" }))
	f.Add("POST", "west", uint8(1), "", good("west", func(b *expectations.Beat) { b.Findings[0].Signal = "pihole/log-source/dns" }))
	f.Add("POST", "west", uint8(1), "", good("west", func(b *expectations.Beat) { b.DigestDay = "2027-01-09" }))
	f.Add("POST", "west", uint8(1), "", []byte(strings.Replace(string(good("west", nil)), `{"host"`, `{"note":"x","host"`, 1)))

	b, h, fix, c := beatHandlerForTest(f)
	c.t = now
	// The minters are made here: the fixture reports to f, which the fuzz
	// function may not call. A minter renews its token before it ends.
	west, east := fix.Minter("warden-west"), fix.Minter("warden-east")
	f.Fuzz(func(t *testing.T, method, host string, tokenKind uint8, tokenText string, body []byte) {
		tokens := map[uint8]string{}
		for kind, mint := range map[uint8]func() (string, error){
			1: func() (string, error) { return west.AuthorizationHeader(beatAudience("west")) },
			2: func() (string, error) { return east.AuthorizationHeader(beatAudience("west")) },
			3: func() (string, error) { return west.AuthorizationHeader(beatAudience("east")) },
		} {
			tok, err := mint()
			if err != nil {
				t.Fatal(err)
			}
			tokens[kind] = tok
		}
		// A keeper with nothing remembered: no replay and no rate to meet.
		b.mu.Lock()
		for name := range b.hosts {
			b.hosts[name] = &hostBeat{}
		}
		b.mu.Unlock()
		accepted := func() float64 {
			return b.accepted.WithLabels(metrics.Labels{"host": "west"}).Value() + b.accepted.WithLabels(metrics.Labels{"host": "east"}).Value()
		}
		before := accepted()

		counted := &countingReader{r: bytes.NewReader(body)}
		req, err := http.NewRequest(method, "https://alert-mailer/v1/beat/"+url.PathEscape(host), io.NopCloser(counted))
		if err != nil {
			return // not a request a client could send
		}
		kind := tokenKind % 5
		switch kind {
		case 0:
		case 4:
			req.Header.Set("Authorization", tokenText)
		default:
			req.Header.Set("Authorization", tokens[kind])
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		beat, decodeErr := expectations.DecodeBeat(bytes.NewReader(body))
		ours := decodeErr == nil && beat.Host == host && !beatFromTheFuture(beat, now, 5*time.Minute)
		// A host with no warden (the Pi-hole) is another's to report; a host
		// with one speaks for itself.
		other := map[string]string{"west": "east/", "east": "west/"}[host]
		for _, fd := range beat.Findings {
			ours = ours && !strings.HasPrefix(fd.Signal, other)
		}
		for _, s := range beat.Manual {
			ours = ours && !strings.HasPrefix(s, other)
		}
		ok := method == http.MethodPost && ((host == "west" && kind == 1) || (host == "east" && kind == 2)) && ours
		if taken := rec.Code/100 == 2; taken != ok {
			t.Fatalf("%s %q token %d: status %d, want taken=%t (decode: %v)", method, host, kind, rec.Code, ok, decodeErr)
		}
		if got := accepted() - before; (got == 1) != ok || got > 1 {
			t.Fatalf("%v beats counted as taken, want taken=%t", got, ok)
		}
		for _, name := range []string{"west", "east"} {
			moved := !b.of(name, now).LastSeen.IsZero()
			if moved && (!ok || name != host) {
				t.Fatalf("a request for %q moved %s's last-seen time (status %d)", host, name, rec.Code)
			}
		}
		if len(body) > expectations.MaxBeatBytes+2 && counted.n >= len(body) {
			t.Fatalf("a body of %d bytes was read whole", len(body))
		}
		var buf strings.Builder
		for _, col := range b.collectors() {
			if err := col.Write(&buf); err != nil {
				t.Fatal(err)
			}
		}
		if n := strings.Count(buf.String(), "unheaded_beat_state{"); n != 2*len(beatStates) {
			t.Fatalf("%d state series, want %d (a request made one)", n, 2*len(beatStates))
		}
		if n := strings.Count(buf.String(), "unheaded_beat_refused_total{"); n != len(beatRefusals) {
			t.Fatalf("%d refusal series, want %d (a request made one)", n, len(beatRefusals))
		}
	})
}
