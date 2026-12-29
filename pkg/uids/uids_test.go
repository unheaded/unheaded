// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package uids

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestValidate_CurrentRegistry(t *testing.T) {
	if err := Validate(); err != nil {
		t.Fatalf("shipped registry is invalid: %v", err)
	}
}

func TestValidate_RejectsRoot(t *testing.T) {
	orig := Registry
	t.Cleanup(func() { Registry = orig })

	// postgres too: its UID is the image's, and still never root.
	for _, service := range []string{"grafana", "postgres"} {
		Registry = map[string]int{service: 0}
		if err := Validate(); err == nil || !strings.Contains(err.Error(), "root") {
			t.Errorf("%s with UID 0: %v", service, err)
		}
	}
}

func TestValidate_RejectsSharedUID(t *testing.T) {
	orig := Registry
	t.Cleanup(func() { Registry = orig })

	// This is exactly the state being replaced: several services on one
	// account. If Validate ever accepts it, the regression is silent. The UID
	// is inside the range, or the range check would answer for this one.
	Registry = map[string]int{
		"grafana":    RangeStart,
		"prometheus": RangeStart,
	}
	if err := Validate(); err == nil || !strings.Contains(err.Error(), "shared by") {
		t.Fatalf("a shared UID across services: %v", err)
	}
}

func TestValidate_RejectsOutOfRange(t *testing.T) {
	orig := Registry
	t.Cleanup(func() { Registry = orig })

	for uid, ok := range map[int]bool{1000: false, RangeStart - 1: false, RangeStart: true, RangeEnd: true, RangeEnd + 1: false, 65534: false} {
		Registry = map[string]int{"grafana": uid}
		if err := Validate(); (err == nil) != ok {
			t.Errorf("UID %d: %v", uid, err)
		}
	}
}

// TestVorRefreshHasItsOwnAccount: the account that may restart vor is not
// the account vor runs as (S-WIKI-VOR D1: its own account, one polkit rule).
func TestVorRefreshHasItsOwnAccount(t *testing.T) {
	refresh, err := Lookup("vor-refresh")
	if err != nil {
		t.Fatal(err)
	}
	if refresh != 16758 {
		t.Errorf("vor-refresh = %d, want 16758", refresh)
	}
	vor, err := Lookup("vor")
	if err != nil {
		t.Fatal(err)
	}
	if refresh == vor {
		t.Errorf("vor-refresh shares uid %d with vor", vor)
	}
	if err := Validate(); err != nil {
		t.Errorf("Validate: %v", err)
	}
}

// The seal key is its own custody: not the evidence build key's account, and
// with a home of its own, where the seed lives.
func TestComplianceSealHasItsOwnAccount(t *testing.T) {
	seal, err := Lookup("compliance-seal")
	if err != nil {
		t.Fatal(err)
	}
	if seal != 16765 {
		t.Errorf("compliance-seal = %d, want 16765", seal)
	}
	if bk, _ := Lookup("buildkey"); bk == seal {
		t.Errorf("compliance-seal shares uid %d with buildkey", bk)
	}
	data, err := os.ReadFile(filepath.Join("..", "..", "deploy", "sysusers.d", "unheaded.conf"))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) >= 3 && f[0] == "u" && f[1] == "unheaded-compliance-seal" {
			found = true
			if !strings.HasSuffix(strings.TrimSpace(line), "/var/lib/unheaded-compliance-seal /usr/sbin/nologin") {
				t.Errorf("sysusers line %q: want home /var/lib/unheaded-compliance-seal and shell /usr/sbin/nologin", line)
			}
		}
	}
	if !found {
		t.Error("no sysusers line for unheaded-compliance-seal")
	}
}

func TestLookup_UnknownService(t *testing.T) {
	if _, err := Lookup("nonexistent"); err == nil {
		t.Fatal("expected an error for an unassigned service")
	}
}

// hostOnly lists services that run only as host systemd units, under a
// sysusers account whose ID is pinned to the registry's UID
// (TestHostOnlySysusersPinned checks the pin).
var hostOnly = map[string]string{
	// Faults need CAP_NET_ADMIN (and CAP_BPF on west) on the host itself:
	// S-REAL-STEEL Phase 10, deploy/systemd/unheaded-chaos-controller.service.
	"chaos-controller": "unheaded-chaos",
	// The UPC boot controller: CAP_BPF/NET_ADMIN/NET_RAW/PERFMON inside the
	// upc0 namespace, S-ASCEND-2 Phase 5, unheaded-upc-bootctl@.service.
	"upc-bootctl": "unheaded-upc",
	// The anomaly service and its Wotan intake: deploy/systemd/unheaded-anomaly.service.
	"anomaly": "unheaded-anomaly",
	// The dead-man's switch sender on east and the CI status writer on
	// west: deploy/systemd/unheaded-heartbeat.service, unheaded-ci-status.service.
	"heartbeat": "unheaded-heartbeat",
	"ci-status": "unheaded-ci-status",
	// The daily crypto inventory comparison (ADR-160):
	// deploy/systemd/unheaded-crypto-reconcile.service.
	"crypto-reconcile": "unheaded-crypto-reconcile",
	// The daily signed report (ADR-116): deploy/systemd/unheaded-daily-report.service.
	"daily-report": "unheaded-daily-report",
	// The daily check of the Well's audit chain:
	// deploy/systemd/unheaded-audit-chain.service.
	"audit-chain":  "unheaded-audit-chain",
	"audit-sender": "unheaded-audit-sender",
	// What a host did not expect (S-POSTERN-GATE Phase 7):
	// deploy/systemd/unheaded-host-inventory.service, unheaded-package-log.service.
	"host-inventory": "unheaded-host-inventory",
	"package-log":    "unheaded-package-log",
	// The Well's weekly retention job: deploy/systemd/unheaded-well-retention.service.
	"well-retention": "unheaded-well-retention",
	// The platform's schedules, the module fragments oneshot and the module
	// listener guard (ADR-149): deploy/systemd/unheaded-health-sweep.service,
	// unheaded-ioc-audit.service, unheaded-zhen-module.service,
	// unheaded-module-guard.service.
	"health-sweep": "unheaded-health-sweep",
	"ioc-audit":    "unheaded-ioc-audit",
	"modules":      "unheaded-modules",
	"module-guard": "unheaded-module-guard",
	// The built-in issuer (ADR-103): deploy/systemd/unheaded-auth.service.
	// It also runs as compose service "auth" with the same uid; listing it
	// here keeps the sysusers pin checked.
	"unheaded-auth": "unheaded-auth",
	// The drift monitor reads root-only files with CAP_DAC_READ_SEARCH on the
	// host it watches: deploy/systemd/unheaded-heimdall.service (S-IRON-GATE 276).
	"heimdall": "unheaded-heimdall",
	// No unit: the account owns the evidence build key (0400) on the custody
	// host and runs `yggdrasil-evidence cask sign` (S-IRON-GATE 339, E1;
	// runbooks/security/build-key-ceremony.yaml).
	"buildkey": "unheaded-buildkey",
	// The syslog receiver: deploy/systemd/unheaded-syslog-relay.service (ADR-124).
	"syslog-relay": "unheaded-syslog-relay",
	// The retrieval corpus server: deploy/systemd/unheaded-vor.service (DP-712).
	"vor": "unheaded-vor",
	// The Zhen web UI's app: deploy/systemd/unheaded-zhen-app.service
	// (S-ZHEN-FRONT, D-05).
	"zhen-app": "unheaded-zhen-app",
	// llama-server for Zhen, on the GPU: deploy/systemd/unheaded-llama.service
	// (S-ZHEN-FRONT, D-05). Groups render and video.
	"llama": "unheaded-llama",
	// The web UI's TLS front: deploy/systemd/unheaded-zhen-ui-front.service (ADR-138).
	"zhen-ui-front": "unheaded-zhen-ui-front",
	// The wiki: deploy/systemd/unheaded-wiki-server.service (2026-11-11).
	"wiki-server": "unheaded-wiki-server",
	// The vor refresh oneshot: deploy/systemd/unheaded-vor-refresh.service
	// (S-WIKI-VOR, D1 2026-11-12).
	"vor-refresh": "unheaded-vor-refresh",
	// No unit: the account owns the compliance snapshot seal key (ML-DSA-65
	// seed, 0400, /var/lib/unheaded-compliance-seal) on west and reseals the
	// baseline snapshot by hand (S-EVIDENCE-RUNS DE3, Stevie 2026-11-13).
	"compliance-seal": "unheaded-compliance-seal",
	// hop-ebpf in observe mode: deploy/systemd/unheaded-hop.service (ADR-125,
	// Stevie 2026-12-22). The account owns the pins of its own maps.
	"hop": "unheaded-hop",
	// The wire compliance plane and its kernel half, in the lab namespace:
	// deploy/systemd/unheaded-wire-compliance{,-xdp}.service (ADR-127, Stevie
	// 2026-12-22).
	"wire-compliance": "unheaded-wire-compliance",
	// The watcher of expected signals: deploy/systemd/unheaded-warden.service
	// (ADR-116, S-MONITOR-MONITORS Phase 4).
	"warden": "unheaded-warden",
	// The alert mailer as a host unit: deploy/systemd/unheaded-alert-mailer.service
	// (ADR-116 answer 2, S-MONITOR-MONITORS Phase 5). It also runs as compose
	// service alert-mailer with the same uid, so the state it leaves in the
	// volume is its own on the host; listing it here keeps the sysusers pin
	// checked.
	"alert-mailer": "unheaded-alert-mailer",
}

// composeOnly lists services that exist only in compose files (or as the
// Dockerfile's default stage). TestComposeMatchesRegistry and
// TestAltComposeMatchesRegistry check them instead.
var composeOnly = map[string]bool{
	"akira":             true,
	"alertmanager":      true,
	"alert-mailer":      true,
	"all-in-one-dev":    true,
	"clickhouse-schema": true,
	"embeddings":        true,
	"haproxy-edge":      true,
	"haproxy-internal":  true,
	"nginx-dashboard":   true,
	"nginx-gateway":     true,
	"nginx-kanban":      true,
	"nginx-wotan":       true,
	"open-webui":        true,
	"qdrant":            true,
	"sophia-gateway":    true,
	"coredns":           true,
	"postgres":          true,
	"traefik":           true,
}

// TestHostOnlySysusersPinned: a host-only service's sysusers line carries
// the registry UID, so the registry asserts what the host really runs.
func TestHostOnlySysusersPinned(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "deploy", "sysusers.d", "unheaded.conf"))
	if err != nil {
		t.Fatal(err)
	}
	for service, account := range hostOnly {
		want, ok := Registry[service]
		if !ok {
			t.Errorf("%s: host-only but not in the registry", service)
			continue
		}
		found := false
		for _, line := range strings.Split(string(data), "\n") {
			f := strings.Fields(line)
			if len(f) >= 3 && f[0] == "u" && f[1] == account {
				found = true
				if f[2] != strconv.Itoa(want) {
					t.Errorf("%s: sysusers %s has ID %s, registry says %d", service, account, f[2], want)
				}
			}
		}
		if !found {
			t.Errorf("%s: no sysusers line for %s", service, account)
		}
	}
}
