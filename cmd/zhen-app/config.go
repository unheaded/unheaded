// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"unheaded/cmd/zhen-app/internal/listen"
	"unheaded/cmd/zhen-app/internal/ops"
	"unheaded/pkg/ports"
)

const (
	maxTimeout = 24 * time.Hour
	maxCap     = 64 << 20
	// maxAsk is zhen-agentd's own cap: it cuts a longer request short and
	// then cannot read it.
	maxAsk = 64 << 10
	// maxSaved keeps one saved text inside a tsvector (under 1 MiB), whose
	// words can take more room than the text did.
	maxSaved = 256 << 10
)

// config is every setting of the app, read once at start. The names are
// those the Python app read, so its environment file serves both.
type config struct {
	Socket       string
	AllowedHosts []string // past loopback, lower case

	VorURL, InferenceURL, AgentdURL string
	TLSCACert                       string // "": the system's roots

	Well wellConfig

	ProjectRoot string // "": no runbook routes

	Model          string
	LocalMaxTokens int
	TrustLevel     int
	ServedBy       string
	HealthTargets  []healthTarget

	VorTimeout, SourceTimeout, AskTimeout, RunbookTimeout, ModelSwitchTimeout,
	KanbanTimeout, SchedulerTimeout, ProbeTimeout time.Duration

	// StopGrace is how long a stopping app waits for what is running. It fits
	// inside the unit's TimeoutStopSec.
	StopGrace time.Duration

	MaxBodyBytes, MaxQuestionBytes, MaxFileBytes, MaxTurnBytes, MaxAskBytes int

	// MaxCalls is how many calls into zhen-agentd may run at once,
	// MaxCallsPerPerson how many of them for one person.
	MaxCalls, MaxCallsPerPerson int
	// CallsPerSecond is under zhen-agentd's own limit for one address
	// (-rate-limit), so that the emergency stop always has room there.
	CallsPerSecond int

	// MaxSearches is how many searches and contexts may run at once,
	// MaxSearchesPerPerson how many of them for one person. One can hold a
	// dozen sheets of 4 MiB.
	MaxSearches, MaxSearchesPerPerson int

	// MaxLargeAnswers is how many sheets and coloured bodies are in memory
	// at once. The unit's memory ceiling is measured with the default.
	MaxLargeAnswers int
}

// wellConfig is the Well as the role app_zhen. No password: no Well, and the
// app is read-only.
type wellConfig struct {
	Host            string
	Port            int
	User, Password  string
	Name, BoardName string
	SSLMode         string
	SSLRootCert     string
	Timeout         time.Duration // a statement's, and a dial's
	MaxSaved        int           // bytes of one saved text
}

// healthTarget is one service the status views probe.
type healthTarget struct{ Name, URL string }

// RunbooksDir is where the runbooks are, or "" without a project root.
func (c config) RunbooksDir() string {
	if c.ProjectRoot == "" {
		return ""
	}
	return filepath.Join(c.ProjectRoot, "runbooks")
}

// longestCall is the longest a request may wait for what it calls. A question
// is several calls: the status views, the Well's statements, the sources and
// the answer. Of the statements five are reads, which wait for the connection
// as long as they may run, and two are turns, which wait three times as long.
func (c config) longestCall() time.Duration {
	question := 2*c.ProbeTimeout + (5*2+2*4)*c.Well.Timeout + c.VorTimeout + c.AskTimeout
	return max(question, c.VorTimeout, c.SourceTimeout, c.AskTimeout, c.RunbookTimeout, c.ModelSwitchTimeout,
		c.KanbanTimeout, c.SchedulerTimeout, c.ProbeTimeout, c.Well.Timeout)
}

// lookupFunc is os.LookupEnv.
type lookupFunc func(string) (string, bool)

// retired are settings of the Python app that this one refuses: each chose
// something it does not do, and an operator who still sets one believes
// otherwise. ZHEN_BIND_ADDR is internal/listen's.
var retired = []struct{ key, why string }{
	{"ZHEN_PROXY_VIA_AGENTD", "every question goes through zhen-agentd's gate; there is no direct path to the model"},
	{"ZHEN_AGENTD_API_KEY", "the app holds no key; a call into zhen-agentd carries the logged-in person's token"},
	{"ZHEN_AGENTD_NO_AUTH", "a call into zhen-agentd always carries the logged-in person's token"},
}

// loadConfig reads and checks the settings. socket is the command line's,
// or "". The first bad setting is the error; it names the key, and never
// repeats a value that may hold a secret.
func loadConfig(socket string, lookup lookupFunc) (config, error) {
	e := &env{lookup: lookup}
	secure := e.str("UNHEADED_TLS_ENABLED", "") == "true"
	for _, r := range retired {
		if e.str(r.key, "") != "" {
			e.fail(r.key, "is retired: "+r.why+". Unset it")
		}
	}
	c := config{
		Socket:       socket,
		VorURL:       e.serviceURL("VOR_URL", loopbackURL("localhost", ports.ZhenVor)),
		InferenceURL: e.serviceURL("ZHEN_INFERENCE_URL", "http://localhost:8081"),
		AgentdURL:    e.serviceURL("ZHEN_AGENTD_URL", loopbackURL("localhost", ports.ZhenAgentd)),
		Well: wellConfig{
			Host:        e.str("ZHEN_DB_HOST", "localhost"),
			Port:        e.integer("ZHEN_DB_PORT", 5432, 1, 65535),
			User:        e.str("ZHEN_DB_USER", "app_zhen"),
			Password:    e.secret("ZHEN_DB_PASSWORD"),
			Name:        e.str("ZHEN_DB_NAME", "unheaded_zhen"),
			BoardName:   e.str("ZHEN_BOARD_DB_NAME", "unheaded_app"),
			SSLMode:     e.oneOf("ZHEN_DB_SSLMODE", "verify-full", "verify-ca", "require"),
			SSLRootCert: e.str("ZHEN_DB_SSLROOTCERT", ""),
			Timeout:     e.duration("ZHEN_DB_TIMEOUT", 5*time.Second),
			MaxSaved:    e.integer("ZHEN_MAX_SAVED_BYTES", 32<<10, 1, maxSaved),
		},
		ProjectRoot:    e.absPath("ZHEN_PROJECT_ROOT"),
		Model:          e.str("ZHEN_MODEL", "qwen2.5-coder-7b-instruct"),
		LocalMaxTokens: e.integer("ZHEN_LOCAL_MAX_TOKENS", 2048, 1, 1<<24),
		TrustLevel:     e.integer("ZHENAI_TRUST_LEVEL", 2, 1, 3),
		ServedBy:       e.str("ZHEN_SERVED_BY", "local llama-server"),
		HealthTargets:  e.targets("ZHEN_HEALTH_TARGETS", defaultHealthTargets(secure)),

		VorTimeout:         e.duration("ZHEN_VOR_TIMEOUT", 60*time.Second),
		SourceTimeout:      e.duration("ZHEN_SOURCE_TIMEOUT", 5*time.Second),
		AskTimeout:         e.duration("ZHEN_ASK_TIMEOUT", 300*time.Second),
		RunbookTimeout:     e.duration("ZHEN_RUNBOOK_TIMEOUT", 620*time.Second),
		ModelSwitchTimeout: e.duration("ZHEN_MODEL_SWITCH_TIMEOUT", 420*time.Second),
		KanbanTimeout:      e.duration("ZHEN_KANBAN_TIMEOUT", 60*time.Second),
		SchedulerTimeout:   e.duration("ZHEN_SCHEDULER_TIMEOUT", 30*time.Second),
		ProbeTimeout:       e.duration("ZHEN_PROBE_TIMEOUT", 2*time.Second),

		MaxBodyBytes:     e.integer("ZHEN_MAX_BODY_BYTES", 1<<20, 1, maxCap),
		MaxQuestionBytes: e.integer("ZHEN_MAX_QUESTION_BYTES", 8<<10, 1, maxCap),
		MaxFileBytes:     e.integer("ZHEN_MAX_FILE_BYTES", 24<<10, 1, maxCap),
		MaxTurnBytes:     e.integer("ZHEN_MAX_TURN_BYTES", 4<<10, 1, maxCap),
		MaxAskBytes:      e.integer("ZHEN_MAX_ASK_BYTES", 60<<10, 1, maxAsk),

		StopGrace:         e.duration("ZHEN_STOP_GRACE", 18*time.Second),
		MaxCalls:          e.integer("ZHEN_MAX_CALLS", 16, 1, 1<<10),
		MaxCallsPerPerson: e.integer("ZHEN_MAX_CALLS_PER_PERSON", 4, 1, 1<<10),

		CallsPerSecond: e.integer("ZHEN_CALLS_PER_SECOND", 8, 1, 1000),

		MaxLargeAnswers:      e.integer("ZHEN_MAX_LARGE_ANSWERS", 2, 1, 64),
		MaxSearches:          e.integer("ZHEN_MAX_SEARCHES", 4, 1, 64),
		MaxSearchesPerPerson: e.integer("ZHEN_MAX_SEARCHES_PER_PERSON", 2, 1, 64),
	}
	if c.Well.Password != "" && c.Well.SSLMode != "require" && c.Well.SSLRootCert == "" {
		e.fail("ZHEN_DB_SSLROOTCERT", "is not given, and ZHEN_DB_SSLMODE "+c.Well.SSLMode+" checks the database server against it: "+
			"name the CA's file, or choose ZHEN_DB_SSLMODE=require, which connects to whatever server answers")
	}
	for h := range strings.SplitSeq(e.str("ZHEN_ALLOWED_HOSTS", ""), ",") {
		if h = strings.ToLower(strings.TrimSpace(h)); h == "" {
			continue
		}
		// A port or a bracket would never match, and the browser's 403 would
		// say to set what is already set.
		if addr, err := netip.ParseAddr(h); err == nil && addr.Zone() == "" {
			h = addr.String() // as a browser spells it
		} else if err == nil || !hostName.MatchString(h) {
			e.fail("ZHEN_ALLOWED_HOSTS", fmt.Sprintf("holds names and addresses, with no port, no brackets, no zone and no scheme; got %q", h))
		}
		c.AllowedHosts = append(c.AllowedHosts, h)
	}
	// The deployment CA, for the services reached over https: the same two
	// settings every service reads.
	if secure {
		if c.TLSCACert = e.absPath("UNHEADED_TLS_CA_CERT"); c.TLSCACert == "" {
			e.fail("UNHEADED_TLS_ENABLED", "is true but UNHEADED_TLS_CA_CERT is not set")
		}
	}
	if e.err != nil {
		return config{}, e.err
	}
	getenv := func(k string) string { v, _ := lookup(k); return v }
	if socket != "" {
		return c, listen.CheckRetired(getenv)
	}
	var err error
	c.Socket, err = listen.Path(getenv)
	return c, err
}

func loopbackURL(host string, port int) string { return fmt.Sprintf("http://%s:%d", host, port) }

// defaultHealthTargets are on this host. Where the deployment has TLS on, so
// have they, and they answer no plain http.
func defaultHealthTargets(secure bool) []healthTarget {
	health := func(port int) string {
		u := loopbackURL("127.0.0.1", port) + "/health"
		if secure {
			u = "https" + strings.TrimPrefix(u, "http")
		}
		return u
	}
	return []healthTarget{
		{"kanban", health(ports.KanbanApp)},
		{"wiki", health(ports.WikiServer)},
		{"dashboard", health(ports.DashboardBackend)},
		{"wotan", health(ports.WotanHTTP)},
	}
}

// env reads settings and keeps the first error. Unset and blank both mean
// the default, but for a service URL, where blank is a mistake.
type env struct {
	lookup lookupFunc
	err    error
}

func (e *env) fail(key, why string) {
	if e.err == nil {
		e.err = errors.New(key + " " + why)
	}
}

func (e *env) str(key, def string) string {
	v, _ := e.lookup(key)
	if v = strings.TrimSpace(v); v == "" {
		return def
	}
	return v
}

// secret is the value as it stands: white space may be part of it.
func (e *env) secret(key string) string {
	v, _ := e.lookup(key)
	return v
}

func (e *env) integer(key string, def, low, high int) int {
	v := e.str(key, "")
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < low || n > high {
		e.fail(key, fmt.Sprintf("must be a whole number, %d to %d; got %q", low, high, v))
	}
	return n
}

func (e *env) duration(key string, def time.Duration) time.Duration {
	v := e.str(key, "")
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 || d > maxTimeout {
		e.fail(key, fmt.Sprintf("must be a time with its unit, over 0 and at most %s (90s, 5m); got %q", maxTimeout, v))
	}
	return d
}

// oneOf is one of the allowed words; the first is the default.
func (e *env) oneOf(key string, allowed ...string) string {
	v := e.str(key, allowed[0])
	if !slices.Contains(allowed, v) {
		e.fail(key, fmt.Sprintf("must be one of %s; got %q", strings.Join(allowed, ", "), v))
	}
	return v
}

// absPath is a cleaned absolute path, or "". A relative one would move with
// the working directory.
func (e *env) absPath(key string) string {
	v := e.str(key, "")
	if v == "" {
		return ""
	}
	if !filepath.IsAbs(v) {
		e.fail(key, fmt.Sprintf("must be an absolute path; got %q", v))
	}
	return filepath.Clean(v)
}

// serviceURL is a base URL without its trailing slash. The scheme is checked
// here, once, so no later call can be pointed at anything but http or https.
// The value is not repeated: one refused may hold a password.
func (e *env) serviceURL(key, def string) string {
	v, set := e.lookup(key)
	if !set {
		return def
	}
	if !httpURL(v) || strings.ContainsAny(v, "?#") {
		e.fail(key, "must be an http:// or https:// URL with a host, and no user, password, query or fragment")
	}
	return strings.TrimRight(v, "/")
}

// httpURL refuses any "@": a URL with a user in it carries a secret, and one
// whose password holds a "/" parses as another host with the rest as a path.
func httpURL(v string) bool {
	if strings.Contains(v, "@") {
		return false
	}
	u, err := url.Parse(v)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != ""
}

var hostName = regexp.MustCompile(`^[a-z0-9_]([a-z0-9._-]*[a-z0-9_])?$`)

var targetName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// targets reads name=url pairs, comma separated.
func (e *env) targets(key string, def []healthTarget) []healthTarget {
	v := e.str(key, "")
	if v == "" {
		return def
	}
	var out []healthTarget
	for pair := range strings.SplitSeq(v, ",") {
		name, target, _ := strings.Cut(strings.TrimSpace(pair), "=")
		twice := slices.ContainsFunc(out, func(h healthTarget) bool { return h.Name == name })
		if ops.OwnSlot(name) {
			e.fail(key, fmt.Sprintf("may not name a target %q: the status view has that name for something of its own", name))
			return nil
		}
		if !targetName.MatchString(name) || !httpURL(target) || twice {
			e.fail(key, "must be name=url pairs with commas between them: a name once, of a-z, 0-9, - and _, and an http:// or https:// URL with no user in it")
			return nil
		}
		out = append(out, healthTarget{Name: name, URL: target})
	}
	return out
}
