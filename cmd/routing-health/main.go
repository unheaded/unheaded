// SPDX-License-Identifier: GPL-3.0-or-later

// Command routing-health serves routing-plane health over HTTP (/health,
// /ready, /metrics on ROUTING_HEALTH_ADDR): whether the frr and bird units are
// active, and the BGP and OSPF neighbour counts vtysh reports.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/rs/zerolog/log"

	"unheaded/pkg/cmdline"
	"unheaded/pkg/httputil"
	"unheaded/pkg/logger"
	_ "unheaded/pkg/tls/aes256" // AES-256 first on TLS 1.3 (ADR-159)
)

// HealthResponse is the response for the /health endpoint
type HealthResponse struct {
	Status string            `json:"status"`
	Checks map[string]string `json:"checks"`
}

// Checker provides dependency-injected health check functions
type Checker struct {
	CheckFRR  func() string // returns "ok" or "degraded"
	CheckBIRD func() string // returns "ok" or "degraded"
	CheckWG0  func() bool   // returns true if up
	CheckBGP  func() int    // count of established BGP sessions, or unknown
	CheckOSPF func() int    // count of OSPF neighbors, or unknown
	Hostname  string        // hostname for metrics labels
}

// unknown is the count when vtysh could not be asked or its answer not read:
// the series is then left out, since 0 is a statement about the router.
const unknown = -1

// DefaultChecker returns a Checker with real health check implementations
func DefaultChecker() *Checker {
	hostname, _ := os.Hostname()
	return &Checker{
		CheckFRR:  checkFRRReal,
		CheckBIRD: checkBIRDReal,
		CheckWG0:  checkWG0Real,
		CheckBGP:  checkBGPReal,
		CheckOSPF: checkOSPFReal,
		Hostname:  hostname,
	}
}

// Real implementation functions

func checkFRRReal() string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "systemctl", "is-active", "frr")
	err := cmd.Run()
	if err == nil {
		return "ok"
	}
	return "degraded"
}

func checkBIRDReal() string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "systemctl", "is-active", "bird")
	err := cmd.Run()
	if err == nil {
		return "ok"
	}
	return "degraded"
}

func checkWG0Real() bool {
	data, err := os.ReadFile("/sys/class/net/wg0/operstate")
	return err == nil && linkUp(string(data))
}

// linkUp reads an operstate. WireGuard shows "unknown" when it is up.
func linkUp(operstate string) bool {
	state := strings.TrimSpace(operstate)
	return state == "up" || state == "unknown"
}

func checkBGPReal() int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "vtysh", "-c", "show bgp summary json").Output()
	if err != nil {
		return unknown
	}
	return establishedBGP(output)
}

func checkOSPFReal() int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "vtysh", "-c", "show ip ospf neighbor json").Output()
	if err != nil {
		return unknown
	}
	return ospfNeighbors(output)
}

// establishedBGP counts the peers of `show bgp summary json` whose session is
// up in any address family. The session's state is in "state"; "peerState" is
// the policy's ("OK", "Policy") and was read here before.
func establishedBGP(output []byte) int {
	var families map[string]json.RawMessage
	if err := json.Unmarshal(output, &families); err != nil {
		return unknown
	}
	up := map[string]bool{}
	for _, raw := range families {
		var family struct {
			Peers map[string]struct {
				State string `json:"state"`
			} `json:"peers"`
		}
		if json.Unmarshal(raw, &family) != nil {
			continue // a warning's text, not a family
		}
		for name, peer := range family.Peers {
			if peer.State == "Established" {
				up[name] = true
			}
		}
	}
	return len(up)
}

// ospfNeighbors counts the entries of `show ip ospf neighbor json`:
// {"neighbors":{"<router id>":[{...}, ...]}}.
func ospfNeighbors(output []byte) int {
	var answer struct {
		Neighbors map[string][]json.RawMessage `json:"neighbors"`
	}
	if err := json.Unmarshal(output, &answer); err != nil {
		return unknown
	}
	n := 0
	for _, list := range answer.Neighbors {
		n += len(list)
	}
	return n
}

// HTTP Handlers

func (c *Checker) healthHandler(w http.ResponseWriter, r *http.Request) {
	checks := map[string]string{
		"frr":  c.CheckFRR(),
		"bird": c.CheckBIRD(),
		"wg0":  "degraded",
	}
	if c.CheckWG0() {
		checks["wg0"] = "ok"
	}

	status := "ok"
	for _, v := range checks {
		if v != "ok" {
			status = "degraded"
			break
		}
	}

	resp := HealthResponse{
		Status: status,
		Checks: checks,
	}

	httputil.WriteJSON(w, http.StatusOK, resp)
}

func (c *Checker) readyHandler(w http.ResponseWriter, r *http.Request) {
	if !c.CheckWG0() {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("OK"))
}

func (c *Checker) metricsHandler(w http.ResponseWriter, r *http.Request) {
	hostname := c.Hostname
	if hostname == "" {
		hostname = "unknown"
	}

	frrStatus := 0.0
	if c.CheckFRR() == "ok" {
		frrStatus = 1.0
	}

	birdStatus := 0.0
	if c.CheckBIRD() == "ok" {
		birdStatus = 1.0
	}

	wg0Status := 0.0
	if c.CheckWG0() {
		wg0Status = 1.0
	}

	bgpCount := c.CheckBGP()
	ospfCount := c.CheckOSPF()

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprintf(w, "# HELP routing_health_frr_up FRR daemon status\n")
	fmt.Fprintf(w, "# TYPE routing_health_frr_up gauge\n")
	fmt.Fprintf(w, "routing_health_frr_up{host=\"%s\"} %.1f\n", hostname, frrStatus)

	fmt.Fprintf(w, "# HELP routing_health_bird_up BIRD daemon status\n")
	fmt.Fprintf(w, "# TYPE routing_health_bird_up gauge\n")
	fmt.Fprintf(w, "routing_health_bird_up{host=\"%s\"} %.1f\n", hostname, birdStatus)

	fmt.Fprintf(w, "# HELP routing_health_wg0_up WireGuard wg0 interface status\n")
	fmt.Fprintf(w, "# TYPE routing_health_wg0_up gauge\n")
	fmt.Fprintf(w, "routing_health_wg0_up{host=\"%s\"} %.1f\n", hostname, wg0Status)

	fmt.Fprintf(w, "# HELP routing_health_bgp_sessions Established BGP sessions\n")
	fmt.Fprintf(w, "# TYPE routing_health_bgp_sessions gauge\n")
	if bgpCount != unknown {
		fmt.Fprintf(w, "routing_health_bgp_sessions{host=\"%s\"} %d\n", hostname, bgpCount)
	}

	fmt.Fprintf(w, "# HELP routing_health_ospf_neighbors OSPF neighbors\n")
	fmt.Fprintf(w, "# TYPE routing_health_ospf_neighbors gauge\n")
	if ospfCount != unknown {
		fmt.Fprintf(w, "routing_health_ospf_neighbors{host=\"%s\"} %d\n", hostname, ospfCount)
	}
}

func (c *Checker) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", c.healthHandler)
	mux.HandleFunc("/ready", c.readyHandler)
	mux.HandleFunc("/metrics", c.metricsHandler)
	return mux
}

func main() {
	cmdline.Parse(cmdline.Spec{
		Name:    "routing-health",
		Purpose: "Serve routing-plane health (BGP/overlay checks) over HTTP.",
		Details: "Configured by environment: ROUTING_HEALTH_ADDR.",
	})
	logger.MustStart("routing-health")
	checker := DefaultChecker()
	addr := os.Getenv("ROUTING_HEALTH_ADDR")
	if addr == "" {
		addr = ":8080"
	}

	server := &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		Addr:              addr,
		Handler:           checker.routes(),
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      20 * time.Second, // /metrics runs five commands, of up to 16 s together
	}

	// Channel for graceful shutdown
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGTERM, syscall.SIGINT)

	go func() {
		<-sigChan
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
	}()

	log.Info().Msgf("Starting routing-health server on %s", addr) // #nosec G706 -- addr comes from ROUTING_HEALTH_ADDR, not from a request
	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal().Msgf("Server error: %v", err)
	}
}
