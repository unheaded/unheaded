// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const tableJSON = `{"nftables": [{"metainfo": {"version": "1.1.6", "json_schema_version": 1}},
 {"table": {"family": "inet", "name": "unheaded_watch", "handle": 4}},
 {"counter": {"family": "inet", "name": "peer_in", "table": "unheaded_watch", "handle": 1, "packets": 12, "bytes": 3400}},
 {"counter": {"family": "inet", "name": "unexpected_out", "table": "unheaded_watch", "handle": 2, "packets": 1, "bytes": 60}},
 {"counter": {"family": "inet", "name": "window_apt_out", "table": "unheaded_watch", "handle": 3, "packets": 0, "bytes": 0}},
 {"counter": {"family": "inet", "name": "evil\"}", "table": "unheaded_watch", "handle": 3, "packets": 5, "bytes": 5}},
 {"counter": {"family": "inet", "name": "peer_in", "table": "other", "handle": 1, "packets": 99, "bytes": 99}},
 {"chain": {"family": "inet", "table": "unheaded_watch", "name": "input", "handle": 9}},
 {"set": {"family": "inet", "name": "window_apt_v4", "table": "unheaded_watch", "type": ["ipv4_addr", "inet_proto", "inet_service"], "handle": 5, "flags": ["interval", "timeout"],
   "elem": [{"elem": {"val": {"concat": [{"prefix": {"addr": "0.0.0.0", "len": 0}}, "tcp", 80]}, "timeout": 1800, "expires": 1700}},
            {"elem": {"val": {"concat": [{"prefix": {"addr": "0.0.0.0", "len": 0}}, "tcp", 443]}, "timeout": 1800, "expires": 1790}}]}},
 {"set": {"family": "inet", "name": "window_apt_v6", "table": "unheaded_watch", "type": ["ipv6_addr", "inet_proto", "inet_service"], "handle": 6}},
 {"set": {"family": "inet", "name": "window_fwupd_v4", "table": "unheaded_watch", "type": ["ipv4_addr", "inet_proto", "inet_service"], "handle": 7}}]}`

func cfg(t *testing.T) Config {
	t.Helper()
	c, err := Load(shipped)
	if err != nil {
		t.Fatal(err)
	}
	c.Textfile = filepath.Join(t.TempDir(), "watch.prom")
	return c
}

func TestParseTable(t *testing.T) {
	s, err := parseTable([]byte(tableJSON))
	if err != nil {
		t.Fatal(err)
	}
	if c := s.counters["peer_in"]; c.Packets != 12 || c.Bytes != 3400 || len(s.counters) != 3 {
		t.Fatalf("%+v", s.counters)
	}
	if s.left["apt"] != 1790*time.Second || s.left["fwupd"] != 0 {
		t.Fatalf("%+v", s.left)
	}
	for name, j := range map[string]string{"empty": "", "not json": "hello", "no table": `{"nftables":[]}`, "another table": `{"nftables":[{"table":{"name":"unheaded","family":"inet"}}]}`, "another family": `{"nftables":[{"table":{"name":"unheaded_watch","family":"ip"}}]}`,
		"negative": strings.Replace(tableJSON, `"packets": 12`, `"packets": -12`, 1),
		"trailing": tableJSON + "x"} {
		if _, err := parseTable([]byte(j)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := parseTable(bytes.Repeat([]byte(" "), maxJSON+1)); err == nil {
		t.Error("huge: accepted")
	}
}

type fakeNft struct {
	out   []byte
	err   error
	stdin []string
	argv  [][]string
}

func (f *fakeNft) run(_ context.Context, stdin string, argv ...string) ([]byte, error) {
	f.stdin = append(f.stdin, stdin)
	f.argv = append(f.argv, argv)
	return f.out, f.err
}

func sampled(t *testing.T, c Config, f *fakeNft) string {
	t.Helper()
	if err := sampleOnce(context.Background(), c, f.run, &epoch{}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(c.Textfile)
	if err != nil {
		t.Fatal(err)
	}
	ents, _ := os.ReadDir(filepath.Dir(c.Textfile))
	if len(ents) != 1 {
		t.Fatalf("left a temporary file: %v", ents)
	}
	return string(b)
}

func TestSample(t *testing.T) {
	c := cfg(t)
	s := sampled(t, c, &fakeNft{out: []byte(tableJSON)})
	for _, want := range []string{
		`unheaded_watch_packets_total{class="peer",direction="in"} 12`,
		`unheaded_watch_bytes_total{class="peer",direction="in"} 3400`,
		`unheaded_watch_packets_total{class="unexpected_out",direction="out"} 1`,
		`unheaded_watch_packets_total{class="window:apt",direction="out"} 0`,
		`unheaded_watch_window_open{window="apt"} 1`,
		`unheaded_watch_window_open{window="fwupd"} 0`,
		`unheaded_watch_table_present 1`, `unheaded_watch_sample_ok 1`,
		`unheaded_watch_mode{mode="learn"} 1`, `unheaded_watch_mode{mode="alert"} 0`,
	} {
		if !strings.Contains(s, want+"\n") {
			t.Errorf("missing %s:\n%s", want, s)
		}
	}
	if strings.Contains(s, "evil") {
		t.Fatal("an unknown counter was published")
	}
	if i, _ := os.Stat(c.Textfile); i.Mode().Perm() != 0o644 {
		t.Fatalf("%v", i.Mode())
	}
}

// T8: a missing table says so, at once; a failure that is not a missing
// table claims neither.
func TestSampleBlind(t *testing.T) {
	c := cfg(t)
	s := sampled(t, c, &fakeNft{out: []byte("Error: No such file or directory\nlist table inet unheaded_watch\n"), err: errors.New("exit status 1")})
	if !strings.Contains(s, "unheaded_watch_table_present 0\n") || !strings.Contains(s, "unheaded_watch_sample_ok 1\n") || strings.Contains(s, "packets_total{") {
		t.Fatal(s)
	}
	for _, f := range []*fakeNft{{out: []byte("Error: Operation not permitted"), err: errors.New("exit status 1")}, {out: []byte("{")}} {
		s = sampled(t, c, f)
		if !strings.Contains(s, "unheaded_watch_sample_ok 0\n") || strings.Contains(s, "table_present 0") || strings.Contains(s, "table_present 1") {
			t.Fatal(s)
		}
	}
}

func TestOpenWindow(t *testing.T) {
	c := cfg(t)
	f := &fakeNft{out: []byte(strings.Replace(tableJSON, `"expires": 1790`, `"expires": 60`, 1))}
	f.out = []byte(strings.Replace(string(f.out), `"expires": 1700`, `"expires": 60`, 1))
	d, err := openWindow(context.Background(), c, f.run, "apt", 0)
	if err != nil || d != 10*time.Minute {
		t.Fatalf("%v %v", d, err)
	}
	if len(f.argv) != 2 || strings.Join(f.argv[1], " ") != "-f -" {
		t.Fatalf("%v", f.argv)
	}
	tx := f.stdin[1]
	want := "flush set inet unheaded_watch window_apt_v4\nflush set inet unheaded_watch window_apt_v6\n" +
		"add element inet unheaded_watch window_apt_v4 { 0.0.0.0/0 . tcp . 80 timeout 600s, 0.0.0.0/0 . tcp . 443 timeout 600s, 192.168.13.2 . tcp . 18888 timeout 600s }\n" +
		"add element inet unheaded_watch window_apt_v6 { ::/0 . tcp . 80 timeout 600s, ::/0 . tcp . 443 timeout 600s }\n"
	if tx != want {
		t.Fatalf("%s\nwant\n%s", tx, want)
	}
	// The cap holds whatever is asked for.
	if d, err := openWindow(context.Background(), c, f.run, "apt", 10*time.Hour); err != nil || d != 2*time.Hour || !strings.Contains(f.stdin[3], "timeout 7200s") {
		t.Fatalf("%v %v", d, err)
	}
	// One opened for longer by hand is not cut short by apt's hook.
	g := &fakeNft{out: []byte(strings.ReplaceAll(tableJSON, `"expires": 1790`, `"expires": 7000`))}
	if d, err := openWindow(context.Background(), c, g.run, "apt", 0); err != nil || d != 7000*time.Second || len(g.argv) != 1 {
		t.Fatalf("%v %v %v", d, err, g.argv)
	}
	if _, err := openWindow(context.Background(), c, f.run, "nope", 0); !errors.Is(err, errNoWindow) {
		t.Fatal(err)
	}
	if _, err := openWindow(context.Background(), c, f.run, "apt", -time.Minute); err == nil {
		t.Fatal("a negative time")
	}
}

func TestCloseWindow(t *testing.T) {
	c := cfg(t)
	f := &fakeNft{}
	if err := closeWindow(context.Background(), c, f.run, "apt"); err != nil || f.stdin[0] != "flush set inet unheaded_watch window_apt_v4\nflush set inet unheaded_watch window_apt_v6\n" {
		t.Fatalf("%v %q", err, f.stdin)
	}
	if err := closeWindow(context.Background(), c, f.run, "apt; delete table"); !errors.Is(err, errNoWindow) {
		t.Fatal(err)
	}
}

func TestRunCommands(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"check", "-config", shipped}, &out, &errb); code != 0 || !strings.Contains(out.String(), "3 peers, 5 profiles, 2 windows") {
		t.Fatalf("%d %s %s", code, out.String(), errb.String())
	}
	out.Reset()
	if code := run([]string{"render", "-config", shipped, "-honeypot", shippedHoneypot}, &out, &errb); code != 0 || !strings.Contains(out.String(), "decoy_in return") {
		t.Fatalf("%d %s", code, errb.String())
	}
	for _, args := range [][]string{{}, {"frobnicate"}, {"check", "-config", "/nonexistent"}, {"open"}, {"open", "-config", shipped, "nope"}, {"open", "-config", shipped, "apt", "soon"},
		{"close", "-config", shipped}, {"render", "-config", shipped, "-honeypot", "/nonexistent"}, {"check", "extra"}} {
		if code := run(args, &out, &errb); code != 2 {
			t.Errorf("%v: exit %d", args, code)
		}
	}
}

func TestSampleLoopAndErrors(t *testing.T) {
	c := cfg(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var errb bytes.Buffer
	if err := sample(ctx, c, (&fakeNft{out: []byte(tableJSON)}).run, &errb); err != nil || errb.Len() != 0 {
		t.Fatalf("%v %s", err, errb.String())
	}
	c.Textfile = "/nonexistent/watch.prom"
	if err := sample(ctx, c, (&fakeNft{out: []byte(tableJSON)}).run, &errb); err != nil || !strings.Contains(errb.String(), "sample:") {
		t.Fatalf("%v %s", err, errb.String())
	}
	bad := &fakeNft{out: []byte("Error: x"), err: errors.New("exit status 1")}
	if _, err := openWindow(context.Background(), c, bad.run, "apt", 0); err == nil {
		t.Fatal("opened without a table")
	}
	if err := closeWindow(context.Background(), c, bad.run, "apt"); err == nil {
		t.Fatal("closed without a table")
	}
	if _, err := realNft(ctx, "", "--version"); err == nil {
		t.Fatal("ran after its context ended")
	}
}

func FuzzParseNftJSON(f *testing.F) {
	f.Add([]byte(tableJSON))
	f.Add([]byte(`{"nftables":[{"table":{"name":"unheaded_watch","family":"inet"}},{"set":{"name":"window_a_v4","table":"unheaded_watch","elem":[1,"x",{"elem":{"expires":1e99}}]}}]}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		s, err := parseTable(b)
		if err != nil {
			return
		}
		for n := range s.counters {
			if _, _, ok := classOf(n); !ok {
				t.Fatalf("counter %q", n)
			}
		}
		for n, d := range s.left {
			if !nameRE.MatchString(n) || d < 0 || d > 25*time.Hour {
				t.Fatalf("window %q %v", n, d)
			}
		}
	})
}

// The counters count since the table was loaded, or since this program, which
// cannot know more, started: one time while neither changes.
func TestCountingSince(t *testing.T) {
	var e epoch
	at := func(s int64) time.Time { return time.Unix(s, 0) }
	for i, step := range []struct {
		handle uint64
		now    int64
		want   int64
	}{{37, 100, 100}, {37, 110, 100}, {38, 120, 120}, {38, 130, 120}, {37, 140, 140}} {
		if e.see(step.handle, at(step.now)); e.since != at(step.want) {
			t.Errorf("step %d: since %d, want %d", i, e.since.Unix(), step.want)
		}
	}
	c := cfg(t)
	e = epoch{handle: 4, since: at(500)} // the handle in tableJSON
	f := &fakeNft{out: []byte(tableJSON)}
	read := func() string {
		t.Helper()
		if err := sampleOnce(t.Context(), c, f.run, &e); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(c.Textfile)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if s := read(); !strings.Contains(s, "\nunheaded_watch_counting_since_seconds 500\n") {
		t.Errorf("%s", s)
	}
	// Nothing read: nothing is said of the counters, and the time stays.
	out := f.out
	f.out, f.err = nil, errors.New("nft broke")
	if s := read(); strings.Contains(s, "counting_since") || e.since != at(500) {
		t.Errorf("%v %s", e.since, s)
	}
	f.out, f.err = out, nil
	if read(); e.since != at(500) {
		t.Errorf("one failed sample began a new count: %v", e.since)
	}
}

// Through the loop itself: every sample of one run over one table says the
// same time, and the first says the run's.
func TestSamplesShareOneEpoch(t *testing.T) {
	c := cfg(t)
	c.Every = 5 * time.Millisecond
	var said []string
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	start := time.Now().Unix()
	run := func(context.Context, string, ...string) ([]byte, error) {
		if b, err := os.ReadFile(c.Textfile); err == nil {
			for l := range strings.Lines(string(b)) {
				if strings.HasPrefix(l, "unheaded_watch_counting_since_seconds ") {
					said = append(said, strings.Fields(l)[1])
				}
			}
		}
		if time.Now().Unix() > start+1 { // the clock has moved since the first
			cancel()
		}
		return []byte(tableJSON), nil
	}
	if err := sample(ctx, c, run, io.Discard); err != nil {
		t.Fatal(err)
	}
	if len(said) < 2 || said[0] != said[len(said)-1] {
		t.Fatalf("%d samples, the first says %v and the last %v", len(said), said[:1], said[len(said)-1:])
	}
	if n, err := strconv.ParseInt(said[0], 10, 64); err != nil || n < start || n > start+1 {
		t.Errorf("since %s, started %d (%v)", said[0], start, err)
	}
}
