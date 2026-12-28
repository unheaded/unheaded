// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// Package tests reads the NixOS container definitions under nix/ as text and
// checks that they agree with each other: addresses, ports, memory ceilings,
// start order, the gateway's upstreams and the hardening every service has.
// Nothing here evaluates Nix, starts a container or opens a connection.
// Test files only.
package tests

import (
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// container is what one definition must say.
type container struct {
	file   string
	unit   string // systemd unit that runs the service
	ip     string
	port   string // unheaded.networking.servicePort
	memory string
	after  string // the unit it waits for, besides the network
}

var containers = []container{
	{"wotan.nix", "wotan", "10.10.10.10", "18001", "1G", ""},
	{"timeguru-service.nix", "timeguru", "10.10.10.20", "19000", "256M", "wotan.service"},
	{"developer-service.nix", "developer", "10.10.10.24", "19004", "256M", "wotan.service"},
	{"kanban-app.nix", "kanban-app", "10.10.10.200", "20001", "512M", "timeguru.service"},
	{"dashboard-app.nix", "dashboard-app", "10.10.10.201", "20000", "1G", "wotan.service"},
	{"cuirass.nix", "cuirass", "10.10.10.5", "19006", "1G", "wotan.service"},
	{"gateway.nix", "gateway", "10.10.10.100", "443", "512M", "unheaded-cert-generate.service"},
}

// readNix returns a file under nix/ without its comments: a directive that is
// commented out is not there. A # opens a comment at the start of a line or
// after a blank; inside a ” string that also drops shell comments.
func readNix(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	return regexp.MustCompile(`(?m)(^|\s)#.*$`).ReplaceAllString(string(data), "$1")
}

// block returns the text between the braces that open right after head.
func block(t *testing.T, src, head string) string {
	t.Helper()
	_, rest, ok := strings.Cut(src, head+" = {")
	if !ok {
		t.Fatalf("no %q block", head)
	}
	depth := 1
	for i, c := range rest {
		switch c {
		case '{':
			depth++
		case '}':
			if depth--; depth == 0 {
				return rest[:i]
			}
		}
	}
	t.Fatalf("the %q block never closes", head)
	return ""
}

// value returns what is assigned to key, without quotes; "" when nothing is.
func value(src, key string) string {
	m := regexp.MustCompile(`(?m)^\s*` + regexp.QuoteMeta(key) + `\s*=\s*([^;]*);`).FindStringSubmatch(src)
	if m == nil {
		return ""
	}
	return strings.Trim(strings.TrimSpace(m[1]), `"`)
}

func TestContainersSayWhatTheyShould(t *testing.T) {
	for _, c := range containers {
		t.Run(c.file, func(t *testing.T) {
			src := readNix(t, "containers/"+c.file)
			net := block(t, src, "unheaded.networking")
			unit := block(t, src, "systemd.services."+c.unit)
			hard := block(t, src, "unheaded.hardening")

			for _, f := range []struct{ what, got, want string }{
				{"serviceIP", value(net, "serviceIP"), c.ip},
				{"servicePort", value(net, "servicePort"), c.port},
				{"MemoryMax", value(unit, "MemoryMax"), c.memory},
				{"hardening.serviceName", value(hard, "serviceName"), c.unit},
			} {
				if f.got != f.want {
					t.Errorf("%s = %q, want %q", f.what, f.got, f.want)
				}
			}
			ports := strings.Fields(strings.Trim(value(hard, "allowedPorts"), "[]"))
			if !slices.Contains(ports, c.port) {
				t.Errorf("the firewall opens %v, not the service's port %s", ports, c.port)
			}
			if c.after != "" && !strings.Contains(value(unit, "after"), `"`+c.after+`"`) {
				t.Errorf("after = %s, want %s in it", value(unit, "after"), c.after)
			}
		})
	}
}

func TestAddressesAreUniqueAndOnTheBridge(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "containers", "*.nix"))
	if err != nil || len(files) < len(containers) {
		t.Fatalf("containers: %d files, %v", len(files), err)
	}
	bridge := netip.MustParsePrefix("10.10.10.0/24")
	seen := map[string]string{}
	for _, f := range files {
		name := filepath.Base(f)
		m := regexp.MustCompile(`serviceIP\s*=\s*"([^"]*)"`).FindStringSubmatch(readNix(t, "containers/"+name))
		if m == nil {
			continue
		}
		if ip, err := netip.ParseAddr(m[1]); err != nil || !bridge.Contains(ip) {
			t.Errorf("%s: %q is not an address on %s", name, m[1], bridge)
		}
		if other, taken := seen[m[1]]; taken {
			t.Errorf("%s and %s both have %s", other, name, m[1])
		}
		seen[m[1]] = name
	}
	if len(seen) <= len(containers) {
		t.Errorf("read %d addresses, want one per container and the wotan alias", len(seen))
	}
}

// The gateway and Cuirass name the other containers by address: each address
// must be a container's, with a port that container opens.
func TestPeersAreNamedByTheirOwnAddress(t *testing.T) {
	open := map[string][]string{}
	for _, c := range containers {
		hard := block(t, readNix(t, "containers/"+c.file), "unheaded.hardening")
		open[c.ip] = strings.Fields(strings.Trim(value(hard, "allowedPorts"), "[]"))
	}
	peer := regexp.MustCompile(`(10\.10\.10\.\d+)(?::|"; (?:port = |PORT="))(\d+)`)
	for file, least := range map[string]int{"gateway.nix": 10, "cuirass.nix": 6, "kanban-app.nix": 1, "dashboard-app.nix": 1} {
		found := peer.FindAllStringSubmatch(readNix(t, "containers/"+file), -1)
		if len(found) < least {
			t.Errorf("%s: %d peers read, want at least %d", file, len(found), least)
		}
		for _, m := range found {
			if !slices.Contains(open[m[1]], m[2]) {
				t.Errorf("%s names %s:%s; that address opens %v", file, m[1], m[2], open[m[1]])
			}
		}
	}
}

// directives every service must run under. The values are the least allowed.
var directives = map[string]string{
	"NoNewPrivileges": "true",
	"PrivateTmp":      "true",
	"ProtectHome":     "true",
	"ProtectSystem":   "strict",
}

func checkHardened(t *testing.T, unit string) {
	t.Helper()
	for key, want := range directives {
		if got := value(unit, key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	filter := value(unit, "SystemCallFilter")
	for _, group := range []string{`"@system-service"`, `"~@privileged"`} {
		if !strings.Contains(filter, group) {
			t.Errorf("SystemCallFilter lacks %s", group)
		}
	}
	if value(unit, "CapabilityBoundingSet") == "" {
		t.Error("no CapabilityBoundingSet: the unit keeps every capability")
	}
}

func TestHardeningModuleSetsTheDirectives(t *testing.T) {
	src := readNix(t, "modules/hardening.nix")
	unit := block(t, src, `systemd.services."${config.unheaded.hardening.serviceName}"`)
	checkHardened(t, unit)
	for _, key := range []string{"CapabilityBoundingSet", "AmbientCapabilities"} {
		if got := value(unit, key); got != "config.unheaded.hardening.allowedCapabilities" {
			t.Errorf("%s = %s, not the container's list", key, got)
		}
	}
}

// Every service container turns the module on and asks for no capability but
// the one for low ports; timeguru.nix sets the directives itself.
func TestEveryContainerIsHardened(t *testing.T) {
	for _, c := range containers {
		t.Run(c.file, func(t *testing.T) {
			src := readNix(t, "containers/"+c.file)
			if !strings.Contains(value(src, "imports"), "../modules/hardening.nix") {
				t.Error("does not import the hardening module")
			}
			hard := block(t, src, "unheaded.hardening")
			if value(hard, "enable") != "true" {
				t.Error("imports the hardening module and does not enable it")
			}
			if got := value(hard, "allowedCapabilities"); got != `[ "CAP_NET_BIND_SERVICE" ]` {
				t.Errorf("allowedCapabilities = %s", got)
			}
			// What the unit sets itself wins over the module or clashes with it.
			unit := block(t, src, "systemd.services."+c.unit)
			for key, want := range directives {
				if got := value(unit, key); got != "" && got != want {
					t.Errorf("the unit sets %s = %s", key, got)
				}
			}
		})
	}
	t.Run("timeguru.nix", func(t *testing.T) {
		checkHardened(t, block(t, readNix(t, "containers/timeguru.nix"), "systemd.services.timeguru"))
	})
}

// notContainers are the files under nix/containers that define no hardened
// service of their own: a module the containers build on, and one that sets
// the directives itself (checked above).
var notContainers = []string{"base.nix", "timeguru.nix"}

// Every definition is read, listed above or not: it imports the hardening
// module and turns it on, itself or through a definition it imports.
func TestEveryDefinitionImportsTheHardening(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "containers", "*.nix"))
	if err != nil || len(files) < len(containers)+len(notContainers) {
		t.Fatalf("containers: %d files, %v", len(files), err)
	}
	var hardened func(name string, depth int) bool
	hardened = func(name string, depth int) bool {
		src := readNix(t, "containers/"+name)
		imports := strings.Fields(strings.Trim(value(src, "imports"), "[] \n"))
		if slices.Contains(imports, "../modules/hardening.nix") {
			return value(block(t, src, "unheaded.hardening"), "enable") == "true"
		}
		return depth < 3 && slices.ContainsFunc(imports, func(i string) bool {
			other, sibling := strings.CutPrefix(i, "./")
			return sibling && !slices.Contains(notContainers, other) && hardened(other, depth+1)
		})
	}
	for _, f := range files {
		if name := filepath.Base(f); !slices.Contains(notContainers, name) && !hardened(name, 0) {
			t.Errorf("%s does not import and enable ../modules/hardening.nix", name)
		}
	}
}

// sophia-eye.nix runs two services of ours and shares the host's network.
func TestSophiaEyeIsHardened(t *testing.T) {
	src := readNix(t, "containers/sophia-eye.nix")
	hard := block(t, src, "unheaded.hardening")
	if got := value(hard, "serviceName"); got != "sophia-gateway" {
		t.Errorf("the module hardens %q", got)
	}
	if got := value(hard, "allowedCapabilities"); got != `[ "" ]` {
		t.Errorf("allowedCapabilities = %s, want none", got)
	}
	gateway := block(t, src, "systemd.services.sophia-gateway")
	for key := range directives {
		if got := value(gateway, key); got != "" {
			t.Errorf("sophia-gateway sets %s = %s over the module", key, got)
		}
	}
	checkHardened(t, block(t, src, "systemd.services.embeddings-bge"))
	if value(src, "privateNetwork") != "true" && !strings.Contains(src, `networking.firewall.extraCommands = lib.mkForce "";`) {
		t.Error("the module's DROP rule would reach the host's network")
	}
}
