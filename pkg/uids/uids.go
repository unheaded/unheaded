// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// Package uids defines the canonical run-as identity for every third-party
// service the Kingdom executes. This file is the SINGLE SOURCE OF TRUTH for
// UID/GID assignments, in the same way pkg/ports is for port assignments.
//
// # Why a registry
//
// The kernel enforces numbers, not names. A file on a bind mount, hostPath, or
// PersistentVolume records its owner as an integer; the container's
// /etc/passwd is a lookup table the host never consults. That makes the
// numeric UID part of a deployment's ABI the moment any state is persisted.
//
// Two failure modes this registry exists to prevent:
//
//  1. Running as root (UID 0), or leaving the identity unspecified so the
//     image's default applies. Third-party code is untrusted code; a dedicated
//     unprivileged account is the cheapest blast-radius bound available.
//
//  2. Sharing one account across services — the state this replaced, where
//     grafana, prometheus, loki, victoriametrics and node-exporter all ran as
//     65534 (nobody). A shared UID means a compromise of any one of them can
//     read and rewrite the on-disk state of all the others, and it makes
//     file ownership useless for attributing writes during an audit.
//
// Every entry below is a dedicated, non-login, least-privilege identity: one
// service, one account, no shell, only the access that service needs.
package uids

import "fmt"

// Reserved range. Sits far above the 1000+ block that host useradd allocates
// to real users, so a Kingdom UID can never collide with a human account on
// WEST, EAST, or any adopter's host.
const (
	RangeStart = 16600
	RangeEnd   = 16799
)

// Telemetry tier (16700-16719). These carry persistent state on disk, so
// changing an assignment here orphans existing volumes — treat these numbers
// as append-only. To retire one, leave the constant in place and mark it
// reserved rather than reusing the number for a different service.
const (
	Prometheus      = 16700
	Grafana         = 16701
	Loki            = 16702
	VictoriaMetrics = 16703
	Promtail        = 16704
	NodeExporter    = 16705
	Vector          = 16706
	// ClickHouse ran as the image's 101, which is _chrony on west and east:
	// the database and the time daemon were one identity on the host. The
	// image's writable dirs are 0777, so any uid works; existing volumes are
	// chowned once by compose's volume-init (2026-10-18).
	ClickHouse = 16707
	// ClickHouseSchema is compose's one-shot that applies
	// config/clickhouse/schema/ to the running ClickHouse (a client only;
	// owns no files).
	ClickHouseSchema = 16708
	// Alertmanager is monitoring/docker-compose.yml's (FND-001, FND-009).
	Alertmanager = 16709
	// AlertMailer is monitoring/docker-compose.yml's alert-mailer (ADR-100):
	// the only thing that sends alert mail, so the only holder of the SMTP
	// login. The same number is the host unit's account,
	// unheaded-alert-mailer (deploy/systemd/unheaded-alert-mailer.service,
	// ADR-116): one or the other runs on a host, never both.
	AlertMailer = 16710
	// Heartbeat is east's dead-man's-switch sender (ADR-100), a host timer
	// only: deploy/systemd/unheaded-heartbeat.service, account
	// unheaded-heartbeat.
	Heartbeat = 16711
	// CIStatus writes the ci-develop SLO's textfile on west (ADR-100), a
	// host timer only: deploy/systemd/unheaded-ci-status.service, account
	// unheaded-ci-status.
	CIStatus = 16712
	// WellRetention runs The Well's weekly retention job on west
	// (S-WELL-SPRING Phase 4), a host timer only:
	// deploy/systemd/unheaded-well-retention.service, account
	// unheaded-well-retention. It writes only its textfile.
	WellRetention = 16713
	// HealthSweep runs the platform's health sweep from a timer (ADR-149),
	// host unit unheaded-health-sweep.service only; writes only its textfile.
	HealthSweep = 16714
	// IOCAudit runs the daily IOC audit from a timer (ADR-149), host unit
	// unheaded-ioc-audit.service only; writes only its textfile.
	IOCAudit = 16715
	// Modules publishes and withdraws a module's fragments under
	// /run/unheaded/modules (ADR-149): unheaded-zhen-module.service.
	Modules = 16716
	// ModuleGuard reads listening sockets and reports a module listener on a
	// public address (ADR-149): unheaded-module-guard.service.
	ModuleGuard = 16717
	// CryptoReconcile compares the TLS links the services counted with the
	// crypto inventory once a day (ADR-160), a host timer only:
	// deploy/systemd/unheaded-crypto-reconcile.service, account
	// unheaded-crypto-reconcile. It writes only its textfile.
	CryptoReconcile = 16718
	// DailyReport signs the daily report and pushes it to its public
	// repository (ADR-116, S-MONITOR-MONITORS Phase 8), a host timer only:
	// deploy/systemd/unheaded-daily-report.service, account
	// unheaded-daily-report. Beside the push key it holds the report's
	// signing key; it writes its textfile and its own state directory. This
	// was the tier's last free number, checked in this file, sysusers and
	// west's passwd on 2026-12-25 (east was not read).
	DailyReport = 16719
)

// Kingdom services tier (16720-16759). These are Unheaded's own Go binaries
// deployed by the Helm chart. They previously all shared global.security.runAsUser
// = 1000 — the same shared-account problem as the telemetry tier, one layer up,
// and 1000 is the first normal-user UID on most Linux systems, so it collides
// with a real human account wherever userns mapping or a hostPath is in play.
const (
	Wotan          = 16720
	UnheadedDaemon = 16721
	Timeguru       = 16722
	// 16723-16727, 16750, 16751 retired 2026-11 (ADR-147 decision 7): the five
	// role services and their nginx sidecars. Not reused.
	DashboardBackend = 16728
	KanbanApp        = 16729
	Gateway          = 16730
	Akira            = 16731
	KEVPoller        = 16732
	// SophiaGateway is deploy/sophia-eye's gateway (its own compose stack).
	SophiaGateway = 16733
	// Anomaly is cmd/anomaly (services/anomaly), a host systemd unit only
	// (deploy/systemd/unheaded-anomaly.service, account unheaded-anomaly).
	Anomaly = 16734
	// Auth is cmd/unheaded-auth, the built-in OIDC issuer (ADR-103): host
	// unit unheaded-auth.service (account unheaded-auth) and compose service
	// "auth".
	Auth = 16735
	// Heimdall is cmd/heimdall-daemon, the drift monitor (ADR-043, ADR-105):
	// host unit unheaded-heimdall.service only (account unheaded-heimdall).
	Heimdall = 16736
	// BuildKey is the account that holds the evidence build key (ML-DSA
	// seed, 0400) on the custody host and signs Sealed Casks and evidence
	// packs with it (S-IRON-GATE Phase 13, FND-018). No service runs as it.
	BuildKey = 16737
	// Vor is the retrieval corpus server (DP-712): host unit
	// unheaded-vor.service only (account unheaded-vor).
	Vor = 16738
	// SyslogRelay is cmd/syslog-relay (ADR-124): host unit
	// unheaded-syslog-relay.service only (account unheaded-syslog-relay).
	SyslogRelay = 16739
	// ZhenUIFront is cmd/zhen-ui-front, the web UI's hybrid-only TLS front
	// (ADR-138): host unit unheaded-zhen-ui-front.service only (account
	// unheaded-zhen-ui-front). Its group is also the group of the app's
	// socket, and it is the group's only member. 16740-16754 are the Armory
	// tier's, so the next free Kingdom number is here.
	ZhenUIFront = 16755
	// LogstoreWriter is cmd/logstore-writer (S-E1-LIVE Evening 16): compose
	// service logstore-writer only.
	LogstoreWriter = 16756
	// WikiServer is cmd/wiki-server, a host unit (deploy/systemd/
	// unheaded-wiki-server.service, account unheaded-wiki-server): the
	// wiki over TLS with the dashboard's login.
	WikiServer = 16757
	// VorRefresh is the vor refresh oneshot (S-WIKI-VOR): host unit
	// unheaded-vor-refresh.service only (account unheaded-vor-refresh). It
	// reads nothing and writes nothing; its only power is a polkit rule for
	// `try-restart` of unheaded-vor.service
	// (deploy/polkit/61-unheaded-vor-refresh.rules). With it this tier is
	// full: 16720-16759 are all assigned. Next free, in uids.go, sysusers
	// and the hosts' passwd on 2026-11-15: 16764 (Gnostic tier). The telemetry
	// tier is full too since 2026-12-25 (16719, DailyReport).
	VorRefresh = 16758
	// AllInOneDev is the Dockerfile's default stage: every service under one
	// supervisord in one container (development only), so one account.
	AllInOneDev = 16759
)

// Armory tier (16740-16759). Their manifests left for unheaded-k8s (DP-17); the numbers stay reserved.
// These manifests set runAsNonRoot but no runAsUser, which stops root without
// giving each service an identity of its own — the UID then comes from whatever
// the image happens to declare, and two images can easily share one.
const (
	Cuirass     = 16740
	Gauntlets   = 16741
	Gorget      = 16742
	HelmRuntime = 16743
	Pauldrons   = 16744
	Shield      = 16745
	Sword       = 16746
	// docker/docker-compose.loadbalancers.yml (kingdom.armor: pauldrons).
	HAProxyEdge     = 16747
	HAProxyInternal = 16748
	NginxWotan      = 16749
	NginxDashboard  = 16752
	NginxKanban     = 16753
	NginxGateway    = 16754
)

// Gnostic tier (16760-16779). State and history services.
const (
	Anamnesis  = 16760
	Kenoma     = 16761
	Pleroma    = 16762
	Yaldabaoth = 16763 // chaos-controller (host account unheaded-chaos)
	// ZhenApp is the Zhen web UI's app (cmd/zhen-app): host unit
	// unheaded-zhen-app.service only (account unheaded-zhen-app; S-ZHEN-FRONT,
	// D-05). It is a Kingdom service, but that tier (16720-16759) is full:
	// S-WIKI-VOR took its last number, 16758, for unheaded-vor-refresh on the
	// same day. This is the next free number, checked in this file, sysusers
	// and west's and east's passwd on 2026-11-15.
	ZhenApp = 16764
	// ComplianceSeal owns the compliance snapshot seal key on west (ML-DSA
	// seed, 0400, in its home /var/lib/unheaded-compliance-seal) and reseals
	// the baseline snapshot by hand (S-EVIDENCE-RUNS DE3, Stevie 2026-11-13).
	// No unit, no login; account unheaded-compliance-seal. Not the evidence
	// build key's account (BuildKey): two keys, two custodies. The next free
	// number after ZhenApp, checked in this file, sysusers and west's and
	// east's passwd on 2026-11-15.
	ComplianceSeal = 16765
	// Warden is cmd/warden, the host's watcher of expected signals (ADR-116):
	// host unit deploy/systemd/unheaded-warden.service only, account
	// unheaded-warden, on west and on east. No capability, no group: it reads
	// what any account may read, plus the textfile directory by ACL. The next
	// free number after ComplianceSeal, checked in this file, sysusers and
	// west's passwd on 2026-12-25 (east was not read).
	Warden = 16766
	// AuditChain checks the hash chain of the Well's audit_events once a day:
	// host unit deploy/systemd/unheaded-audit-chain.service only, account
	// unheaded-audit-chain. It writes its anchor and its textfile. 16766 is
	// the warden's and 16719 the daily report's, on the branches of
	// S-MONITOR-MONITORS (every branch and west's passwd read on 2026-12-26;
	// east was not).
	AuditChain = 16767
	// AuditSender sends the audit stream out of the house (ADR-167): host unit
	// deploy/systemd/unheaded-audit-sender.service only, account
	// unheaded-audit-sender. The next free number after AuditChain. Its
	// receivers run on machines that are not the Kingdom's and have no number
	// here.
	AuditSender = 16768
	// HostInventory names the unit files, listeners and tunnel programs a
	// host's lists do not state (S-POSTERN-GATE Phase 7): host unit
	// deploy/systemd/unheaded-host-inventory.service only, account
	// unheaded-host-inventory. It writes only its textfile.
	HostInventory = 16769
	// PackageLog copies dpkg's log to the journal: host unit
	// deploy/systemd/unheaded-package-log.service only, account
	// unheaded-package-log. It writes nothing. The two next free numbers after
	// AuditSender (every branch and west's passwd read on 2026-12-29; east was
	// not). Next free after it: 16771.
	PackageLog = 16770
)

// Infrastructure tier (16780-16799). Workloads that hold host-level access —
// eBPF, packet capture, VPN, GPU. These need capabilities rather than root:
// verified on WEST (kernel 6.17, unprivileged_bpf_disabled=0) that CAP_BPF and
// CAP_PERFMON work for a non-root UID, and that ROCm device access needs
// membership of render (GID 992) and video (GID 44) rather than UID 0.
const (
	VoidCollector = 16780
	VLLM          = 16781 // reserved: vLLM is parked (DP-713)
	// 16782 retired: Suricata, removed 2026-10-22. Not reused.
	WireGuard = 16783
	Traefik   = 16784
	CoreDNS   = 16785
	// 16786 retired: qwen-coder, removed 2026-11-04 (DP-713). Not reused.
	// deploy/sophia-eye: the RAG stack.
	Qdrant     = 16787
	Embeddings = 16788 // text-embeddings-inference
	OpenWebUI  = 16789
	// 16790 is planned for unheaded-doom (S-DOOM-LAST Step 31).
	UPC = 16791 // upc-bootctl, host account unheaded-upc (S-ASCEND-2 Item 2)
	// Llama is llama-server for Zhen (S-ZHEN-FRONT, D-05): host unit
	// unheaded-llama.service only (account unheaded-llama). It holds the GPU,
	// so it is in the groups render (992) and video (44), like the reserved
	// vLLM 16781, and has no other access.
	Llama = 16792
	// Tyrin is cmd/tyrin, the third-party verdicts register (ADR-113), a
	// host unit (deploy/systemd/unheaded-tyrin.service, account
	// unheaded-tyrin). Its only database login is tyrin_svc (migrations 065, 066).
	Tyrin = 16793
	// OSVPoller is cmd/osv-poller, the daily pull of OSV's advisory dumps
	// (deploy/systemd/unheaded-osv-poller.{service,timer}, account
	// unheaded-osv-poller). It reaches OSV's bucket and writes its own state
	// and one textfile, nothing else.
	OSVPoller = 16794
	// Hop is hop-ebpf in observe mode (ADR-125): the host unit
	// deploy/systemd/unheaded-hop.service, account unheaded-hop. It loads one
	// XDP program, owns the pins of that program's maps
	// (/sys/fs/bpf/unheaded/hop-ebpf) and is their one writer on a host.
	Hop = 16797
	// WireCompliance is the wire compliance plane (ADR-127) and its kernel
	// half: deploy/systemd/unheaded-wire-compliance.service
	// (`compliance-evidence wire --serve`, no capability) and
	// unheaded-wire-compliance-xdp.service (the loader of compliance-ebpf),
	// account unheaded-wire-compliance. One service in two processes: the
	// account owns the pins of the program's maps, and the plane's unit is
	// handed the AUDIT_LOG pin alone.
	WireCompliance = 16798
)

// Third-party image UIDs. These are NOT ours to choose: each image ships data
// directories owned by a specific UID, so imposing a Kingdom-range ID would
// leave the container unable to write its own state. The registry records what
// the image actually uses, so these two are checked against something rather
// than being the only unverified workloads.
//
// TestManifestsMatchRegistry caught exactly this: an earlier draft assigned
// ClickHouse 16785 and the test failed against the real 101. (ClickHouse has
// since moved to 16707 on purpose: 101 is a host account, _chrony.)
const (
	HAProxyIngress = 1000 // haproxytech/kubernetes-ingress image default
	Postgres       = 70   // postgres:*-alpine image: owns PGDATA on existing volumes
)

// Host group IDs required for device access, read from WEST rather than
// assumed. /dev/kfd is root:render mode 660, so ROCm needs the render group;
// video covers /dev/dri.
const (
	HostGroupRender = 992
	HostGroupVideo  = 44
)

// Registry maps each service name to its assigned UID. Deployment manifests
// are validated against this map by TestManifestsMatchRegistry.
var Registry = map[string]int{
	"prometheus":      Prometheus,
	"grafana":         Grafana,
	"loki":            Loki,
	"victoriametrics": VictoriaMetrics,
	"promtail":        Promtail,
	"node-exporter":   NodeExporter,
	"vector":          Vector,

	"wotan":             Wotan,
	"unheaded-daemon":   UnheadedDaemon,
	"timeguru":          Timeguru,
	"dashboard-backend": DashboardBackend,
	"kanban-app":        KanbanApp,
	"gateway":           Gateway,
	"akira":             Akira,
	"kev-poller":        KEVPoller,
	"sophia-gateway":    SophiaGateway,
	"anomaly":           Anomaly,
	"unheaded-auth":     Auth,
	"heimdall":          Heimdall,
	"buildkey":          BuildKey,
	"vor":               Vor,
	"syslog-relay":      SyslogRelay,
	"zhen-ui-front":     ZhenUIFront,
	"logstore-writer":   LogstoreWriter,
	"wiki-server":       WikiServer,
	"tyrin":             Tyrin,
	"osv-poller":        OSVPoller,
	"hop":               Hop,
	"wire-compliance":   WireCompliance,
	"vor-refresh":       VorRefresh,
	"all-in-one-dev":    AllInOneDev,

	"cuirass":      Cuirass,
	"gauntlets":    Gauntlets,
	"gorget":       Gorget,
	"helm-runtime": HelmRuntime,
	"pauldrons":    Pauldrons,
	"shield":       Shield,
	"sword":        Sword,

	"haproxy-edge":     HAProxyEdge,
	"haproxy-internal": HAProxyInternal,
	"nginx-wotan":      NginxWotan,
	"nginx-dashboard":  NginxDashboard,
	"nginx-kanban":     NginxKanban,
	"nginx-gateway":    NginxGateway,

	"anamnesis":        Anamnesis,
	"kenoma":           Kenoma,
	"pleroma":          Pleroma,
	"chaos-controller": Yaldabaoth,
	"zhen-app":         ZhenApp,
	"compliance-seal":  ComplianceSeal,
	"warden":           Warden,
	"audit-chain":      AuditChain,
	"audit-sender":     AuditSender,
	"host-inventory":   HostInventory,
	"package-log":      PackageLog,

	"void-collector":    VoidCollector,
	"vllm":              VLLM,
	"upc-bootctl":       UPC,
	"llama":             Llama,
	"wireguard":         WireGuard,
	"traefik":           Traefik,
	"coredns":           CoreDNS,
	"qdrant":            Qdrant,
	"embeddings":        Embeddings,
	"open-webui":        OpenWebUI,
	"haproxy-ingress":   HAProxyIngress,
	"clickhouse":        ClickHouse,
	"clickhouse-schema": ClickHouseSchema,
	"alertmanager":      Alertmanager,
	"alert-mailer":      AlertMailer,
	"heartbeat":         Heartbeat,
	"ci-status":         CIStatus,
	"well-retention":    WellRetention,
	"health-sweep":      HealthSweep,
	"ioc-audit":         IOCAudit,
	"modules":           Modules,
	"module-guard":      ModuleGuard,
	"crypto-reconcile":  CryptoReconcile,
	"daily-report":      DailyReport,
	"postgres":          Postgres,
}

// Lookup returns the assigned UID for a service.
func Lookup(service string) (int, error) {
	uid, ok := Registry[service]
	if !ok {
		return 0, fmt.Errorf("no UID assigned for service %q — add one to pkg/uids", service)
	}
	return uid, nil
}

// thirdPartyUIDs are services whose UID is dictated by an upstream image and
// therefore legitimately sits outside the Kingdom reserved range. Listing them
// explicitly keeps the range check meaningful for everything else.
var thirdPartyUIDs = map[string]struct{}{
	"haproxy-ingress": {},
	"postgres":        {},
}

// Validate enforces the registry's invariants: every UID is unique, inside the
// reserved range, and never root. A duplicate here is the shared-account bug
// this package exists to prevent, so it is an error rather than a warning.
func Validate() error {
	seen := make(map[int]string, len(Registry))
	for service, uid := range Registry {
		if uid == 0 {
			return fmt.Errorf("service %q assigned UID 0 (root)", service)
		}
		if _, thirdParty := thirdPartyUIDs[service]; !thirdParty {
			if uid < RangeStart || uid > RangeEnd {
				return fmt.Errorf("service %q UID %d outside reserved range [%d, %d]",
					service, uid, RangeStart, RangeEnd)
			}
		}
		if other, dup := seen[uid]; dup {
			return fmt.Errorf("UID %d shared by %q and %q — each service needs its own identity",
				uid, other, service)
		}
		seen[uid] = service
	}
	return nil
}
