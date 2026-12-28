// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package ports

// names is what listens on each port of this file, and on the well-known
// ports the Kingdom's other software uses (ADR-161). names_test.go holds it
// to the constants: a new one without a name fails.
var names = map[int]string{
	DoomBridge:            "doom-bridge",
	DoomGoInjector:        "doom-go-injector",
	TraceCollectorHTTP:    "trace-collector",
	TraceCollectorMetrics: "trace-collector-metrics",

	DaemonHTTP:      "unheaded-daemon",
	DaemonGRPC:      "unheaded-daemon-grpc",
	CLIServer:       "unheaded-cli",
	ProtocolAPIREST: "protocol-api",
	ProtocolAPIGRPC: "protocol-api-grpc",

	WotanHTTP: "wotan-http",
	WotanGRPC: "wotan-grpc",

	Timeguru:    "timeguru",
	Cuirass:     "cuirass",
	KeyMgmt:     "keymgmt",
	PQCVerifier: "pqc-verifier",
	Shield:      "shield",

	Firewall:     "firewall",
	Sword:        "sword",
	Chaos:        "chaos",
	QoS:          "qos",
	BackupMgr:    "backup-mgr",
	Compliance:   "compliance",
	NFV:          "nfv",
	VersionSvc:   "version",
	Anomaly:      "anomaly",
	TelemetryAgg: "telemetry-agg",
	Auth:         "unheaded-auth",
	ChaosMetrics: "chaos-metrics",

	Akira:           "akira",
	HeimdallMetrics: "heimdall-metrics",

	KEVPoller: "kev-poller",

	AlertMailer:          "alert-mailer",
	AlertMailerHeartbeat: "alert-mailer-heartbeat",
	AlertMailerBeat:      "alert-mailer-beat",
	Warden:               "warden",

	LogstoreWriter: "logstore-writer",

	HoneypotMetrics: "honeypot-metrics",

	AuditReceiver: "audit-receiver",

	DashboardBackend: "dashboard-backend",
	KanbanApp:        "kanban-app",
	WikiServer:       "wiki-server",
	Tyrin:            "tyrin",

	VLLMDeepSeek: "vllm-deepseek",
	VLLMQwen:     "vllm-qwen",
	Qdrant:       "qdrant",
	BGEM3:        "bge-m3",
	SophiaEye:    "sophia-eye",
	AIWebUI:      "ai-web-ui",

	ZhenVor:            "vor",
	ZhenAgentd:         "zhen-agentd",
	ZhenWebUI:          "zhen-ui",
	ZhenUIFrontMetrics: "zhen-ui-front-metrics",

	GatewayHTTP:  "gateway-http",
	GatewayHTTPS: "gateway",

	CertGen: "certgen",

	UPCTtyBridge:        "upc-tty-bridge",
	UPCCartridgeMetrics: "upc-cartridge-metrics",

	// Not ours: the ports' usual owners.
	22:   "ssh",
	53:   "dns",
	80:   "http",
	123:  "ntp",
	443:  "https",
	3000: "grafana",
	5432: "postgres",
	8123: "clickhouse-http",
	8428: "victoriametrics",
	9000: "clickhouse",
	9090: "prometheus",
	9093: "alertmanager",
	9100: "node-exporter",
}

// Name is what usually listens on port, or "" when this table does not say.
// It is the port's name, not proof of what runs there.
func Name(port int) string { return names[port] }
