// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"unheaded/pkg/metrics"
	"unheaded/pkg/probenet"
)

// HTTP health probe for managed instances (S-REAL-STEEL Phase 4). LXD has no
// health check, so without one an instance's health is "unknown" for ever and
// the reconciler's restart-when-unhealthy rule never fires. A desired spec may
// carry Health {Port, Path}; Cuirass then probes http://<instance IP>:<port><path>
// each sync, where the IP is the one LXD reports for the instance and must lie
// inside Config.ProbeSubnets (the LXD bridge). No field of the spec names a
// host, the path is a plain path, redirects are not followed, proxies from
// the environment are not used, and the body is dropped after 4 KiB.

// HealthSpec is an HTTP health check on the instance itself.
type HealthSpec struct {
	Port int    `json:"port"`
	Path string `json:"path"`
}

const (
	healthProbeTimeout   = 2 * time.Second
	healthBodyLimit      = 4 << 10
	healthFailsUnhealthy = 3 // consecutive failed probes before "unhealthy"
	healthProbesAtOnce   = 8
	// healthProbesTime is the probes' share of a sync's 30 s; the rest is for
	// LXD. An instance they do not reach in it keeps its verdict.
	healthProbesTime = 15 * time.Second
)

// healthPathRe: an absolute path of unreserved characters and slashes; no
// query, fragment, percent-escape, scheme or authority.
var healthPathRe = regexp.MustCompile(`^/[A-Za-z0-9._~/-]{0,255}$`)

func (h *HealthSpec) validate() error {
	if h.Port < 1 || h.Port > 65535 {
		return fmt.Errorf("health.port %d out of range 1-65535", h.Port)
	}
	if !healthPathRe.MatchString(h.Path) {
		return fmt.Errorf("health.path %q must be an absolute path of letters, digits and ._~/- (at most 256)", h.Path)
	}
	if strings.HasPrefix(h.Path, "//") {
		return fmt.Errorf("health.path %q must not start with //", h.Path)
	}
	for _, seg := range strings.Split(h.Path, "/") {
		if seg == ".." {
			return fmt.Errorf("health.path %q must not contain a .. segment", h.Path)
		}
	}
	return nil
}

// healthProber checks one instance; nil means healthy.
type healthProber interface {
	Probe(ctx context.Context, ip string, port int, path string) error
}

type httpProber struct {
	client *http.Client
}

// newHTTPProber returns a prober with its own transport: no proxy from the
// environment, no redirects, timeout on the whole exchange.
func newHTTPProber(timeout time.Duration) *httpProber {
	return &httpProber{client: &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy:               nil, // never HTTP_PROXY: the probe goes to the instance or nowhere
			DialContext:         (&net.Dialer{Timeout: timeout}).DialContext,
			MaxIdleConns:        0,
			DisableKeepAlives:   true,
			TLSHandshakeTimeout: timeout,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (p *httpProber) Probe(ctx context.Context, ip string, port int, path string) error {
	u := url.URL{Scheme: "http", Host: net.JoinHostPort(ip, strconv.Itoa(port)), Path: path}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return err
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.CopyN(io.Discard, resp.Body, healthBodyLimit)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

// probeAddress returns ip if it is an address an instance can legitimately
// be probed at. A container chooses its own interface addresses, so one that
// reports loopback, link-local, unspecified or multicast would aim the probe
// at the host's own services, and one outside the bridge subnets at whatever
// else the host can reach (the P2P peer, another interface): refused. No
// subnets configured means the default bridge, never "anywhere".
func probeAddress(ip string, subnets []netip.Prefix) (string, error) {
	addr := net.ParseIP(ip)
	switch {
	case addr == nil:
		return "", fmt.Errorf("no usable address (%q)", ip)
	case addr.IsLoopback(), addr.IsLinkLocalUnicast(), addr.IsLinkLocalMulticast(),
		addr.IsUnspecified(), addr.IsMulticast(), addr.IsInterfaceLocalMulticast():
		return "", fmt.Errorf("address %s is not an instance address; not probing it", ip)
	}
	if len(subnets) == 0 {
		subnets, _ = probenet.ParseCSV("")
	}
	return probenet.Allowed(subnets, ip)
}

// healthRecord is one instance's probe history.
type healthRecord struct {
	fails  int
	status string // healthy, unhealthy, or "" until the first verdict
}

// healthTarget is one probe to make, and after it what came of it. ip, pid
// and check say which instance and which question the answer is about.
type healthTarget struct {
	id    string
	ip    string
	pid   int64
	check HealthSpec
	done  bool // false: the sync ran out of time first
	err   error
}

// healthTargets lists the probes of this sync: every running managed instance
// whose desired spec has a Health check. The caller holds stateManager.mu.
func (d *Daemon) healthTargets() []healthTarget {
	if d.prober == nil {
		d.prober = newHTTPProber(healthProbeTimeout)
	}
	var out []healthTarget
	for id, spec := range d.stateManager.desired {
		if actual := d.stateManager.actual[id]; spec.Health != nil && probeable(actual) {
			out = append(out, healthTarget{id: id, ip: actual.IP, pid: actual.pid, check: *spec.Health})
		}
	}
	return out
}

func probeable(a *ContainerState) bool {
	return a != nil && a.Managed && a.Status == "running"
}

// probeAll makes the probes, a few at a time, and fills in their results. It
// waits up to healthProbeTimeout for each instance that does not answer, so
// the caller must not hold stateManager.mu: every API read would wait too.
func (d *Daemon) probeAll(ctx context.Context, targets []healthTarget) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, healthProbesAtOnce)
	for i := range targets {
		slots <- struct{}{}
		wg.Add(1)
		go func(t *healthTarget) {
			defer func() { <-slots; wg.Done() }()
			if ctx.Err() != nil {
				return
			}
			ip, err := probeAddress(t.ip, d.config.ProbeSubnets)
			if err == nil {
				pctx, cancel := context.WithTimeout(ctx, healthProbeTimeout)
				err = d.prober.Probe(pctx, ip, t.check.Port, t.check.Path)
				cancel()
			}
			// A probe cut short by the sync's deadline is not the instance's fault.
			t.done, t.err = err == nil || ctx.Err() == nil, err
		}(&targets[i])
	}
	wg.Wait()
}

// recordHealth takes the results into the verdicts: one pass makes an
// instance healthy, three failures in a row unhealthy (the plan then restarts
// it, in enforce mode). The state must have been read again since the probes:
// a result about an instance that has changed meanwhile (restarted, another
// address, another check) counts for nothing, and the instance starts afresh.
// The caller holds stateManager.mu.
func (d *Daemon) recordHealth(results []healthTarget) {
	if d.health == nil {
		d.health = map[string]*healthRecord{}
	}
	for id := range d.health {
		if spec, ok := d.stateManager.desired[id]; !ok || spec.Health == nil {
			delete(d.health, id)
			d.healthGauge.DeletePartialMatch(metrics.Labels{"id": id})
		}
	}
	for id, spec := range d.stateManager.desired {
		if spec.Health != nil && !probeable(d.stateManager.actual[id]) {
			// Nothing to probe: the last verdict was about another process.
			d.resetHealth(id)
			d.healthGauge.WithLabelValues(id).Set(-1)
		}
	}
	for _, t := range results {
		spec, actual := d.stateManager.desired[t.id], d.stateManager.actual[t.id]
		if spec == nil || spec.Health == nil || !probeable(actual) {
			continue
		}
		if actual.IP != t.ip || actual.pid != t.pid || *spec.Health != t.check {
			d.log.Info().Str("id", t.id).Msg("Instance changed while it was probed; result dropped")
			d.resetHealth(t.id)
			actual.Health = "unknown"
			d.healthGauge.WithLabelValues(t.id).Set(-1)
			continue
		}
		if !t.done {
			continue // out of time for this sync: it keeps its verdict
		}
		rec := d.health[t.id]
		if rec == nil {
			rec = &healthRecord{}
			d.health[t.id] = rec
		}
		if t.err == nil {
			rec.fails, rec.status = 0, "healthy"
		} else {
			rec.fails++
			if rec.fails >= healthFailsUnhealthy {
				rec.status = "unhealthy"
			}
			d.log.Warn().Err(t.err).Str("id", t.id).Int("consecutive_failures", rec.fails).Msg("Health probe failed")
		}
		d.applyHealth(t.id, actual)
	}
}

// applyHealth overlays the recorded verdict on an instance's actual state
// (LXD itself says "unknown") and updates cuirass_container_health.
func (d *Daemon) applyHealth(id string, actual *ContainerState) {
	rec := d.health[id]
	if rec == nil || rec.status == "" {
		d.healthGauge.WithLabelValues(id).Set(-1)
		return
	}
	actual.Health = rec.status
	v := 0.0
	if rec.status == "healthy" {
		v = 1
	}
	d.healthGauge.WithLabelValues(id).Set(v)
}

// resetHealth forgets an instance's probe history after Cuirass created,
// restarted or deleted it: the new process gets three fresh chances.
func (d *Daemon) resetHealth(id string) {
	if rec := d.health[id]; rec != nil {
		rec.fails, rec.status = 0, ""
	}
}
