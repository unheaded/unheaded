// SPDX-License-Identifier: GPL-3.0-or-later

// huginn — a small bare-metal host metrics agent.
//
// Runs NATIVELY on each Kingdom host (west, east, ...), reads the real host
// /proc + statfs's every mounted filesystem, and:
//   - serves GET /host-summary  → JSON matching the dashboard's per-host shape
//   - serves GET /metrics       → Prometheus host_* series (host/mount/device labels)
//   - streams the same metrics to VictoriaMetrics on an interval (TSDB history)
//
// Because it runs on bare metal it sees the true host — all disks/partitions,
// real process/connection counts, hostname — with no container namespace hacks.
package main

import (
	"bufio"
	"bytes"
	"context"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"unheaded/pkg/cmdline"
	"unheaded/pkg/httputil"
	_ "unheaded/pkg/tls/aes256" // AES-256 first on TLS 1.3 (ADR-159)
)

// ── output shapes ────────────────────────────────────────────────────────

type DiskInfo struct {
	Mount      string  `json:"mount"`
	Filesystem string  `json:"filesystem"`
	SizeBytes  uint64  `json:"size_bytes"`
	UsedBytes  uint64  `json:"used_bytes"`
	AvailBytes uint64  `json:"avail_bytes"`
	UsePercent float64 `json:"use_percent"`
}

type NetConnections struct {
	Established int `json:"established"`
	TimeWait    int `json:"time_wait"`
	CloseWait   int `json:"close_wait"`
}

// HostSummary mirrors the dashboard's per-host HostInfo JSON.
type HostSummary struct {
	CPUPercent    float64        `json:"cpu_percent"`
	CPUCount      int            `json:"cpu_count"`
	MemoryTotal   uint64         `json:"memory_total"`
	MemoryUsed    uint64         `json:"memory_used"`
	MemoryPercent float64        `json:"memory_percent"`
	SwapTotal     uint64         `json:"swap_total"`
	SwapUsed      uint64         `json:"swap_used"`
	SwapPercent   float64        `json:"swap_percent"`
	Load1m        float64        `json:"load_1m"`
	Load5m        float64        `json:"load_5m"`
	Load15m       float64        `json:"load_15m"`
	UptimeSeconds float64        `json:"uptime_seconds"`
	Disks         []DiskInfo     `json:"disks"`
	NetConns      NetConnections `json:"net_connections"`
	ProcessTotal  int            `json:"process_total"`
	ProcessZombie int            `json:"process_zombie"`
	Hostname      string         `json:"hostname"`
	Kernel        string         `json:"kernel"`
}

// ── CPU sampling ─────────────────────────────────────────────────────────

// cpuWindow is how often CPU use is sampled; each reading covers one window.
const cpuWindow = 5 * time.Second

// cpuSampler turns /proc/stat counters into a CPU percentage over fixed
// windows. Computing it per request made each reading cover "since whoever
// read last": the VM push, a scrape and a /host-summary fetch cut each
// other's window short, and two calls in the same jiffy read exactly 0.
type cpuSampler struct {
	mu                  sync.Mutex
	prevTotal, prevIdle float64
	primed              bool
	pct                 float64
}

// observe records a /proc/stat reading. A reading with no elapsed ticks
// keeps the previous percentage rather than publishing 0.
func (c *cpuSampler) observe(total, idle float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.primed {
		if dt := total - c.prevTotal; dt > 0 {
			c.pct = (dt - (idle - c.prevIdle)) / dt * 100
		}
	}
	c.prevTotal, c.prevIdle, c.primed = total, idle, true
}

func (c *cpuSampler) percent() float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pct
}

func (c *cpuSampler) sample() {
	if total, idle, ok := readCPUStat(); ok {
		c.observe(total, idle)
	}
}

// run samples every cpuWindow until the process exits.
func (c *cpuSampler) run() {
	for range time.Tick(cpuWindow) {
		c.sample()
	}
}

var cpu cpuSampler

// readCPUStat returns the aggregate jiffies and idle (+iowait) jiffies from
// /proc/stat's "cpu " line.
func readCPUStat() (total, idle float64, ok bool) {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return 0, 0, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		fields := strings.Fields(line)
		for i := 1; i < len(fields); i++ {
			v, _ := strconv.ParseFloat(fields[i], 64)
			total += v
			if i == 4 || i == 5 { // idle + iowait
				idle += v
			}
		}
		return total, idle, true
	}
	return 0, 0, false
}

func memInfo() (memTotal, memUsed uint64, memPct float64, swapTotal, swapUsed uint64, swapPct float64) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return
	}
	defer f.Close()
	var mAvail, sTotal, sFree uint64
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		v, _ := strconv.ParseUint(fields[1], 10, 64)
		v *= 1024
		switch strings.TrimSuffix(fields[0], ":") {
		case "MemTotal":
			memTotal = v
		case "MemAvailable":
			mAvail = v
		case "SwapTotal":
			sTotal = v
		case "SwapFree":
			sFree = v
		}
	}
	if memTotal > 0 && mAvail <= memTotal {
		memUsed = memTotal - mAvail
		memPct = float64(memUsed) / float64(memTotal) * 100
	}
	swapTotal = sTotal
	if sTotal > 0 && sFree <= sTotal {
		swapUsed = sTotal - sFree
		swapPct = float64(swapUsed) / float64(sTotal) * 100
	}
	return
}

func loadAvg() (l1, l5, l15 float64) {
	data, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return
	}
	fields := strings.Fields(string(data))
	if len(fields) >= 3 {
		l1, _ = strconv.ParseFloat(fields[0], 64)
		l5, _ = strconv.ParseFloat(fields[1], 64)
		l15, _ = strconv.ParseFloat(fields[2], 64)
	}
	return
}

func uptime() float64 {
	data, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(data))
	if len(fields) >= 1 {
		v, _ := strconv.ParseFloat(fields[0], 64)
		return v
	}
	return 0
}

var virtualFS = map[string]bool{
	"tmpfs": true, "devtmpfs": true, "sysfs": true, "proc": true, "cgroup": true,
	"cgroup2": true, "overlay": true, "devpts": true, "securityfs": true,
	"debugfs": true, "tracefs": true, "hugetlbfs": true, "mqueue": true,
	"pstore": true, "configfs": true, "fusectl": true, "binfmt_misc": true,
	"autofs": true, "efivarfs": true, "bpf": true, "nsfs": true, "ramfs": true,
	"fuse.portal": true, "fuse.gvfsd-fuse": true, "squashfs": true,
}

func disks() []DiskInfo {
	f, err := os.Open("/proc/mounts")
	if err != nil {
		return nil
	}
	defer f.Close()
	seen := map[string]bool{}
	var out []DiskInfo
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 3 {
			continue
		}
		device, mount, fstype := fields[0], fields[1], fields[2]
		if virtualFS[fstype] || !strings.HasPrefix(device, "/dev/") || strings.HasPrefix(device, "/dev/loop") {
			continue
		}
		if seen[device] {
			continue
		}
		seen[device] = true
		fi, err := os.Stat(mount)
		if err != nil || !fi.IsDir() {
			continue
		}
		var st syscall.Statfs_t
		if syscall.Statfs(mount, &st) != nil {
			continue
		}
		total := st.Blocks * uint64(st.Bsize) // #nosec G115 -- statfs block size, positive
		if total == 0 {
			continue
		}
		free := st.Bavail * uint64(st.Bsize)      // #nosec G115 -- statfs block size, positive
		used := total - st.Bfree*uint64(st.Bsize) // #nosec G115 -- statfs block size, positive
		out = append(out, DiskInfo{
			Mount: mount, Filesystem: device,
			SizeBytes: total, UsedBytes: used, AvailBytes: free,
			UsePercent: float64(used) / float64(total) * 100,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Mount < out[j].Mount })
	return out
}

func netConns() NetConnections {
	var nc NetConnections
	for _, p := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		f, err := os.Open(p) // #nosec G304 -- the fixed /proc paths listed above
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		sc.Scan()
		for sc.Scan() {
			fields := strings.Fields(sc.Text())
			if len(fields) < 4 {
				continue
			}
			switch fields[3] {
			case "01":
				nc.Established++
			case "06":
				nc.TimeWait++
			case "08":
				nc.CloseWait++
			}
		}
		f.Close() // #nosec G104 -- close on a read/cleanup path; nothing was buffered that a close error could lose
	}
	return nc
}

func procCounts() (total, zombie int) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || e.Name()[0] < '0' || e.Name()[0] > '9' {
			continue
		}
		total++
		data, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		s := string(data)
		if i := strings.LastIndexByte(s, ')'); i != -1 && i+2 < len(s) {
			if strings.TrimSpace(s[i+1:i+3]) == "Z" {
				zombie++
			}
		}
	}
	return
}

func kernel() string {
	if data, err := os.ReadFile("/proc/version"); err == nil {
		if f := strings.Fields(string(data)); len(f) >= 3 {
			return f[2]
		}
	}
	return ""
}

func collect(host string) HostSummary {
	mt, mu, mp, st, su, sp := memInfo()
	l1, l5, l15 := loadAvg()
	pt, pz := procCounts()
	hn, _ := os.Hostname()
	if host != "" {
		hn = host
	}
	return HostSummary{
		CPUPercent:  cpu.percent(),
		CPUCount:    runtime.NumCPU(),
		MemoryTotal: mt, MemoryUsed: mu, MemoryPercent: mp,
		SwapTotal: st, SwapUsed: su, SwapPercent: sp,
		Load1m: l1, Load5m: l5, Load15m: l15,
		UptimeSeconds: uptime(),
		Disks:         disks(),
		NetConns:      netConns(),
		ProcessTotal:  pt, ProcessZombie: pz,
		Hostname: hn, Kernel: kernel(),
	}
}

// ── Prometheus exposition ────────────────────────────────────────────────

func promText(host string, s HostSummary) string {
	var b strings.Builder
	g := func(name string, v float64) {
		fmt.Fprintf(&b, "%s{host=%q} %g\n", name, host, v)
	}
	g("host_cpu_percent", s.CPUPercent)
	g("host_memory_total_bytes", float64(s.MemoryTotal))
	g("host_memory_used_bytes", float64(s.MemoryUsed))
	g("host_memory_percent", s.MemoryPercent)
	g("host_swap_total_bytes", float64(s.SwapTotal))
	g("host_swap_used_bytes", float64(s.SwapUsed))
	g("host_load1", s.Load1m)
	g("host_load5", s.Load5m)
	g("host_load15", s.Load15m)
	g("host_uptime_seconds", s.UptimeSeconds)
	g("host_net_tcp_established", float64(s.NetConns.Established))
	g("host_net_tcp_time_wait", float64(s.NetConns.TimeWait))
	g("host_net_tcp_close_wait", float64(s.NetConns.CloseWait))
	g("host_procs_total", float64(s.ProcessTotal))
	g("host_procs_zombie", float64(s.ProcessZombie))
	for _, d := range s.Disks {
		lbl := fmt.Sprintf("{host=%q,mount=%q,device=%q}", host, d.Mount, d.Filesystem)
		fmt.Fprintf(&b, "host_disk_total_bytes%s %g\n", lbl, float64(d.SizeBytes))
		fmt.Fprintf(&b, "host_disk_used_bytes%s %g\n", lbl, float64(d.UsedBytes))
		fmt.Fprintf(&b, "host_disk_avail_bytes%s %g\n", lbl, float64(d.AvailBytes))
		fmt.Fprintf(&b, "host_disk_use_percent%s %g\n", lbl, d.UsePercent)
	}
	fmt.Fprintf(&b, "host_info{host=%q,hostname=%q,kernel=%q} 1\n", host, s.Hostname, s.Kernel)
	return b.String()
}

func main() {
	// Config file is loaded first; CLI flags override individual fields.
	configPath := flag.String("config", "/etc/huginn.yaml", "path to YAML config file (optional)")
	flagHost := flag.String("host", "", "host label override (default: hostname or config)")
	flagListen := flag.String("listen", "", "listen addresses override, comma-separated (default 127.0.0.1:9110; huginn has no auth, so a wildcard is refused: name internal addresses)")
	flagVM := flag.String("vm", "", "VictoriaMetrics URL override (empty string = no override)")
	flagInterval := flag.Duration("interval", 0, "collection/push interval override")
	pprofAddr := flag.String("pprof", "", "serve net/http/pprof on this loopback `ADDR` (e.g. 127.0.0.1:6060); off when empty")
	cgroupRoot := flag.String("cgroup-root", "/sys/fs/cgroup", "cgroup v2 `DIR` read for per-cgroup series (cgroups.go, ADR-147); empty turns them off")
	cmdline.Parse(cmdline.Spec{
		Name:     "huginn",
		Purpose:  "Huginn: report bare-metal host metrics (CPU, memory, disks, network, processes) to the dashboard and VictoriaMetrics (ADR-084).",
		Examples: []string{"huginn", "huginn --config /etc/huginn.yaml"},
	})
	if *pprofAddr != "" {
		if err := httputil.StartPprof(*pprofAddr); err != nil {
			cmdline.Fail(cmdline.Spec{Name: "huginn"}, "%v", err)
		}
	}

	cfg, err := loadConfig(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "huginn: config load error: %v\n", err)
		os.Exit(1)
	}

	// CLI flags win over config file when explicitly set.
	if *flagHost != "" {
		cfg.HostLabel = *flagHost
	}
	if *flagListen != "" {
		cfg.Listen = *flagListen
	}
	if *flagVM != "" {
		cfg.Sinks.VictoriaMetrics.URL = *flagVM
		cfg.Sinks.VictoriaMetrics.Enabled = true
	}
	if *flagInterval != 0 {
		cfg.Collection.Interval = duration{*flagInterval}
		cfg.Collection.DiskInterval = duration{*flagInterval}
		cfg.Collection.ProcessInterval = duration{*flagInterval}
		cfg.Sinks.VictoriaMetrics.PushInterval = duration{*flagInterval}
	}

	label := cfg.HostLabel
	if label == "" {
		label, _ = os.Hostname()
	}
	// First reading covers one second, so nothing serves a placeholder 0.
	cpu.sample()
	time.Sleep(time.Second)
	cpu.sample()
	go cpu.run()

	var dbc *dbCollector
	if len(cfg.Databases) > 0 {
		dbc = newDBCollector(cfg.Databases)
		fmt.Fprintf(os.Stderr, "huginn: db collector active (%d databases)\n", len(cfg.Databases))
	}

	devs := &devCache{dir: "/sys/dev/block"}
	allMetrics := func() string {
		body := promText(label, collect(label))
		if *cgroupRoot != "" {
			stats, truncated := collectCgroups(*cgroupRoot, cgroupMaxDepth, cgroupMaxGroups, devs.get())
			body += promTextCgroups(label, stats, truncated)
		}
		body += promTextLogs(label, collectLogs(logFSPath, logRoot, logWalkBudget))
		if dbc != nil {
			body += promTextDB(label, dbc.collect())
		}
		if cfg.TextfileDir != "" {
			files, ok := collectTextfiles(cfg.TextfileDir, label, cfg.TextfileWardenUID)
			body += promTextTextfiles(label, files, ok)
		}
		return body
	}

	mux := newMux(func(h string) any { return collect(h) }, label, allMetrics)

	go func() {
		if !cfg.Sinks.VictoriaMetrics.Enabled || cfg.Sinks.VictoriaMetrics.URL == "" {
			return
		}
		pushURL := strings.TrimRight(cfg.Sinks.VictoriaMetrics.URL, "/") + "/api/v1/import/prometheus"
		client := &http.Client{Timeout: 5 * time.Second}
		for {
			body := allMetrics()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			req, _ := http.NewRequestWithContext(ctx, "POST", pushURL, bytes.NewReader([]byte(body)))
			if resp, err := client.Do(req); err == nil {
				resp.Body.Close() // #nosec G104 -- draining and closing a response body; a close error cannot change the outcome
			} else {
				fmt.Fprintf(os.Stderr, "huginn: vm push failed: %v\n", err)
			}
			cancel()
			time.Sleep(cfg.Sinks.VictoriaMetrics.PushInterval.Duration)
		}
	}()

	fmt.Fprintf(os.Stderr, "huginn: host=%s listen=%s vm=%s push_interval=%s disk_interval=%s\n",
		label, cfg.Listen,
		cfg.Sinks.VictoriaMetrics.URL,
		cfg.Sinks.VictoriaMetrics.PushInterval,
		cfg.Collection.DiskInterval,
	)
	// http.ListenAndServe uses a zero-value Server: no ReadHeaderTimeout, no
	// ReadTimeout, no WriteTimeout, no IdleTimeout. A client can hold
	// connections open indefinitely sending headers a byte at a time until the
	// agent exhausts its connection budget. gosec G114.
	srv := &http.Server{
		Handler:           mux, // never http.DefaultServeMux: net/http/pprof registers there (KA-03)
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	if err := serveAll(srv, cfg.Listen); err != nil {
		fmt.Fprintf(os.Stderr, "huginn: listen: %v\n", err)
		os.Exit(1)
	}
}

// newMux holds huginn's three routes and nothing else. Not
// http.DefaultServeMux: pkg/httputil links net/http/pprof, whose init puts
// /debug/pprof there (Kingdom audit 2026-12-02, KA-03); pprof is -pprof's
// own loopback listener.
func newMux(summary func(string) any, label string, metrics func() string) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/host-summary", func(w http.ResponseWriter, r *http.Request) {
		httputil.WriteJSON(w, http.StatusOK, summary(label))
	})
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		fmt.Fprint(w, metrics())
	})
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"ok"}`)) // #nosec G104 -- response already committed; a write failure cannot reach the client
	})
	return mux
}

// listenRetry is how often serveAll tries an address the host does not hold.
var listenRetry = 5 * time.Second

// bindAddr opens one listener; a test swaps it to bring an address up.
var bindAddr = httputil.ListenTCP

// checkListen refuses a wildcard in the listen list. huginn has no auth, so
// each address that hears it is a decision.
func checkListen(list string) error {
	for _, addr := range httputil.ListenAddrs(list) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			return fmt.Errorf("listen %s: %w", addr, err)
		}
		if host == "" || host == "*" {
			return fmt.Errorf("listen %s: a wildcard address is refused; name each internal address", addr)
		}
		// A zone does not narrow the unspecified address: [::%lo] binds all.
		if ip, err := netip.ParseAddr(host); err == nil && ip.WithZone("").Unmap().IsUnspecified() {
			return fmt.Errorf("listen %s: a wildcard address is refused; name each internal address", addr)
		}
	}
	return nil
}

// serveAll serves srv on every address of list (comma-separated) until one
// listener fails. A wildcard, a taken port or a bad address stops the start. An address
// the host does not hold yet does not: huginn's pushes and the addresses that
// are up carry on, and that one is served once it appears, so a link that is
// down at boot costs its callers and nothing else.
func serveAll(srv *http.Server, list string) error {
	if err := checkListen(list); err != nil {
		return err
	}
	lns, pending, err := httputil.ListenAvailable(httputil.ListenAddrs(list))
	if err != nil {
		return err
	}
	errs := make(chan error, len(lns)+len(pending))
	done := make(chan struct{})
	defer close(done)
	for _, ln := range lns {
		go func() { errs <- srv.Serve(ln) }()
	}
	for _, addr := range pending {
		fmt.Fprintf(os.Stderr, "huginn: %s is not on this host yet; retrying every %s\n", addr, listenRetry)
		go func() {
			ln, err := httputil.AwaitAddr(addr, listenRetry, bindAddr, done)
			switch {
			case err != nil:
				errs <- err
			case ln != nil:
				fmt.Fprintf(os.Stderr, "huginn: now listening on %s\n", addr)
				errs <- srv.Serve(ln)
			}
		}()
	}
	return <-errs
}
