// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/rs/zerolog"

	"unheaded/pkg/auth"
	"unheaded/pkg/cmdline"
	"unheaded/pkg/expectations"
	"unheaded/pkg/httputil"
	"unheaded/pkg/ports"
	"unheaded/pkg/uids"
	"unheaded/pkg/wardenbeat"
)

// config is everything a host may set. Each field has a flag, a variable and
// a default in settings; none is a constant of the code.
type config struct {
	registry, logSources, host string
	interval                   time.Duration
	textfileDir, stateDir      string
	statusFile, listen         string
	fileRoots                  []string
	localAddrs                 []netip.Addr
	caFile, certFile, keyFile  string
	systemctl                  string
	systemctlTimeout           time.Duration
	httpTimeout, bootGrace     time.Duration
	notReadyAfter, clearAfter  int
	probes                     int
	hostState, userUnits       string
	hostStateMaxAge            time.Duration
	userUnitsMaxAge            time.Duration
	relayMetrics               string
	maxTextfile, maxMetrics    int64
	maxOut                     int64
	lxdRoot                    string
	clockSkew, readTimeout     time.Duration
	// The accounts whose files in the textfile directory the warden believes.
	hostStateUID, userUnitsUID uint32
	modulesUID                 uint32
	// The beat (beat.go).
	beatTo                          []wardenbeat.Target
	beatInterval, beatTimeout       time.Duration
	beatAgain                       time.Duration
	beatIdentity, beatKey, receipts string
	once, dryRun                    bool
}

// setting is one of them.
type setting struct {
	flag, env, def, help string
	set                  func(c *config, v string) error
}

func duration(dst func(*config) *time.Duration) func(*config, string) error {
	return func(c *config, v string) error {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return fmt.Errorf("%q is not a length of time above zero", v)
		}
		*dst(c) = d
		return nil
	}
}

func text(dst func(*config) *string) func(*config, string) error {
	return func(c *config, v string) error { *dst(c) = v; return nil }
}

func count(dst func(*config) *int, most int) func(*config, string) error {
	return func(c *config, v string) error {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > most {
			return fmt.Errorf("%q is not 1 to %d", v, most)
		}
		*dst(c) = n
		return nil
	}
}

func size(dst func(*config) *int64) func(*config, string) error {
	return func(c *config, v string) error {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1024 || n > 1<<30 {
			return fmt.Errorf("%q is not a number of bytes, 1024 to 1073741824", v)
		}
		*dst(c) = n
		return nil
	}
}

func account(dst func(*config) *uint32) func(*config, string) error {
	return func(c *config, v string) error {
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil || n == 1<<32-1 {
			return fmt.Errorf("%q is not an account's number", v)
		}
		*dst(c) = uint32(n)
		return nil
	}
}

// optionalPath is dirPath for a setting that may be empty.
func optionalPath(dst func(*config) *string) func(*config, string) error {
	return func(c *config, v string) error {
		if v == "" {
			*dst(c) = ""
			return nil
		}
		return dirPath(dst)(c, v)
	}
}

func dirPath(dst func(*config) *string) func(*config, string) error {
	return func(c *config, v string) error {
		if !filepath.IsAbs(v) || filepath.Clean(v) != v {
			return fmt.Errorf("%q is not a clean absolute path", v)
		}
		*dst(c) = v
		return nil
	}
}

// fileName is a name inside the textfile directory, never a path.
func fileName(dst func(*config) *string, mayBeEmpty bool) func(*config, string) error {
	return func(c *config, v string) error {
		if v == "" && mayBeEmpty {
			*dst(c) = ""
			return nil
		}
		if v == "" || filepath.Base(v) != v || !filepath.IsLocal(v) {
			return fmt.Errorf("%q is not a file's name inside the textfile directory", v)
		}
		*dst(c) = v
		return nil
	}
}

func defaultHost() string {
	h, _ := os.Hostname()
	h, _, _ = strings.Cut(h, ".")
	return h
}

// settings lists every setting of `warden run`. wiki/Service-Warden.md has a
// line for each; TestEverySettingIsInTheWiki holds the two together.
func settings() []setting {
	return []setting{
		{"registry", "WARDEN_REGISTRY", "/etc/unheaded/expectations.yaml", "the registry's installed copy", dirPath(func(c *config) *string { return &c.registry })},
		{"log-sources", "WARDEN_LOG_SOURCES", "/etc/unheaded/logging/sources.yaml", "the log sources the registry includes", dirPath(func(c *config) *string { return &c.logSources })},
		{"host", "WARDEN_HOST", "", "the host whose rows this warden answers for (default: this host's short name)", text(func(c *config) *string { return &c.host })},
		{"interval", "WARDEN_INTERVAL", "1m", "how often every row is looked at", duration(func(c *config) *time.Duration { return &c.interval })},
		{"textfile-dir", "WARDEN_TEXTFILE_DIR", "/var/lib/unheaded/textfile", "huginn's textfile directory: warden.prom is written there, host_state.prom and the user-units file are read there", dirPath(func(c *config) *string { return &c.textfileDir })},
		{"state-dir", "WARDEN_STATE_DIR", "", "where state.json is kept (default: $STATE_DIRECTORY, else /var/lib/unheaded/warden)", dirPath(func(c *config) *string { return &c.stateDir })},
		{"status-file", "WARDEN_STATUS_FILE", "", "the status file, 0640 (default: status.json in the state directory)", func(c *config, v string) error {
			if v != "" && (!filepath.IsAbs(v) || filepath.Clean(v) != v) {
				return fmt.Errorf("%q is not a clean absolute path", v)
			}
			c.statusFile = v
			return nil
		}},
		{"listen", "WARDEN_LISTEN", net.JoinHostPort("127.0.0.1", strconv.Itoa(ports.Warden)), "where /health and /ready are served; loopback only", func(c *config, v string) error {
			ap, err := netip.ParseAddrPort(v)
			if err != nil || !ap.Addr().IsLoopback() {
				return fmt.Errorf("%q is not a loopback address and a port: the warden serves its own host only", v)
			}
			c.listen = v
			return nil
		}},
		{"file-roots", "WARDEN_FILE_ROOTS", "", "the directories a file row may lie under, separated by colons; none: no file row can be judged", func(c *config, v string) error {
			c.fileRoots = nil
			for _, r := range splitList(v, ":") {
				if !filepath.IsAbs(r) || filepath.Clean(r) != r || r == "/" {
					return fmt.Errorf("root %q is not a clean absolute directory below /", r)
				}
				c.fileRoots = append(c.fileRoots, r)
			}
			return nil
		}},
		{"local-addrs", "WARDEN_LOCAL_ADDRS", "", "this host's own addresses besides loopback, separated by commas: a row's url must be on one of them", func(c *config, v string) error {
			c.localAddrs = nil
			for _, a := range splitList(v, ",") {
				addr, err := netip.ParseAddr(a)
				if err != nil || addr.IsUnspecified() || addr.IsMulticast() || addr.Zone() != "" {
					return fmt.Errorf("%q is not an address of a host", a)
				}
				c.localAddrs = append(c.localAddrs, addr.Unmap())
			}
			return nil
		}},
		{"ca", "WARDEN_CA", "", "the deployment CA, the only one an https row is verified against (default: $UNHEADED_TLS_CA_CERT)", optionalPath(func(c *config) *string { return &c.caFile })},
		{"cert", "WARDEN_CERT", "", "the warden's own certificate, shown to a listener that asks for one (default: $UNHEADED_TLS_CLIENT_CERT); with --key", optionalPath(func(c *config) *string { return &c.certFile })},
		{"key", "WARDEN_KEY", "", "the file with that certificate's key (default: $UNHEADED_TLS_CLIENT_KEY_FILE)", optionalPath(func(c *config) *string { return &c.keyFile })},
		{"systemctl", "WARDEN_SYSTEMCTL", "/usr/bin/systemctl", "the systemctl to ask", dirPath(func(c *config) *string { return &c.systemctl })},
		{"systemctl-timeout", "WARDEN_SYSTEMCTL_TIMEOUT", "10s", "how long systemctl may take before every unit of that call is unknown", duration(func(c *config) *time.Duration { return &c.systemctlTimeout })},
		{"http-timeout", "WARDEN_HTTP_TIMEOUT", "4s", "how long a /ready, a page or a /metrics may take, body included", duration(func(c *config) *time.Duration { return &c.httpTimeout })},
		{"boot-grace", "WARDEN_BOOT_GRACE", "30m", "how long after a boot a timer that has not fired yet is not missing", duration(func(c *config) *time.Duration { return &c.bootGrace })},
		{"not-ready-after", "WARDEN_NOT_READY_AFTER", "3", "how many answers in a row that are not 200 make a /ready missing", count(func(c *config) *int { return &c.notReadyAfter }, 100)},
		{"clear-after", "WARDEN_CLEAR_AFTER", "2", "how many good cycles in a row close a finding", count(func(c *config) *int { return &c.clearAfter }, 100)},
		{"probes", "WARDEN_PROBES", "8", "how many addresses are asked at once", count(func(c *config) *int { return &c.probes }, 64)},
		{"host-state", "WARDEN_HOST_STATE", "host_state.prom", "the file in the textfile directory that says which containers run", fileName(func(c *config) *string { return &c.hostState }, false)},
		{"host-state-uid", "WARDEN_HOST_STATE_UID", "0", "the account whose host-state file is believed: root's timer writes it. Any writer of the directory can replace the file; none can give it to root", account(func(c *config) *uint32 { return &c.hostStateUID })},
		{"host-state-max-age", "WARDEN_HOST_STATE_MAX_AGE", "5m", "older than this, and every container row is unknown", duration(func(c *config) *time.Duration { return &c.hostStateMaxAge })},
		{"user-units", "WARDEN_USER_UNITS", "user_units_1000.prom", "the operator's user-units file in the textfile directory; empty: a user unit's row is refused at start", fileName(func(c *config) *string { return &c.userUnits }, true)},
		{"user-units-uid", "WARDEN_USER_UNITS_UID", "1000", "the operator's account, whose user-units file is believed", account(func(c *config) *uint32 { return &c.userUnitsUID })},
		{"user-units-max-age", "WARDEN_USER_UNITS_MAX_AGE", "30m", "older than this, and every user unit's row is unknown", duration(func(c *config) *time.Duration { return &c.userUnitsMaxAge })},
		{"relay-metrics", "WARDEN_RELAY_METRICS", "http://127.0.0.1:9599/metrics", "the syslog relay's own /metrics, for the sources that ship through it; empty: such a row is refused at start", text(func(c *config) *string { return &c.relayMetrics })},
		{"modules-uid", "WARDEN_MODULES_UID", strconv.Itoa(uids.Modules), "the account whose module_<name>.prom is believed when it says a module is off (pkg/uids.Modules)", account(func(c *config) *uint32 { return &c.modulesUID })},
		{"max-textfile-bytes", "WARDEN_MAX_TEXTFILE_BYTES", "1048576", "the most that is read of another writer's textfile; a longer one is not read at all", size(func(c *config) *int64 { return &c.maxTextfile })},
		{"max-metrics-bytes", "WARDEN_MAX_METRICS_BYTES", "4194304", "the most that is read of a /metrics", size(func(c *config) *int64 { return &c.maxMetrics })},
		{"max-out-bytes", "WARDEN_MAX_OUT_BYTES", "61440", "the most warden.prom may hold: huginn forwards 64 KiB of a file", size(func(c *config) *int64 { return &c.maxOut })},
		{"lxd-cgroup-root", "WARDEN_LXD_CGROUP_ROOT", "/sys/fs/cgroup", "where an LXD container's cgroup lxc.payload.<name> lies", dirPath(func(c *config) *string { return &c.lxdRoot })},
		{"read-timeout", "WARDEN_READ_TIMEOUT", "5s", "how long one read of a file, a textfile or a cgroup may take before its row is cut and the cycle goes on", duration(func(c *config) *time.Duration { return &c.readTimeout })},
		{"clock-skew", "WARDEN_CLOCK_SKEW", "5m", "how far ahead of this host's clock a time in a file may be before it is refused", duration(func(c *config) *time.Duration { return &c.clockSkew })},
		{"beat-to", "WARDEN_BEAT_TO", "", "the mailers that are told what each cycle found, <host>=<address>:<port>, separated by commas: this host's own and the other hosts'; empty: no beat", func(c *config, v string) (err error) {
			c.beatTo, err = parseBeatTo(v)
			return err
		}},
		{"beat-interval", "WARDEN_BEAT_INTERVAL", "2m", "how often a beat is sent; the mailers' BEAT_INTERVAL says the same", duration(func(c *config) *time.Duration { return &c.beatInterval })},
		{"beat-timeout", "WARDEN_BEAT_TIMEOUT", "5s", "how long a mailer may take to answer a beat", duration(func(c *config) *time.Duration { return &c.beatTimeout })},
		{"beat-again", "WARDEN_BEAT_AGAIN", "5s", "how long after an ask that nothing answered this host's own mailer is asked once more, before it is said not to answer", duration(func(c *config) *time.Duration { return &c.beatAgain })},
		{"beat-identity", "WARDEN_BEAT_IDENTITY", "", "the name the beat's service tokens carry: the mailers bind it to this host (default: warden-<host>)", text(func(c *config) *string { return &c.beatIdentity })},
		{"beat-key", "WARDEN_BEAT_KEY", "", "the service key of that name, 0400 (default: <name>.key in /etc/unheaded/keys)", func(c *config, v string) error {
			if v != "" && (!filepath.IsAbs(v) || filepath.Clean(v) != v) {
				return fmt.Errorf("%q is not a clean absolute path", v)
			}
			c.beatKey = v
			return nil
		}},
		{"receipts", "WARDEN_RECEIPTS", "", "receipts.jsonl of this host's own mailer: a digest that was sent is then known though the mailer stopped before it was asked; empty: not read", func(c *config, v string) error {
			if v != "" && (!filepath.IsAbs(v) || filepath.Clean(v) != v) {
				return fmt.Errorf("%q is not a clean absolute path", v)
			}
			c.receipts = v
			return nil
		}},
	}
}

func runSpec() cmdline.Spec {
	return cmdline.Spec{
		Name:    "warden run",
		Purpose: "Look at every row of this host each interval and say what is missing: to the textfile, the journal and a status file. It reads and reports; it starts, stops and restarts nothing.",
		Examples: []string{
			"warden run",
			"warden run --once --dry-run --host west",
		},
		Details: "Every option has a variable: WARDEN_ and the option's name in capitals, dashes as underscores.\nExit codes: 0 done, 1 it could not listen or could not write, or its listener stopped, 2 usage, 3 the registry or a setting does not hold (no restart mends 2 or 3).",
	}
}

// parseRun reads the flags and their variables into a config.
func parseRun(args []string, stdout, stderr io.Writer) (cfg config, code int, exit bool) {
	fs := flag.NewFlagSet("warden run", flag.ContinueOnError)
	list := settings()
	values := make([]*string, len(list))
	for i, s := range list {
		values[i] = fs.String(s.flag, s.def, fmt.Sprintf("%s (env %s)", s.help, s.env))
	}
	fs.BoolVar(&cfg.once, "once", false, "one cycle, then exit")
	fs.BoolVar(&cfg.dryRun, "dry-run", false, "one cycle: print what it found and write nothing, neither state nor textfile")
	s := runSpec()
	if code, exit := cmdline.ParseSet(fs, s, args, stdout, stderr); exit {
		return cfg, code, true
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	for i, st := range list {
		// The flag, else the variable, else the default; and for three of them
		// a default that is this host's own and so is not in --help.
		// A variable that is set to nothing says nothing on purpose: that is
		// how a drop-in switches a reader off.
		v := *values[i]
		env, set := os.LookupEnv(st.env)
		if set && !given[st.flag] {
			v = env
		}
		if v == "" && !given[st.flag] && !set {
			switch st.flag {
			case "host":
				v = defaultHost()
			case "state-dir":
				if v = os.Getenv("STATE_DIRECTORY"); v == "" {
					v = "/var/lib/unheaded/warden"
				}
			case "ca":
				v = os.Getenv("UNHEADED_TLS_CA_CERT")
			case "cert":
				v = os.Getenv("UNHEADED_TLS_CLIENT_CERT")
			case "key":
				v = os.Getenv("UNHEADED_TLS_CLIENT_KEY_FILE")
			}
		}
		if err := st.set(&cfg, v); err != nil {
			return cfg, cmdline.ReportUsageError(stderr, s, "--%s: %v", st.flag, err), true
		}
	}
	if (cfg.certFile == "") != (cfg.keyFile == "") {
		return cfg, cmdline.ReportUsageError(stderr, s, "--cert and --key go together: only one is set"), true
	}
	if cfg.statusFile == "" {
		cfg.statusFile = filepath.Join(cfg.stateDir, statusName)
	}
	if cfg.beatIdentity == "" {
		cfg.beatIdentity = wardenbeat.Identity(cfg.host)
	}
	if cfg.beatKey == "" {
		cfg.beatKey = filepath.Join(auth.DefaultKeyDir, cfg.beatIdentity+".key")
	}
	if err := cfg.checkBeat(); err != nil {
		return cfg, cmdline.ReportUsageError(stderr, s, "%v", err), true
	}
	// A warden that never checks must not look healthy.
	if cfg.interval < time.Second {
		return cfg, cmdline.ReportUsageError(stderr, s, "--interval: %s is shorter than a second", cfg.interval), true
	}
	return cfg, 0, false
}

func runRun(args []string, stdout, stderr io.Writer) int {
	cfg, code, exit := parseRun(args, stdout, stderr)
	if exit {
		return code
	}
	log := zerolog.New(stderr).With().Timestamp().Str("service", "warden").Logger()
	w, err := newWarden(cfg, log)
	if err != nil {
		// The registry, a row this host cannot judge, the CA: a fault of what
		// the warden was given, which no restart mends. The unit does not
		// restart on this code, so it is said once and the unit is failed.
		_, _ = fmt.Fprintln(stderr, "warden:", err)
		return exitUnfit
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return w.run(ctx, stdout)
}

// exitUnfit is the exit code for a registry or a setting that does not hold.
const exitUnfit = 3

// newWarden reads the registry and refuses to start on anything it could not
// judge honestly (buildPlan). It writes nothing.
func newWarden(cfg config, log zerolog.Logger) (*warden, error) {
	f, err := expectations.Load(cfg.registry, expectations.Options{LogSources: cfg.logSources})
	if err != nil {
		return nil, err
	}
	plan, err := buildPlan(f, cfg)
	if err != nil {
		return nil, fmt.Errorf("refusing to start:\n%w", err)
	}
	fetcher, err := newFetcher(cfg)
	if err != nil {
		return nil, err
	}
	w := &warden{
		cfg: cfg, file: f, plan: plan, log: log,
		systemctl: realSystemctl(cfg.systemctl, cfg.systemctlTimeout),
		get:       fetcher.get,
		now:       time.Now,
		bootInfo:  func() (string, int64, error) { return procBoot("/proc") },
		stat:      statIn,
		readText:  readCapped,
		records:   map[string]*record{},
	}
	if cfg.once || cfg.dryRun {
		return w, nil // one look, and nobody is told
	}
	b, err := newBeater(cfg, w, w.stale())
	if err != nil {
		return nil, err
	}
	if b != nil {
		w.beats, w.beater = b, b
	}
	return w, nil
}

// stale is how old the last cycle may be before it says nothing any more: for
// /health and /ready, and for a beat.
func (w *warden) stale() time.Duration { return 3*w.cfg.interval + w.budget() }

// restore takes up the state the last run left.
func (w *warden) restore() {
	var refused string
	w.records, w.stateFound, refused = loadState(w.cfg.stateDir, w.cfg.host, w.now().Unix(), w.cfg.clockSkew, w.plan)
	switch {
	case refused != "":
		w.stateRefused = true
		w.log.Error().Str("file", filepath.Join(w.cfg.stateDir, stateName)).Str("reason", refused).
			Msg("state file refused and put aside: first-seen times and hours up begin anew")
	case !w.stateFound:
		// A first start and a deleted file look alike; a person can tell which.
		w.log.Warn().Str("file", filepath.Join(w.cfg.stateDir, stateName)).
			Msg("no state file: a first start, or it was deleted. First-seen times and hours up begin now, and a row never seen running is not known until it runs")
	}
}

// finish writes a cycle down: the textfile and the status file, then the
// state. A failure is said once when it begins and once when it ends, not
// every cycle.
func (w *warden) finish(s snapshot) error {
	err := w.publish(s)
	if err == nil {
		err = saveState(w.cfg.stateDir, w.cfg.host, s.Ended, w.records)
	}
	switch {
	case err != nil && !w.saveFailed:
		w.log.Error().Err(err).Msg("the cycle could not be written down: the textfile's last-cycle time stands still until it can")
	case err == nil && w.saveFailed:
		w.log.Info().Msg("the cycle is written down again")
	}
	w.saveFailed = err != nil
	if w.beats != nil {
		// Told whether or not it could be written down: a full disk is no
		// reason for the other host to hear nothing. A beat that does not
		// arrive is the receiver's to notice.
		w.beats.Tell(s)
	}
	return err
}

// budget is the longest a cycle may take: four calls of systemctl, every
// address, probes at a time, and a few reads that hang.
func (w *warden) budget() time.Duration {
	urls := 0
	for _, it := range w.plan {
		switch it.via {
		case viaReady, viaPage, viaScrape, viaRelay, viaJob:
			urls++
		}
	}
	return 4*w.cfg.systemctlTimeout + time.Duration(urls/w.cfg.probes+1)*w.cfg.httpTimeout + 4*w.cfg.readTimeout + 5*time.Second
}

// run is `warden run`: 0 when ctx ended it, 1 when it could not listen, could
// not write, or its health listener stopped serving.
func (w *warden) run(ctx context.Context, stdout io.Writer) int {
	if w.cfg.dryRun {
		c, cancel := context.WithTimeout(ctx, w.budget())
		defer cancel()
		snap := w.cycle(c)
		if snap.aborted {
			return 1
		}
		printSnapshot(stdout, snap)
		return 0
	}
	w.restore()
	judgedRows := 0
	for _, it := range w.plan {
		if it.via != "" {
			judgedRows++
		}
	}
	w.log.Info().Str("host", w.cfg.host).Int("rows", len(w.plan)).Int("judged", judgedRows).Dur("interval", w.cfg.interval).Msg("warden started")
	once := func() error {
		c, cancel := context.WithTimeout(ctx, w.budget())
		defer cancel()
		snap := w.cycle(c)
		if snap.aborted {
			return errors.New("stopped in the middle of a cycle: nothing of it is written down")
		}
		return w.finish(snap)
	}
	if w.cfg.once {
		if err := once(); err != nil {
			return 1
		}
		return 0
	}
	h := &health{stale: w.stale(), skew: w.cfg.clockSkew, now: w.now, started: w.now()}
	ln, err := net.Listen("tcp", w.cfg.listen)
	if err != nil {
		w.log.Error().Err(err).Str("listen", w.cfg.listen).Msg("cannot listen")
		return 1
	}
	return w.watch(ctx, ln, h, once)
}

// watch looks at every row each interval while ln serves /health and /ready.
func (w *warden) watch(ctx context.Context, ln net.Listener, h *health, once func() error) int {
	srv := &http.Server{
		Handler:           h.mux(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    8 << 10,
	}
	// A warden nobody can ask is ended, so that systemd starts it anew.
	failed := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			failed <- err
		}
	}()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	told := make(chan struct{})
	go func() {
		defer close(told)
		if w.beater != nil {
			w.beater.run(ctx)
		}
	}()
	tick := time.NewTicker(w.cfg.interval)
	defer tick.Stop()
	for {
		h.begin()
		h.end(once() == nil)
		select {
		case err := <-failed:
			w.log.Error().Err(err).Msg("the health listener stopped: ending")
			cancel()
			<-told
			return 1
		case <-ctx.Done():
			// The goodbye first: it is what the stop time is for.
			<-told
			if w.beater != nil {
				w.beater.goodbye()
			}
			c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = srv.Shutdown(c)
			cancel()
			w.log.Info().Msg("warden stopped")
			return 0
		case <-tick.C:
		}
	}
}

// health is what the warden says of itself on its loopback listener. It is
// not healthy by being a process: a cycle must have begun not long ago, and
// for /ready one must have ended and been written down.
type health struct {
	stale   time.Duration
	skew    time.Duration
	now     func() time.Time
	started time.Time

	mu        sync.Mutex
	begun     time.Time
	ended     time.Time
	written   bool
	everEnded bool
}

func (h *health) begin() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.begun = h.now()
}

func (h *health) end(written bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ended, h.everEnded, h.written = h.now(), true, written
}

// recent reports whether at is no longer than stale ago. One further ahead
// than skew is not: the clock was set back, and it would be recent for as
// long as the step was.
func recent(at, now time.Time, stale, skew time.Duration) bool {
	age := now.Sub(at)
	return age <= stale && age >= -skew
}

// alive: a cycle began inside the stale limit.
func (h *health) alive() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	last := h.begun
	if last.IsZero() {
		last = h.started
	}
	return recent(last, h.now(), h.stale, h.skew)
}

// ready: a whole cycle has ended, was written down, and is not old.
func (h *health) ready() (bool, string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case !h.everEnded:
		return false, "no cycle has ended yet"
	case !h.written:
		return false, "the last cycle could not be written down"
	case !recent(h.ended, h.now(), h.stale, h.skew):
		return false, "the last cycle ended too long ago, or its end lies ahead of the clock"
	}
	return true, ""
}

func (h *health) mux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", httputil.ProbeMethods(func(rw http.ResponseWriter, _ *http.Request) {
		if !h.alive() {
			httputil.WriteJSON(rw, http.StatusServiceUnavailable, map[string]string{"status": "unhealthy", "reason": "no cycle has begun for too long"})
			return
		}
		httputil.WriteJSON(rw, http.StatusOK, map[string]string{"status": "ok"})
	}))
	mux.HandleFunc("/ready", httputil.ProbeMethods(func(rw http.ResponseWriter, _ *http.Request) {
		if ok, why := h.ready(); !ok {
			httputil.WriteJSON(rw, http.StatusServiceUnavailable, map[string]string{"status": "not ready", "reason": why})
			return
		}
		httputil.WriteJSON(rw, http.StatusOK, map[string]string{"status": "ready"})
	}))
	return mux
}
