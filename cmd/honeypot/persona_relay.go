// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bufio"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"unheaded/pkg/metrics"
)

// The honeypot's own /metrics re-exports each persona's counters. A persona
// runs in a namespace of its own with no listener anyone should see, so it
// writes them to personaRunDir/<name>/metrics.prom; that file is the word of
// a process strangers talk to, and is read as untrusted: only the series the
// persona is expected to have, only with its own name, only finite values
// of zero or more. Anything else is dropped and counted.

const (
	relayMaxBytes = 64 << 10
	relayMaxAge   = 5 * time.Second
)

var relayLineRE = regexp.MustCompile(`^(unheaded_honeypot_[a-z_]+)\{([a-z]+="[a-z0-9_-]+"(?:,[a-z]+="[a-z0-9_-]+")*)\} ([0-9.e+]+)$`)

type relay struct {
	dir      string
	mu       sync.Mutex
	vals     map[string]map[string]float64 // persona -> series key -> value
	read     map[string]time.Time
	rejected *metrics.Counter
}

// seriesKey is a series name and its labels, in a fixed order.
func seriesKey(name string, labels map[string]string) string {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString(name)
	for _, k := range keys {
		b.WriteString("|" + k + "=" + labels[k])
	}
	return b.String()
}

// relayPersonas registers every enabled persona's series in m, each read
// from the persona's file at scrape time.
func (m *meter) relayPersonas(c Config, dir string) *relay {
	r := &relay{dir: dir, vals: map[string]map[string]float64{}, read: map[string]time.Time{},
		rejected: metrics.NewCounter("unheaded_honeypot_persona_relay_rejected_total", "Lines of a persona's metrics file the honeypot refused to re-export.", nil)}
	m.reg.MustRegister(r.rejected)
	for _, p := range c.Personas {
		if !p.on() {
			continue
		}
		name, since := p.Name, metrics.Labels{"decoy": p.Name}
		sinceKey := seriesKey(sinceName, since)
		allowed := map[string]bool{sinceKey: true}
		m.reg.MustRegister(metrics.NewFuncGauge(sinceName, helpSince, since, func() float64 { return r.value(name, sinceKey, allowed) }))
		for _, sp := range personaSeries(p) {
			key := seriesKey(sp.name, sp.labels)
			allowed[key] = true
			m.reg.MustRegister(metrics.NewFuncCounter(sp.name, sp.help, sp.labels, func() float64 { return r.value(name, key, allowed) }))
		}
	}
	return r
}

func (r *relay) value(persona, key string, allowed map[string]bool) float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if time.Since(r.read[persona]) > relayMaxAge {
		r.read[persona] = time.Now()
		r.vals[persona] = r.load(persona, allowed)
	}
	return r.vals[persona][key]
}

// load reads one persona's file. A missing or unreadable file is zeros: the
// persona is not running, or not yet.
func (r *relay) load(persona string, allowed map[string]bool) map[string]float64 {
	out := map[string]float64{}
	f, err := os.OpenFile(filepath.Join(r.dir, persona, "metrics.prom"), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) // #nosec G304 -- a fixed name under a fixed directory
	if err != nil {
		return out
	}
	defer func() { _ = f.Close() }()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		r.rejected.Inc()
		return out
	}
	sc := bufio.NewScanner(io.LimitReader(f, relayMaxBytes))
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "# HELP ") || strings.HasPrefix(line, "# TYPE ") {
			continue
		}
		m := relayLineRE.FindStringSubmatch(line)
		if m == nil {
			r.rejected.Inc()
			continue
		}
		labels := map[string]string{}
		for _, pair := range strings.Split(m[2], ",") {
			k, v, _ := strings.Cut(pair, "=")
			labels[k] = strings.Trim(v, `"`)
		}
		key := seriesKey(m[1], labels)
		v, err := strconv.ParseFloat(m[3], 64)
		if !allowed[key] || labels["decoy"] != persona || err != nil || v < 0 || math.IsInf(v, 0) || math.IsNaN(v) {
			r.rejected.Inc()
			continue
		}
		out[key] = v
	}
	return out
}
