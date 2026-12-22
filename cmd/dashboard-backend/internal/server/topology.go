// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package server

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"unheaded/cmd/dashboard-backend/internal/logsource"
	"unheaded/pkg/discovery"
	"unheaded/pkg/httputil"
)

// GET /api/v1/topology (ADR-076 as re-scoped 2026-10-27): hosts, services and
// which service is on which host, from the two sources that amendment names
// and no other:
//
//   - the log store: which unit has logged on which host in the last window
//     (one read of unheaded_logs.logs as the dashboard's read-only user; no
//     view or other object is made in ClickHouse, and no line is read);
//   - pkg/discovery's live registry, when this dashboard holds one
//     (DASHBOARD_NAMES_NETWORKS): what services announce of themselves.
//
// The hosts of DASHBOARD_HOSTS name the hosts. Nothing is stored: an answer
// is kept in memory for the cache period, so that no caller makes the log
// store work more than once in it. Each source says its state in the answer;
// one that is off or down empties its part and never fails the other.
const topologyPath = "/api/v1/topology"

// The settings (wiki/Service-Dashboard-Backend.md).
const (
	EnvTopologyWindow = "DASHBOARD_TOPOLOGY_WINDOW"
	EnvTopologyMax    = "DASHBOARD_TOPOLOGY_MAX"
	EnvTopologyCache  = "DASHBOARD_TOPOLOGY_CACHE"

	// topologyLabelMax is the most bytes of a name in the answer: a journal
	// field and an announcement are text somebody else wrote.
	topologyLabelMax = 128
	// topologyBackstop ends a read of a store that ignores its own limits
	// (ClickHouse's profile ends a statement at 5 s, the reader at 8 s).
	topologyBackstop = 10 * time.Second
)

type topologySettings struct {
	// Window is how far back a unit's log lines count as "it runs there".
	Window time.Duration
	// Max is the most rows taken from each source.
	Max int
	// Cache is how long an answer is kept.
	Cache time.Duration
}

func defaultTopologySettings() topologySettings {
	return topologySettings{Window: 15 * time.Minute, Max: 500, Cache: 15 * time.Second}
}

// topologySettingsFromEnv reads the three keys. A value that does not parse,
// or is out of its range, is an error.
func topologySettingsFromEnv() (topologySettings, error) {
	s := defaultTopologySettings()
	for _, d := range []struct {
		key      string
		to       *time.Duration
		min, max time.Duration
	}{
		{EnvTopologyWindow, &s.Window, time.Minute, 24 * time.Hour},
		{EnvTopologyCache, &s.Cache, time.Second, 10 * time.Minute},
	} {
		v := os.Getenv(d.key)
		if v == "" {
			continue
		}
		got, err := time.ParseDuration(v)
		if err != nil || got < d.min || got > d.max {
			return topologySettings{}, fmt.Errorf("%s=%q: want a duration from %s to %s", d.key, v, d.min, d.max)
		}
		*d.to = got
	}
	if v := os.Getenv(EnvTopologyMax); v != "" {
		// One row more is asked for, to know that there were more.
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > logsource.MaxPlacements-1 {
			return topologySettings{}, fmt.Errorf("%s=%q: want a number from 1 to %d", EnvTopologyMax, v, logsource.MaxPlacements-1)
		}
		s.Max = n
	}
	return s, nil
}

type topologyHost struct {
	Name    string   `json:"name"`
	Addrs   []string `json:"addrs"`
	Sources []string `json:"sources"` // "configured" (DASHBOARD_HOSTS), "logs"
}

type topologyService struct {
	Name    string   `json:"name"`
	Sources []string `json:"sources"` // "discovery", "logs"
}

// topologyLink says that a service is on a host, and who says so. From the
// log store: the unit that logged, its lines in the window and the last
// one's time. From an announcement: the address and port the service gave
// for itself, and the host only when that address is a known host's.
type topologyLink struct {
	Service  string    `json:"service"`
	Host     string    `json:"host,omitempty"`
	Source   string    `json:"source"`
	Unit     string    `json:"unit,omitempty"`
	Lines    uint64    `json:"lines,omitempty"`
	Address  string    `json:"address,omitempty"`
	Port     int       `json:"port,omitempty"`
	Health   string    `json:"health,omitempty"`
	LastSeen time.Time `json:"last_seen"`
}

// topologySource is a source's state: "ok"; for the log store "not
// configured", "unsupported" or "unavailable"; for discovery "off" or
// "absent" (a host without Wotan).
type topologySource struct {
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
}

type topologyAnswer struct {
	GeneratedAt   time.Time                 `json:"generated_at"`
	WindowSeconds int                       `json:"window_seconds"`
	Hosts         []topologyHost            `json:"hosts"`
	Services      []topologyService         `json:"services"`
	Links         []topologyLink            `json:"links"`
	Sources       map[string]topologySource `json:"sources"`
	Wotan         string                    `json:"wotan,omitempty"`
	// Truncated: a source held more than the maximum; its first rows by
	// name are here.
	Truncated bool `json:"truncated"`
}

// topologyState keeps the last answer.
type topologyState struct {
	mu     sync.Mutex
	at     time.Time
	answer *topologyAnswer
	set    topologySettings
	now    func() time.Time // nil: time.Now (tests set it)
}

// announcer is a Names that holds discovery's live registry (names.Resolver).
type announcer interface {
	Announced() (entries []discovery.ServiceEntry, on bool)
}

// handleTopology serves GET /api/v1/topology.
func (s *Server) handleTopology(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httputil.WriteJSON(w, http.StatusOK, s.topologyNow())
}

// topologyNow is the answer, from the cache while it is fresh. One caller at
// a time refreshes it, and one that failed is kept as long: a store that is
// down is not asked by every caller.
func (s *Server) topologyNow() *topologyAnswer {
	t := &s.topology
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	if t.now != nil {
		now = t.now()
	}
	if t.answer != nil && now.Sub(t.at) < t.set.Cache && !now.Before(t.at) {
		return t.answer
	}
	t.answer, t.at = s.buildTopology(now), now
	return t.answer
}

// topologyLabel is s as the answer carries a name: valid UTF-8 without
// control characters, at most topologyLabelMax bytes; "" when nothing is
// left.
func topologyLabel(s string) string {
	if !utf8.ValidString(s) {
		return ""
	}
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	if len(s) > topologyLabelMax {
		s = s[:topologyLabelMax]
		for !utf8.ValidString(s) { // not through a character
			s = s[:len(s)-1]
		}
	}
	return s
}

// serviceOfUnit is the service a unit belongs to, as the log viewer's filter
// reads it the other way: without ".service" and without "unheaded-".
func serviceOfUnit(unit string) string {
	name := strings.TrimPrefix(strings.TrimSuffix(unit, ".service"), "unheaded-")
	if name == "" {
		return unit
	}
	return name
}

func (s *Server) buildTopology(now time.Time) *topologyAnswer {
	set := s.topology.set
	a := &topologyAnswer{
		GeneratedAt:   now.UTC(),
		WindowSeconds: int(set.Window / time.Second),
		Links:         []topologyLink{},
		Sources:       map[string]topologySource{},
	}
	hosts, services := map[string]*topologyHost{}, map[string]*topologyService{}
	note := func(list *[]string, source string) {
		if !slices.Contains(*list, source) {
			*list = append(*list, source)
			slices.Sort(*list)
		}
	}
	host := func(name, source string) *topologyHost {
		h := hosts[name]
		if h == nil {
			h = &topologyHost{Name: name, Addrs: []string{}}
			hosts[name] = h
		}
		note(&h.Sources, source)
		return h
	}
	service := func(name, source string) {
		sv := services[name]
		if sv == nil {
			sv = &topologyService{Name: name}
			services[name] = sv
		}
		note(&sv.Sources, source)
	}

	byAddr := map[netip.Addr]string{}
	for _, h := range s.config.Hosts {
		th := host(h.Name, "configured")
		for _, addr := range h.Addrs {
			th.Addrs = append(th.Addrs, addr.String())
			byAddr[addr.Unmap()] = h.Name
		}
	}

	// The log store: which unit logged on which host.
	switch placer, ok := s.config.LogSource.(logsource.Placer); {
	case s.config.LogSource == nil:
		a.Sources["logs"] = topologySource{State: "not configured", Detail: logsource.EnvURL + " and " + logsource.EnvPassword + " are not both set"}
	case !ok:
		a.Sources["logs"] = topologySource{State: "unsupported", Detail: "this log store cannot say which unit logged on which host"}
	default:
		ctx, cancel := context.WithTimeout(context.Background(), topologyBackstop)
		rows, err := placer.Placements(ctx, now.Add(-set.Window), set.Max+1)
		cancel()
		if err != nil {
			// The reason is for the log; a caller reads the state.
			s.log.Warn().Err(err).Msg("topology: the log store does not answer")
			a.Sources["logs"] = topologySource{State: "unavailable"}
			break
		}
		if len(rows) > set.Max {
			rows, a.Truncated = rows[:set.Max], true
		}
		for _, r := range rows {
			h, unit := topologyLabel(r.Host), topologyLabel(r.Unit)
			if h == "" || unit == "" {
				continue
			}
			name := serviceOfUnit(unit)
			host(h, "logs")
			service(name, "logs")
			a.Links = append(a.Links, topologyLink{Service: name, Host: h, Source: "logs", Unit: unit, Lines: r.Lines, LastSeen: r.Last.UTC()})
		}
		a.Sources["logs"] = topologySource{State: "ok"}
	}

	// Discovery's live registry: what services announce of themselves.
	an, _ := s.config.Names.(announcer)
	switch {
	case s.config.WotanAbsent:
		a.Wotan = WotanAbsentValue
		a.Sources["discovery"] = topologySource{State: WotanAbsentValue, Detail: "This host runs no Wotan (" + EnvWotan + "=" + WotanAbsentValue + "): nothing is announced here."}
	case an == nil:
		a.Sources["discovery"] = topologySource{State: "off", Detail: "announcements are not read: DASHBOARD_NAMES_NETWORKS is not set, or there is no Wotan client"}
	default:
		entries, on := an.Announced()
		if !on {
			a.Sources["discovery"] = topologySource{State: "off", Detail: "announcements are not read: DASHBOARD_NAMES_NETWORKS is not set, or there is no Wotan client"}
			break
		}
		entries = slices.Clone(entries)
		slices.SortFunc(entries, func(x, y discovery.ServiceEntry) int {
			return cmp.Or(cmp.Compare(x.Name, y.Name), cmp.Compare(x.Address, y.Address), cmp.Compare(x.Port, y.Port))
		})
		kept := 0
		for _, e := range entries {
			name := topologyLabel(e.Name)
			addr, err := netip.ParseAddr(e.Address)
			if name == "" || err != nil || e.Port < 0 || e.Port > 65535 {
				continue
			}
			if kept == set.Max {
				a.Truncated = true
				break
			}
			kept++
			service(name, "discovery")
			a.Links = append(a.Links, topologyLink{
				Service: name, Host: byAddr[addr.Unmap()], Source: "discovery",
				Address: addr.Unmap().String(), Port: e.Port, Health: topologyLabel(e.Health), LastSeen: e.LastSeen.UTC(),
			})
		}
		a.Sources["discovery"] = topologySource{State: "ok"}
	}

	a.Hosts = make([]topologyHost, 0, len(hosts))
	for _, h := range hosts {
		a.Hosts = append(a.Hosts, *h)
	}
	slices.SortFunc(a.Hosts, func(x, y topologyHost) int { return cmp.Compare(x.Name, y.Name) })
	a.Services = make([]topologyService, 0, len(services))
	for _, sv := range services {
		a.Services = append(a.Services, *sv)
	}
	slices.SortFunc(a.Services, func(x, y topologyService) int { return cmp.Compare(x.Name, y.Name) })
	slices.SortFunc(a.Links, func(x, y topologyLink) int {
		return cmp.Or(cmp.Compare(x.Service, y.Service), cmp.Compare(x.Host, y.Host), cmp.Compare(x.Source, y.Source),
			cmp.Compare(x.Unit, y.Unit), cmp.Compare(x.Address, y.Address), cmp.Compare(x.Port, y.Port))
	})
	return a
}
