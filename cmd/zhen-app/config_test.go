// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"unheaded/cmd/zhen-app/internal/listen"
	"unheaded/pkg/cmdline"
	"unheaded/pkg/ports"
)

func lookup(kv map[string]string) lookupFunc {
	return func(k string) (string, bool) { v, ok := kv[k]; return v, ok }
}

func load(kv map[string]string) (config, error) { return loadConfig("", lookup(kv)) }

func mustLoad(t *testing.T, kv map[string]string) config {
	t.Helper()
	cfg, err := load(kv)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// refuses checks that a setting stops the program with an error that names it.
func refuses(t *testing.T, key, value string, says ...string) {
	t.Helper()
	_, err := load(map[string]string{key: value})
	if err == nil {
		t.Errorf("%s=%q was taken", key, value)
		return
	}
	for _, want := range append(says, key) {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%s=%q: the error does not say %q: %v", key, value, want, err)
		}
	}
	if strings.Contains(err.Error(), "\n") {
		t.Errorf("%s=%q: the error is more than one line: %q", key, value, err)
	}
}

// ── service URLs (raft/tests/test_zhen_url_scheme.py) ───────────────────

var urlSettings = map[string]func(config) string{
	"VOR_URL":            func(c config) string { return c.VorURL },
	"ZHEN_INFERENCE_URL": func(c config) string { return c.InferenceURL },
	"ZHEN_AGENTD_URL":    func(c config) string { return c.AgentdURL },
}

func TestAServiceURLIsHTTPOrTheProgramStops(t *testing.T) {
	for key := range urlSettings {
		for _, bad := range []string{"file:///etc/passwd", "ftp://example.test/x", "data:,x", "/etc/passwd", "", "http://", "localhost:20110", "http://a b/", "http://[::1"} {
			refuses(t, key, bad)
		}
	}
}

func TestAnHTTPServiceURLIsTaken(t *testing.T) {
	for key, get := range urlSettings {
		for _, good := range []string{"http://localhost:20110", "https://vor.test"} {
			if got := get(mustLoad(t, map[string]string{key: good})); got != good {
				t.Errorf("%s=%s reads %q", key, good, got)
			}
		}
		if got := get(mustLoad(t, map[string]string{key: "http://localhost:20110/"})); got != "http://localhost:20110" {
			t.Errorf("%s: a trailing slash reads %q", key, got)
		}
	}
	cfg := mustLoad(t, nil)
	if cfg.VorURL != "http://localhost:20110" || cfg.InferenceURL != "http://localhost:8081" || cfg.AgentdURL != "http://localhost:20111" {
		t.Errorf("defaults: %q %q %q", cfg.VorURL, cfg.InferenceURL, cfg.AgentdURL)
	}
}

// TestServiceURLsGoThroughTheGuard: every setting this program reads whose
// name says it is a URL is one of the three the guard's tests walk, so a new
// one is added there or fails here.
func TestServiceURLsGoThroughTheGuard(t *testing.T) {
	src, err := os.ReadFile("config.go")
	if err != nil {
		t.Fatal(err)
	}
	all := regexp.MustCompile(`"([A-Z_]+_URL)"`).FindAllStringSubmatch(string(src), -1)
	guarded := regexp.MustCompile(`e\.serviceURL\("([A-Z_]+_URL)"`).FindAllStringSubmatch(string(src), -1)
	names := func(m [][]string) []string {
		var out []string
		for _, s := range m {
			out = append(out, s[1])
		}
		slices.Sort(out)
		return out
	}
	want := slices.Sorted(maps.Keys(urlSettings))
	if !slices.Equal(names(all), want) || !slices.Equal(names(guarded), want) {
		t.Errorf("URL settings %v, through the guard %v, want %v", names(all), names(guarded), want)
	}
}

func TestAURLsErrorDoesNotRepeatIt(t *testing.T) {
	const canary = "canary-4417"
	for _, v := range []string{
		"ftp://h/" + canary, "http://h\x7f/" + canary, canary,
		// A user or a password: refused, however it reads. The second and
		// third parse as the host bob:4417 and as a path.
		"http://u:" + canary + "@h/", "http://bob:4417/" + canary + "@h/", "http://h/" + canary + "@x", "http://" + canary + "@h",
		"http://u:p%2F" + canary + "@h/", "http://h/?token=" + canary, "http://h/#" + canary,
	} {
		for key := range urlSettings {
			_, err := load(map[string]string{key: v})
			if err == nil || strings.Contains(err.Error(), canary) || strings.Contains(err.Error(), "4417") || !strings.Contains(err.Error(), key) {
				t.Errorf("%s=%s: %v", key, v, err)
			}
		}
		if strings.Contains(v, "?") || strings.Contains(v, "#") {
			continue // a health target is asked as it is written
		}
		_, err := load(map[string]string{"ZHEN_HEALTH_TARGETS": "a=" + v})
		if err == nil || strings.Contains(err.Error(), canary) {
			t.Errorf("ZHEN_HEALTH_TARGETS=a=%s: %v", v, err)
		}
	}
}

// ── the project root (raft/tests/test_zhen_paths.py) ────────────────────

func TestEverythingSitsUnderTheProjectRoot(t *testing.T) {
	cfg := mustLoad(t, map[string]string{"ZHEN_PROJECT_ROOT": "/srv/zhen-root"})
	if cfg.ProjectRoot != "/srv/zhen-root" || cfg.RunbooksDir() != "/srv/zhen-root/runbooks" {
		t.Errorf("root %q, runbooks %q", cfg.ProjectRoot, cfg.RunbooksDir())
	}
}

func TestAnUnsetRootMeansNoRunbooks(t *testing.T) { // X7
	for _, env := range []map[string]string{
		{"HOME": "/home/someone"},
		{"HOME": "/home/someone", "ZHEN_PROJECT_ROOT": ""},
		{"HOME": "/home/someone", "ZHEN_PROJECT_ROOT": "  "},
	} {
		if cfg := mustLoad(t, env); cfg.ProjectRoot != "" || cfg.RunbooksDir() != "" {
			t.Errorf("%v: root %q, runbooks %q", env, cfg.ProjectRoot, cfg.RunbooksDir())
		}
	}
}

func TestATrailingSlashIsTheSameRoot(t *testing.T) {
	if got := mustLoad(t, map[string]string{"ZHEN_PROJECT_ROOT": "/srv/zhen-root/"}).RunbooksDir(); got != "/srv/zhen-root/runbooks" {
		t.Error(got)
	}
}

func TestARootThatIsNotAbsoluteStopsTheProgram(t *testing.T) {
	for _, bad := range []string{"relative/root", "./x", "~/tmp/unheaded"} {
		refuses(t, "ZHEN_PROJECT_ROOT", bad)
	}
}

func TestNoFileNamesAHomeDirectory(t *testing.T) {
	err := filepath.WalkDir(".", func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		b, err := os.ReadFile(path)
		for _, bad := range []string{"/home/", "UserHomeDir", `"HOME"`, `"~`} {
			if strings.Contains(string(b), bad) {
				t.Errorf("%s holds %s", path, bad)
			}
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// ── retired settings ────────────────────────────────────────────────────

func TestARetiredSettingStopsTheProgram(t *testing.T) { // X10
	for _, v := range []string{"0", "false", "no", "off", "1", "true"} {
		refuses(t, "ZHEN_PROXY_VIA_AGENTD", v, "retired")
	}
	refuses(t, "ZHEN_AGENTD_NO_AUTH", "1", "retired")
	refuses(t, "ZHEN_AGENTD_API_KEY", "uhk_canary-4417", "retired")
	refuses(t, "ZHEN_BIND_ADDR", "10.10.20.1", "retired")
	if _, err := load(map[string]string{"ZHEN_AGENTD_API_KEY": "canary-4417"}); err == nil || strings.Contains(err.Error(), "canary") {
		t.Errorf("the error repeats the key: %v", err)
	}
	// Set to nothing is not set: an env file may hold the bare name.
	mustLoad(t, map[string]string{"ZHEN_PROXY_VIA_AGENTD": "", "ZHEN_AGENTD_API_KEY": " ", "ZHEN_AGENTD_NO_AUTH": "", "ZHEN_BIND_ADDR": ""})
	// The command line does not get round the retired address.
	if _, err := loadConfig("/run/x/app.sock", lookup(map[string]string{"ZHEN_BIND_ADDR": "::"})); err == nil {
		t.Error("--socket hid ZHEN_BIND_ADDR")
	}
}

// TestTheFrontsLoginSettingsDoNotStopIt: the front logs people in, but the
// env file and the unit are shared with the Python app while it can be
// rolled back to.
func TestTheFrontsLoginSettingsDoNotStopIt(t *testing.T) {
	mustLoad(t, map[string]string{
		"AUTH_ISSUER_URL": "https://auth:19020", "AUTH_BFF_USER_LOGIN_FAILURES": "x",
		"AUTH_SESSION_STORE": "well", "FLASK_SECRET_KEY": "x",
	})
}

// ── every other setting ─────────────────────────────────────────────────

func TestTheDefaults(t *testing.T) {
	cfg := mustLoad(t, nil)
	want := config{
		Socket: listen.DefaultSocket,
		VorURL: "http://localhost:20110", InferenceURL: "http://localhost:8081", AgentdURL: "http://localhost:20111",
		Well: wellConfig{Host: "localhost", Port: 5432, User: "app_zhen", Name: "unheaded_zhen", BoardName: "unheaded_app",
			SSLMode: "verify-full", Timeout: 5 * time.Second},
		Model: "qwen2.5-coder-7b-instruct", LocalMaxTokens: 2048, TrustLevel: 2, ServedBy: "local llama-server",
		VorTimeout: 60 * time.Second, SourceTimeout: 5 * time.Second, AskTimeout: 300 * time.Second,
		RunbookTimeout: 620 * time.Second, ModelSwitchTimeout: 420 * time.Second, KanbanTimeout: 60 * time.Second,
		SchedulerTimeout: 30 * time.Second, ProbeTimeout: 2 * time.Second,
		MaxBodyBytes: 1 << 20, MaxQuestionBytes: 8 << 10, MaxFileBytes: 24 << 10, MaxTurnBytes: 4 << 10, MaxAskBytes: 60 << 10, MaxSavedBytes: 32 << 10,
		StopGrace: 18 * time.Second, MaxCalls: 16, MaxCallsPerPerson: 4,
		MaxLargeAnswers: 2, CallsPerSecond: 8, MaxSearches: 4, MaxSearchesPerPerson: 2,
	}
	targets := cfg.HealthTargets
	cfg.HealthTargets = nil
	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("got  %+v\nwant %+v", cfg, want)
	}
	if ports.KanbanApp != 20001 || len(targets) != 4 || targets[0] != (healthTarget{Name: "kanban", URL: "http://127.0.0.1:20001/health"}) {
		t.Errorf("health targets %+v", targets)
	}
	var names []string
	for _, h := range targets {
		names = append(names, h.Name)
	}
	if !slices.Equal(names, []string{"kanban", "wiki", "dashboard", "wotan"}) {
		t.Errorf("health targets %v", names)
	}
}

// TestTheHealthTargetsFollowTheDeploymentsTLS: with it on, the services speak
// no plain http.
func TestTheHealthTargetsFollowTheDeploymentsTLS(t *testing.T) {
	cfg := mustLoad(t, map[string]string{"UNHEADED_TLS_ENABLED": "true", "UNHEADED_TLS_CA_CERT": "/etc/ca.pem"})
	if want := (healthTarget{Name: "wotan", URL: "https://127.0.0.1:18000/health"}); len(cfg.HealthTargets) != 4 || cfg.HealthTargets[3] != want {
		t.Errorf("%+v", cfg.HealthTargets)
	}
}

func TestTheSettingsAreRead(t *testing.T) {
	cfg := mustLoad(t, map[string]string{
		"ZHEN_UI_SOCKET": "/run/x/app.sock", "ZHEN_ALLOWED_HOSTS": " West.LAN ,, 10.10.20.1, FD00:0:0::1, a_b-c.lan",
		"UNHEADED_TLS_ENABLED": "true", "UNHEADED_TLS_CA_CERT": "/etc/ca.pem",
		"ZHEN_DB_HOST": "well.test", "ZHEN_DB_PORT": "6432", "ZHEN_DB_USER": "u", "ZHEN_DB_PASSWORD": "p", "ZHEN_DB_NAME": "n",
		"ZHEN_BOARD_DB_NAME": "b", "ZHEN_DB_SSLMODE": "verify-full", "ZHEN_DB_SSLROOTCERT": "/etc/well.crt", "ZHEN_DB_TIMEOUT": "9s",
		"ZHEN_MODEL": "m", "ZHEN_LOCAL_MAX_TOKENS": "4096", "ZHENAI_TRUST_LEVEL": "3", "ZHEN_SERVED_BY": "a big box",
		"ZHEN_HEALTH_TARGETS": "a=http://h:1/health, b-2=https://h2/x?y=z",
		"ZHEN_VOR_TIMEOUT":    "1s", "ZHEN_SOURCE_TIMEOUT": "2s", "ZHEN_ASK_TIMEOUT": "3s", "ZHEN_RUNBOOK_TIMEOUT": "4s",
		"ZHEN_MODEL_SWITCH_TIMEOUT": "5s", "ZHEN_KANBAN_TIMEOUT": "6s", "ZHEN_SCHEDULER_TIMEOUT": "7s", "ZHEN_PROBE_TIMEOUT": "8s",
		"ZHEN_MAX_BODY_BYTES": "1", "ZHEN_MAX_QUESTION_BYTES": "2", "ZHEN_MAX_FILE_BYTES": "3", "ZHEN_MAX_ASK_BYTES": "4", "ZHEN_MAX_SAVED_BYTES": "5",
		"ZHEN_MAX_TURN_BYTES": "6", "ZHEN_STOP_GRACE": "9s", "ZHEN_MAX_CALLS": "7", "ZHEN_MAX_CALLS_PER_PERSON": "8",
		"ZHEN_MAX_LARGE_ANSWERS": "9", "ZHEN_CALLS_PER_SECOND": "10", "ZHEN_MAX_SEARCHES": "11", "ZHEN_MAX_SEARCHES_PER_PERSON": "12",
	})
	if !slices.Equal(cfg.AllowedHosts, []string{"west.lan", "10.10.20.1", "fd00::1", "a_b-c.lan"}) {
		t.Errorf("hosts %q", cfg.AllowedHosts)
	}
	if !slices.Equal(cfg.HealthTargets, []healthTarget{{"a", "http://h:1/health"}, {"b-2", "https://h2/x?y=z"}}) {
		t.Errorf("health targets %+v", cfg.HealthTargets)
	}
	cfg.AllowedHosts, cfg.HealthTargets = nil, nil
	want := config{
		Socket: "/run/x/app.sock", TLSCACert: "/etc/ca.pem",
		VorURL: "http://localhost:20110", InferenceURL: "http://localhost:8081", AgentdURL: "http://localhost:20111",
		Well: wellConfig{Host: "well.test", Port: 6432, User: "u", Password: "p", Name: "n", BoardName: "b",
			SSLMode: "verify-full", SSLRootCert: "/etc/well.crt", Timeout: 9 * time.Second},
		Model: "m", LocalMaxTokens: 4096, TrustLevel: 3, ServedBy: "a big box",
		VorTimeout: time.Second, SourceTimeout: 2 * time.Second, AskTimeout: 3 * time.Second, RunbookTimeout: 4 * time.Second,
		ModelSwitchTimeout: 5 * time.Second, KanbanTimeout: 6 * time.Second, SchedulerTimeout: 7 * time.Second, ProbeTimeout: 8 * time.Second,
		MaxBodyBytes: 1, MaxQuestionBytes: 2, MaxFileBytes: 3, MaxAskBytes: 4, MaxSavedBytes: 5,
		MaxTurnBytes: 6, StopGrace: 9 * time.Second, MaxCalls: 7, MaxCallsPerPerson: 8,
		MaxLargeAnswers: 9, CallsPerSecond: 10, MaxSearches: 11, MaxSearchesPerPerson: 12,
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("got  %+v\nwant %+v", cfg, want)
	}
}

func TestABadSettingStopsTheProgram(t *testing.T) {
	for key, bad := range map[string][]string{
		"ZHEN_UI_SOCKET":            {"app.sock", "127.0.0.1:20103"},
		"ZHEN_ALLOWED_HOSTS":        {"[fd00::1]", "zhen.lan:20103", "10.10.20.1:20103", "ok.lan,https://zhen.lan", "a b", "u@h", "zhen.lan/", "*", "fe80::1%eth0"},
		"ZHEN_DB_PORT":              {"0", "65536", "-1", "five"},
		"ZHEN_DB_SSLMODE":           {"disable", "allow", "prefer", "REQUIRE", "x"},
		"ZHEN_LOCAL_MAX_TOKENS":     {"0", "-1", "many"},
		"ZHENAI_TRUST_LEVEL":        {"0", "4", "two"},
		"ZHEN_HEALTH_TARGETS":       {"kanban", "kanban=file:///etc/passwd", "=http://h/", "a b=http://h/", "a=http://h/,a=http://i/", ",", "a=http://h/,webui=http://i/", "vor=http://h/"},
		"ZHEN_ASK_TIMEOUT":          {"0s", "-1s", "300", "soon", "25h"},
		"ZHEN_PROBE_TIMEOUT":        {"0"},
		"ZHEN_DB_TIMEOUT":           {"0s", "5"},
		"ZHEN_MAX_BODY_BYTES":       {"0", "-1", "1MiB", "1000000000000"},
		"ZHEN_MAX_SAVED_BYTES":      {"0", "262145"}, // a tsvector holds under 1 MiB
		"ZHEN_MAX_ASK_BYTES":        {"0", "65537"},  // the daemon reads 64 KiB
		"ZHEN_STOP_GRACE":           {"0s", "18"},
		"ZHEN_MAX_CALLS":            {"0", "-1", "1025"},
		"ZHEN_MAX_CALLS_PER_PERSON": {"0"},
		"ZHEN_MAX_LARGE_ANSWERS":    {"0", "-1", "65", "two"},
		"ZHEN_CALLS_PER_SECOND":     {"0", "-1", "1001", "1.5"},
		"ZHEN_MAX_SEARCHES":         {"0", "65"},

		"ZHEN_MAX_SEARCHES_PER_PERSON": {"0", "65"},
	} {
		for _, v := range bad {
			refuses(t, key, v)
		}
	}
	refuses(t, "UNHEADED_TLS_ENABLED", "true", "UNHEADED_TLS_CA_CERT")
	if cfg := mustLoad(t, map[string]string{"UNHEADED_TLS_ENABLED": "false", "UNHEADED_TLS_CA_CERT": "/x"}); cfg.TLSCACert != "" {
		t.Error("a CA is used with TLS off")
	}
}

// TestTheWellIsVerifiedUnlessToldOtherwise: with a password, a mode that
// checks the server's certificate needs the CA to check it against.
func TestTheWellIsVerifiedUnlessToldOtherwise(t *testing.T) {
	for _, mode := range []string{"", "verify-full", "verify-ca"} {
		if _, err := load(map[string]string{"ZHEN_DB_PASSWORD": "canary-7731", "ZHEN_DB_SSLMODE": mode}); err == nil ||
			!strings.Contains(err.Error(), "ZHEN_DB_SSLROOTCERT") || strings.Contains(err.Error(), "canary") {
			t.Errorf("mode %q and no CA: %v", mode, err)
		}
	}
	if c := mustLoad(t, map[string]string{"ZHEN_DB_PASSWORD": "p", "ZHEN_DB_SSLROOTCERT": "/ca.crt"}); c.Well.SSLMode != "verify-full" {
		t.Errorf("mode %q", c.Well.SSLMode)
	}
	if c := mustLoad(t, map[string]string{"ZHEN_DB_PASSWORD": "p", "ZHEN_DB_SSLMODE": "require"}); c.Well.SSLMode != "require" {
		t.Errorf("mode %q", c.Well.SSLMode)
	}
}

// ── the command line ────────────────────────────────────────────────────

func TestTheSocketFlag(t *testing.T) {
	var out, errOut bytes.Buffer
	env := lookup(map[string]string{"ZHEN_UI_SOCKET": "/run/env/app.sock"})
	for _, c := range []struct {
		args []string
		want string
	}{
		{nil, "/run/env/app.sock"},
		{[]string{"--socket", "/run/flag/app.sock"}, "/run/flag/app.sock"},
	} {
		socket, err := parseFlags(c.args, &out, &errOut)
		if err != nil {
			t.Fatal(err)
		}
		if cfg, err := loadConfig(socket, env); err != nil || cfg.Socket != c.want {
			t.Errorf("%v: socket %q, %v", c.args, cfg.Socket, err)
		}
	}
	for _, bad := range []string{"", "app.sock", "127.0.0.1:20103", "/run/x/../app.sock"} {
		if _, err := parseFlags([]string{"--socket", bad}, &out, &errOut); err == nil || !strings.Contains(err.Error(), "--socket") {
			t.Errorf("--socket %q: %v", bad, err)
		}
	}
}

func TestTheCommandLine(t *testing.T) {
	for _, c := range []struct {
		args   []string
		code   int
		stdout string
		stderr string
	}{
		{[]string{"--version"}, 0, "zhen-app (unheaded) ", ""},
		{[]string{"--help"}, 0, "Usage: zhen-app", ""},
		{[]string{"--man"}, 0, ".TH", ""},
		{[]string{"--nope"}, 2, "", "zhen-app: unrecognized option '--nope'\nTry 'zhen-app --help' for more information.\n"},
		{[]string{"extra"}, 2, "", "zhen-app: extra operand 'extra'\nTry 'zhen-app --help' for more information.\n"},
	} {
		var out, errOut bytes.Buffer
		_, err := parseFlags(c.args, &out, &errOut)
		var exit *cmdline.ExitError
		if !errors.As(err, &exit) || exit.Code != c.code {
			t.Errorf("%v: %v, want exit %d", c.args, err, c.code)
		}
		if !strings.HasPrefix(out.String(), c.stdout) || (c.stdout == "") != (out.Len() == 0) || errOut.String() != c.stderr {
			t.Errorf("%v: stdout %q, stderr %q", c.args, out.String(), errOut.String())
		}
	}
}

// TestAQuestionMayTakeAsLongAsItsParts: the server gives up on a response at
// longestCall and a little more, and it must not before the parts have.
func TestAQuestionMayTakeAsLongAsItsParts(t *testing.T) {
	c := config{VorTimeout: 3 * time.Second, AskTimeout: 5 * time.Second, ProbeTimeout: time.Millisecond}
	c.Well.Timeout = time.Second
	// Five reads, each waiting its turn and then running, and two turns, which
	// wait three times as long (internal/well).
	if got, want := c.longestCall(), 26*time.Second+2*time.Millisecond; got != want {
		t.Errorf("%s, want %s", got, want)
	}
}
