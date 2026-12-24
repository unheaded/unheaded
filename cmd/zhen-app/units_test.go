// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"unheaded/pkg/uids"
)

const (
	unitFile    = "../../deploy/systemd/unheaded-zhen-app.service"
	exampleFile = "../../deploy/systemd/zhen-app.env.example"
)

// directives reads KEY=value lines, every value per key, in order.
func directives(t *testing.T, path string) map[string][]string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for line := range strings.Lines(string(raw)) {
		line = strings.TrimSuffix(line, "\n")
		if line == "" || line[0] == '#' || line[0] == '[' {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			out[k] = append(out[k], v)
		}
	}
	return out
}

func one(t *testing.T, d map[string][]string, key string) string {
	t.Helper()
	if len(d[key]) != 1 {
		t.Fatalf("%s=%q, want exactly one", key, d[key])
	}
	return d[key][0]
}

// unitEnv is the unit's Environment= lines.
func unitEnv(unit map[string][]string) map[string]string {
	env := map[string]string{}
	for _, e := range unit["Environment"] {
		k, v, _ := strings.Cut(e, "=")
		env[k] = v
	}
	return env
}

// TestTheUnitStartsThisProgram on the socket the front dials, and nothing
// else under that name.
func TestTheUnitStartsThisProgram(t *testing.T) {
	unit := directives(t, unitFile)
	argv := strings.Fields(one(t, unit, "ExecStart"))
	if argv[0] != "/usr/local/bin/"+serviceName {
		t.Errorf("ExecStart runs %s", argv[0])
	}
	socket, err := parseFlags(argv[1:], io.Discard, io.Discard)
	if err != nil {
		t.Fatalf("the unit's flags do not parse: %v", err)
	}
	front := strings.Fields(one(t, directives(t, "../../deploy/systemd/unheaded-zhen-ui-front.service"), "ExecStart"))
	if i := slices.Index(front, "--socket"); i < 0 || i+1 == len(front) || front[i+1] != socket || !strings.HasPrefix(socket, "/run/") {
		t.Errorf("the app serves %q and the front is started with %v", socket, front)
	}
	if got := one(t, unit, "ReadWritePaths"); got != filepath.Dir(socket) {
		t.Errorf("ReadWritePaths=%s, want the socket's directory", got)
	}
	raw, err := os.ReadFile(unitFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(string(raw)), "python") {
		t.Error("the unit speaks of Python")
	}
	for _, key := range []string{"WorkingDirectory", "StateDirectory", "ExecStartPre", "ExecStartPost", "RuntimeDirectory", "SupplementaryGroups"} {
		if v, ok := unit[key]; ok {
			t.Errorf("%s=%v: the app needs none", key, v)
		}
	}
	if got := unit["WantedBy"]; len(got) != 1 || got[0] != "unheaded-zhen.target" {
		t.Errorf("WantedBy=%v, want the module's switch alone", got)
	}
	if v, ok := unit["RequiredBy"]; ok {
		t.Errorf("RequiredBy=%v", v)
	}
	// What the app works without, the unit does not require.
	if v, ok := unit["Requires"]; ok {
		t.Errorf("Requires=%v", v)
	}
	if !strings.Contains(one(t, unit, "Wants"), "unheaded-llama.service") {
		t.Error("the unit no longer brings the model with it")
	}
}

// TestTheUnitsSandbox (gate G13).
func TestTheUnitsSandbox(t *testing.T) {
	unit := directives(t, unitFile)
	if uid, err := uids.Lookup(serviceName); err != nil || uid != uids.ZhenApp {
		t.Fatalf("pkg/uids: %s is %d, %v", serviceName, uid, err)
	}
	for key, want := range map[string]string{
		"User": "unheaded-zhen-app", "Group": "unheaded-zhen-app", "UMask": "0007",
		"CapabilityBoundingSet": "", "AmbientCapabilities": "", "NoNewPrivileges": "yes",
		"SocketBindDeny": "any", "IPAddressDeny": "any", "IPAddressAllow": "localhost",
		"RestrictAddressFamilies": "AF_UNIX AF_INET AF_INET6",
		"ProtectSystem":           "strict", "ProtectHome": "yes", "PrivateTmp": "yes", "PrivateDevices": "yes",
		"MemoryDenyWriteExecute": "yes", "SystemCallArchitectures": "native", "MemorySwapMax": "0",
	} {
		if got := one(t, unit, key); got != want {
			t.Errorf("%s=%s, want %q", key, got, want)
		}
	}
	if v, ok := unit["SocketBindAllow"]; ok { // gate G12
		t.Errorf("SocketBindAllow=%v: the app binds no port", v)
	}
	filter := unit["SystemCallFilter"]
	if len(filter) != 2 || filter[0] != "@system-service" || !strings.HasPrefix(filter[1], "~") {
		t.Fatalf("SystemCallFilter=%q", filter)
	}
	for _, group := range []string{"@privileged", "@resources", "@reboot", "@module", "@swap"} {
		if !slices.Contains(strings.Fields(filter[1][1:]), group) {
			t.Errorf("SystemCallFilter does not deny %s", group)
		}
	}
}

// mebibytes reads 512M and 414MiB.
func mebibytes(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimSuffix(s, "iB"), "M"))
	if err != nil {
		t.Fatalf("%q is not in mebibytes", s)
	}
	return n
}

// TestTheUnitsMemory: the runtime collects before the kernel throttles, and
// that is before it kills. The ceiling was measured with the default number of
// large answers; a unit that raises one raises the other.
func TestTheUnitsMemory(t *testing.T) {
	unit := directives(t, unitFile)
	env := unitEnv(unit)
	most, high, soft := mebibytes(t, one(t, unit, "MemoryMax")), mebibytes(t, one(t, unit, "MemoryHigh")), mebibytes(t, env["GOMEMLIMIT"])
	if soft < 100 || soft >= high || high >= most {
		t.Errorf("GOMEMLIMIT %d, MemoryHigh %d, MemoryMax %d: want them in that order", soft, high, most)
	}
	for _, key := range []string{"ZHEN_MAX_LARGE_ANSWERS", "ZHEN_MAX_SEARCHES"} {
		if v, ok := env[key]; ok {
			t.Errorf("%s=%s: the unit's ceiling was measured with the default", key, v)
		}
	}
}

// TestTheUnitsSettings: the program takes what the unit sets, together with
// what the environment file holds, and finds its runbooks outside every home.
func TestTheUnitsSettings(t *testing.T) {
	unit := directives(t, unitFile)
	if got := one(t, unit, "EnvironmentFile"); got != "/etc/unheaded/zhen-app.env" {
		t.Errorf("EnvironmentFile=%s: without the file the app would run with no Well and no Host", got)
	}
	env := unitEnv(unit)
	for key := range env {
		if strings.HasPrefix(key, "AUTH_") || strings.HasPrefix(key, "ZHEN_DB_") || key == "HOME" {
			t.Errorf("Environment=%s: the front logs people in, and the Well is in the environment file", key)
		}
	}
	for key, v := range directives(t, exampleFile) {
		env[key] = v[0]
	}
	env["ZHEN_DB_HOST"], env["ZHEN_DB_PASSWORD"], env["ZHEN_ALLOWED_HOSTS"] = "127.0.0.1", "p", "zhen.test"
	cfg := mustLoad(t, env)
	if cfg.ProjectRoot != "/usr/local/share/unheaded/zhen" || cfg.TLSCACert != "/etc/unheaded/tls/ca.pem" ||
		cfg.Well.SSLMode != "verify-full" || cfg.Well.SSLRootCert != "/etc/unheaded/well-tls/ca.crt" {
		t.Errorf("root %q, CA %q, the Well %s by %q", cfg.ProjectRoot, cfg.TLSCACert, cfg.Well.SSLMode, cfg.Well.SSLRootCert)
	}
	for name, u := range map[string]string{"VOR_URL": cfg.VorURL, "ZHEN_INFERENCE_URL": cfg.InferenceURL, "ZHEN_AGENTD_URL": cfg.AgentdURL} {
		if !strings.HasPrefix(u, "http://127.0.0.1:") {
			t.Errorf("%s=%s, and the unit lets the app reach this host alone", name, u)
		}
	}
}

// settings are the keys that config.go reads, from its source, and
// retiredSettings those it refuses.
func settings(t *testing.T) (read, retiredSettings []string) {
	t.Helper()
	src, err := os.ReadFile("config.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(`\be\.\w+\("([A-Z][A-Z0-9_]+)"`).FindAllSubmatch(src, -1) {
		if key := string(m[1]); !slices.Contains(read, key) {
			read = append(read, key)
		}
	}
	for _, r := range retired {
		retiredSettings = append(retiredSettings, r.key)
	}
	if len(read) < 35 {
		t.Fatalf("only %d settings found in config.go", len(read))
	}
	return append(read, "ZHEN_UI_SOCKET"), append(retiredSettings, "ZHEN_BIND_ADDR")
}

// TestEverySettingIsWrittenDown: each has a row in the wiki's table with the
// default the program has, and stands in the example of the environment file,
// but for those that the unit sets. The example gives no value to a secret.
func TestEverySettingIsWrittenDown(t *testing.T) {
	wiki, err := os.ReadFile("../../wiki/Zhen-AI.md")
	if err != nil {
		t.Fatal(err)
	}
	example, err := os.ReadFile(exampleFile)
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile("config.go")
	if err != nil {
		t.Fatal(err)
	}
	inUnit := unitEnv(directives(t, unitFile))
	read, gone := settings(t)
	for _, key := range read {
		row := regexp.MustCompile("(?m)^\\| [^|\n]*`" + key + "`[^|\n]*\\| ([^|\n]*) \\|").FindSubmatch(wiki)
		if row == nil {
			t.Errorf("wiki/Zhen-AI.md has no row for %s", key)
			continue
		}
		// Where the default is a plain literal, the row has it.
		if d := regexp.MustCompile(`\("` + key + `", (\d+), \d+, `).FindSubmatch(src); d != nil && !strings.Contains(string(row[1]), string(d[1])) {
			t.Errorf("%s is %s by default; its row says %s", key, d[1], row[1])
		}
		if d := regexp.MustCompile(`\("` + key + `", (\d+)\*time\.Second\)`).FindSubmatch(src); d != nil && !strings.Contains(string(row[1]), string(d[1])+"s") {
			t.Errorf("%s is %ss by default; its row says %s", key, d[1], row[1])
		}
		if d := regexp.MustCompile(`\("` + key + `", (\d+)<<(\d+), `).FindSubmatch(src); d != nil {
			n, _ := strconv.Atoi(string(d[1]))
			shift, _ := strconv.Atoi(string(d[2]))
			want := strconv.Itoa(n) + map[int]string{10: " KiB", 20: " MiB"}[shift]
			if !strings.Contains(string(row[1]), want) {
				t.Errorf("%s is %s by default; its row says %s", key, want, row[1])
			}
		}
		if key == "ZHEN_UI_SOCKET" { // the unit's --socket wins over it
			continue
		}
		if _, ok := inUnit[key]; !ok && !regexp.MustCompile(`(?m)^(# )?`+key+`=`).Match(example) {
			t.Errorf("%s has no line for %s", filepath.Base(exampleFile), key)
		}
	}
	for _, key := range gone {
		if !strings.Contains(string(wiki), "`"+key+"`") {
			t.Errorf("wiki/Zhen-AI.md does not say that %s is retired", key)
		}
		if strings.Contains(string(example), key+"=") {
			t.Errorf("%s offers %s, which stops the program", filepath.Base(exampleFile), key)
		}
	}
	if regexp.MustCompile(`(?m)^#? ?ZHEN_DB_PASSWORD=.+$`).Match(example) {
		t.Error("the example gives ZHEN_DB_PASSWORD a value")
	}
}
