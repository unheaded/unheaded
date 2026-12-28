// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func word(up bool) string {
	if up {
		return "ok"
	}
	return "degraded"
}

func checker(frr, bird, wg0 bool, bgp, ospf int) *Checker {
	return &Checker{
		CheckFRR: func() string { return word(frr) }, CheckBIRD: func() string { return word(bird) }, CheckWG0: func() bool { return wg0 },
		CheckBGP: func() int { return bgp }, CheckOSPF: func() int { return ospf }, Hostname: "h",
	}
}

func get(c *Checker, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	c.routes().ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	return w
}

func TestHealthAndReady(t *testing.T) {
	for _, up := range [][3]bool{{true, true, true}, {false, true, true}, {true, false, true}, {true, true, false}, {}} {
		c := checker(up[0], up[1], up[2], 0, 0)
		w := get(c, "/health")
		var got struct {
			Status string            `json:"status"`
			Checks map[string]string `json:"checks"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
			t.Fatalf("%d, %v: %s", w.Code, err, w.Body)
		}
		if got.Status != word(up[0] && up[1] && up[2]) || len(got.Checks) != 3 ||
			got.Checks["frr"] != word(up[0]) || got.Checks["bird"] != word(up[1]) || got.Checks["wg0"] != word(up[2]) {
			t.Errorf("frr, bird, wg0 %v: %+v", up, got)
		}
		want := http.StatusServiceUnavailable
		if up[2] {
			want = http.StatusOK
		}
		if w := get(c, "/ready"); w.Code != want {
			t.Errorf("wg0 %v: /ready is %d", up[2], w.Code)
		}
	}
}

// Every series says its value and has its type; a count nobody could be asked
// for has none.
func TestMetrics(t *testing.T) {
	for _, c := range []struct {
		c    *Checker
		want string
	}{
		{checker(true, false, true, 2, 0), `frr_up{host="h"} 1.0;bird_up{host="h"} 0.0;wg0_up{host="h"} 1.0;bgp_sessions{host="h"} 2;ospf_neighbors{host="h"} 0`},
		{checker(false, true, false, unknown, 3), `frr_up{host="h"} 0.0;bird_up{host="h"} 1.0;wg0_up{host="h"} 0.0;ospf_neighbors{host="h"} 3`},
		{checker(true, true, true, 1, unknown), `frr_up{host="h"} 1.0;bird_up{host="h"} 1.0;wg0_up{host="h"} 1.0;bgp_sessions{host="h"} 1`},
	} {
		w := get(c.c, "/metrics")
		var got []string
		types := 0
		for l := range strings.Lines(w.Body.String()) {
			l = strings.TrimSpace(l)
			if strings.HasPrefix(l, "# TYPE routing_health_") && strings.HasSuffix(l, " gauge") {
				types++
			}
			if !strings.HasPrefix(l, "#") {
				got = append(got, strings.TrimPrefix(l, "routing_health_"))
			}
		}
		if strings.Join(got, ";") != c.want || types != 5 {
			t.Errorf("%d types, %v\nwant %s", types, got, c.want)
		}
	}
	c := checker(true, true, true, 0, 0)
	c.Hostname = ""
	if w := get(c, "/metrics"); !strings.Contains(w.Body.String(), `frr_up{host="unknown"} 1.0`) {
		t.Errorf("no host name: %s", w.Body)
	}
}

// The checks of the program itself, asked of a systemctl and a vtysh of the test.
func TestDefaultChecker(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	c := DefaultChecker()
	if c.CheckFRR() != "degraded" || c.CheckBIRD() != "degraded" || c.CheckBGP() != unknown || c.CheckOSPF() != unknown {
		t.Error("without the programs something is known")
	}
	for name, script := range map[string]string{
		"systemctl": `[ "$*" = "is-active $UP" ]`,
		"vtysh": `case "$2" in
"show bgp summary json") echo '{"ipv4Unicast":{"peers":{"10.0.0.1":{"state":"Established"}}}}' ;;
"show ip ospf neighbor json") echo '{"neighbors":{"1.1.1.1":[{},{}]}}' ;;
esac`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, unit := range []string{"frr", "bird"} {
		t.Setenv("UP", unit)
		if c.CheckFRR() != word(unit == "frr") || c.CheckBIRD() != word(unit == "bird") {
			t.Errorf("only %s runs: frr %s, bird %s", unit, c.CheckFRR(), c.CheckBIRD())
		}
	}
	if c.CheckBGP() != 1 || c.CheckOSPF() != 2 {
		t.Errorf("%d sessions, %d neighbours", c.CheckBGP(), c.CheckOSPF())
	}
}

func TestLinkUp(t *testing.T) {
	for state, want := range map[string]bool{"up\n": true, "unknown\n": true, "down\n": false, "": false, "dormant\n": false} {
		if linkUp(state) != want {
			t.Errorf("%q: %v", state, !want)
		}
	}
}

// The shapes FRR answers with (bgpd's bgp_show_summary, ospfd's
// show_ip_ospf_neighbour_common).
func TestEstablishedBGP(t *testing.T) {
	for name, tt := range map[string]struct {
		json string
		want int
	}{
		"up and idle": {`{"ipv4Unicast":{"as":65001,"peers":{
			"10.0.0.1":{"state":"Established","peerState":"OK"},
			"10.0.0.2":{"state":"Idle","peerState":"Admin"},
			"10.0.0.3":{"state":"Established","peerState":"Policy"}}}}`, 2},
		"one session, two families": {`{"ipv4Unicast":{"peers":{"fd00::1":{"state":"Established"}}},"l2VpnEvpn":{"peers":{"fd00::1":{"state":"Established"}}}}`, 1},
		"no BGP instance":           {`{"warning":"Default BGP instance not found"}`, 0},
		"empty":                     {`{}`, 0},
		"not JSON":                  {`% Unknown command`, unknown},
	} {
		if got := establishedBGP([]byte(tt.json)); got != tt.want {
			t.Errorf("%s: %d, want %d", name, got, tt.want)
		}
	}
}

func TestOSPFNeighbors(t *testing.T) {
	for name, tt := range map[string]struct {
		json string
		want int
	}{
		"three on two routers": {`{"neighbors":{"1.1.1.1":[{"nbrState":"Full/DR"},{"nbrState":"Full/-"}],"2.2.2.2":[{"nbrState":"Init/-"}]}}`, 3},
		"none":                 {`{"neighbors":{}}`, 0},
		"not JSON":             {`{bad`, unknown},
	} {
		if got := ospfNeighbors([]byte(tt.json)); got != tt.want {
			t.Errorf("%s: %d, want %d", name, got, tt.want)
		}
	}
}
