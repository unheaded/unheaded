// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	nftPath    = "/usr/sbin/nft"
	nftTimeout = 5 * time.Second
	maxJSON    = 4 << 20
)

// nft runs nft with text on its stdin and returns what it printed.
type nft func(ctx context.Context, stdin string, argv ...string) ([]byte, error)

// capped keeps the first max bytes written to it. The buffer is a field, not
// embedded: an embedded one lends its ReadFrom, io.Copy (which os/exec fills
// an output writer with) prefers that to Write, and the cap is never asked.
type capped struct {
	buf bytes.Buffer
	max int
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.max - c.buf.Len(); room > 0 {
		c.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (c *capped) Bytes() []byte { return c.buf.Bytes() }

func realNft(ctx context.Context, stdin string, argv ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, nftTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, nftPath, argv...) // #nosec G204 -- a fixed program; argv is fixed words, table text goes over stdin
	cmd.Env = []string{"LC_ALL=C"}
	cmd.Stdin = strings.NewReader(stdin)
	out := &capped{max: maxJSON + 1}
	cmd.Stdout, cmd.Stderr = out, out
	err := cmd.Run()
	return out.Bytes(), err
}

type counter struct{ Packets, Bytes uint64 }

// state is the table as the kernel has it.
type state struct {
	counters map[string]counter
	handle   uint64                   // the kernel's number for this loading of the table
	left     map[string]time.Duration // per window, the longest element's time left
}

// parseTable reads `nft -j list table inet unheaded_watch`.
func parseTable(b []byte) (state, error) {
	if len(b) > maxJSON {
		return state{}, errors.New("nft printed too much")
	}
	var doc struct {
		Nftables []struct {
			Table *struct {
				Family, Name string
				Handle       uint64
			} `json:"table"`
			Counter *struct {
				Name, Table    string
				Packets, Bytes uint64
			} `json:"counter"`
			Set *struct {
				Name, Table string
				Elem        []json.RawMessage
			} `json:"set"`
		} `json:"nftables"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(&doc); err != nil {
		return state{}, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return state{}, errors.New("text after the JSON")
	}
	s := state{counters: map[string]counter{}, left: map[string]time.Duration{}}
	seen := false
	for _, o := range doc.Nftables {
		switch {
		case o.Table != nil:
			if o.Table.Name == table && o.Table.Family == "inet" {
				seen, s.handle = true, o.Table.Handle
			}
		case o.Counter != nil && o.Counter.Table == table:
			if _, _, ok := classOf(o.Counter.Name); ok {
				s.counters[o.Counter.Name] = counter{o.Counter.Packets, o.Counter.Bytes}
			}
		case o.Set != nil && o.Set.Table == table:
			name, ok := strings.CutPrefix(o.Set.Name, "window_")
			if !ok || len(name) < 4 {
				continue
			}
			name = name[:len(name)-3] // _v4, _v6
			if !nameRE.MatchString(name) {
				continue
			}
			s.left[name] = max(s.left[name], 0)
			for _, e := range o.Set.Elem {
				var el struct {
					Elem struct {
						Expires int64 `json:"expires"`
					} `json:"elem"`
				}
				if json.Unmarshal(e, &el) == nil && el.Elem.Expires > 0 && el.Elem.Expires <= 24*3600 {
					s.left[name] = max(s.left[name], time.Duration(el.Elem.Expires)*time.Second)
				}
			}
		}
	}
	if !seen {
		return state{}, errors.New("no table in nft's answer")
	}
	return s, nil
}

var errNoTable = errors.New("the table is not loaded")

func readTable(ctx context.Context, run nft) (state, error) {
	b, err := run(ctx, "", "-j", "list", "table", "inet", table)
	if err != nil {
		if bytes.Contains(b, []byte("No such file or directory")) {
			return state{}, errNoTable
		}
		return state{}, fmt.Errorf("nft: %w", err)
	}
	return parseTable(b)
}

// epoch is since when this program knows the table's counters to count: a
// table loaded anew, or this program started anew, begins another. The
// alerts use it to tell an old count after a monitoring gap from the same
// count reached again (monitoring/prometheus/rules/tripwire.yml).
type epoch struct {
	handle uint64
	since  time.Time
}

func (e *epoch) see(handle uint64, now time.Time) {
	if e.since.IsZero() || e.handle != handle {
		e.handle, e.since = handle, now
	}
}

// sampleOnce writes the textfile: the counters, or that they cannot be read.
func sampleOnce(ctx context.Context, c Config, run nft, e *epoch) error {
	s, err := readTable(ctx, run)
	if err == nil {
		e.see(s.handle, time.Now())
	}
	return writeFile(c.Textfile, text2prom(c, s, e.since, err))
}

func text2prom(c Config, s state, since time.Time, err error) string {
	var b strings.Builder
	family := func(name, typ, help string) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, typ)
	}
	if err == nil {
		names := make([]string, 0, len(s.counters))
		for n := range s.counters {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, f := range []struct {
			name, help string
			val        func(counter) uint64
		}{
			{"unheaded_watch_packets_total", "First packets of flows, per class (and later packets, class established).", func(c counter) uint64 { return c.Packets }},
			{"unheaded_watch_bytes_total", "Bytes of those packets.", func(c counter) uint64 { return c.Bytes }},
		} {
			family(f.name, "counter", f.help)
			for _, n := range names {
				class, dir, _ := classOf(n)
				fmt.Fprintf(&b, "%s{class=%q,direction=%q} %d\n", f.name, class, dir, f.val(s.counters[n]))
			}
		}
		family("unheaded_watch_counting_since_seconds", "gauge", "Since when the counters are known to count: the table's loading or the sampler's start, unix seconds.")
		fmt.Fprintf(&b, "unheaded_watch_counting_since_seconds %d\n", since.Unix())
		family("unheaded_watch_window_open", "gauge", "1 while a window is open.")
		for _, w := range c.Windows {
			fmt.Fprintf(&b, "unheaded_watch_window_open{window=%q} %d\n", w.Name, b2i(s.left[w.Name] > 0))
		}
	}
	// A failure to ask says nothing about the table.
	if err == nil || errors.Is(err, errNoTable) {
		family("unheaded_watch_table_present", "gauge", "1 when the watch's nft table is loaded.")
		fmt.Fprintf(&b, "unheaded_watch_table_present %d\n", b2i(err == nil))
	}
	family("unheaded_watch_sample_ok", "gauge", "1 when the last sample got an answer.")
	fmt.Fprintf(&b, "unheaded_watch_sample_ok %d\n", b2i(err == nil || errors.Is(err, errNoTable)))
	family("unheaded_watch_mode", "gauge", "1 for the mode in force.")
	for _, m := range []string{"learn", "alert"} {
		fmt.Fprintf(&b, "unheaded_watch_mode{mode=%q} %d\n", m, b2i(c.Mode == m))
	}
	return b.String()
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// writeFile replaces path in one step.
func writeFile(path, s string) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".watch.prom.")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // gone after the rename
	if _, err := tmp.WriteString(s); err != nil {
		return errors.Join(err, tmp.Close())
	}
	if err := tmp.Chmod(0o644); err != nil {
		return errors.Join(err, tmp.Close())
	}
	if err := tmp.Sync(); err != nil {
		return errors.Join(err, tmp.Close())
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// sample samples until ctx ends. A failed write is said and tried again.
func sample(ctx context.Context, c Config, run nft, stderr io.Writer) error {
	t := time.NewTicker(c.Every)
	defer t.Stop()
	last := ""
	var e epoch
	for {
		msg := ""
		if err := sampleOnce(ctx, c, run, &e); err != nil {
			msg = err.Error()
		}
		if msg != last && msg != "" {
			_, _ = fmt.Fprintln(stderr, "unheaded-watch: sample:", msg)
		}
		last = msg
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}
