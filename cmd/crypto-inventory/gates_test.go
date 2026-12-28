// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const classicalPin = "package x\n\nimport \"crypto/tls\"\n\nvar C = &tls.Config{MinVersion: tls.VersionTLS13, CurvePreferences: []tls.CurveID{tls.X25519}}\n"

// gitRepo is a repository of these files.
func gitRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	cmd := exec.Command("git", "init", "-q")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	for name, text := range files {
		writeFile(t, root, name, text)
	}
	return root
}

// A gate that saw no file has found nothing because it looked at nothing.
func TestAnEmptyTreePassesNoGate(t *testing.T) {
	root := gitRepo(t, nil)
	for _, args := range [][]string{{"lint", "-root", root, "-print"}, {"summary", "-root", root}, {"scan", "-root", root}, {"exceptions", "-root", root}} {
		if rc, out, errs := runCLI(args...); rc != 2 || !strings.Contains(errs, "nothing to look at") {
			t.Errorf("%s on an empty tree: rc %d %q %q", args[0], rc, out, errs)
		}
	}
}

func TestRunExceptions(t *testing.T) {
	entry := strings.NewReplacer("2026-12-15", time.Now().UTC().Format(time.DateOnly), " wireguard$", "^pkg/x/x.go tls-config$").Replace(oneEntry)
	for name, tc := range map[string]struct {
		files map[string]string
		rc    int
		says  string
	}{
		"covered":          {map[string]string{"pkg/x/x.go": classicalPin, exceptionsFile: entry}, 0, "[PASS]"},
		"not covered":      {map[string]string{"pkg/x/x.go": classicalPin, "pkg/y/y.go": classicalPin, exceptionsFile: entry}, 1, "pkg/y/y.go"},
		"nothing to cover": {map[string]string{"pkg/x/x.go": "package x\n", exceptionsFile: entry}, 1, "covers no row"},
		"no list":          {map[string]string{"pkg/x/x.go": classicalPin}, 2, "exceptions.yaml"},
		"a broken list":    {map[string]string{"pkg/x/x.go": classicalPin, exceptionsFile: "- what: x\n"}, 2, "has no"},
	} {
		rc, out, errs := runCLI("exceptions", "-root", gitRepo(t, tc.files))
		if rc != tc.rc || !strings.Contains(out+errs, tc.says) {
			t.Errorf("%s: rc %d, want %d with %q: %s%s", name, rc, tc.rc, tc.says, out, errs)
		}
	}
}

func TestRunRules(t *testing.T) {
	policy, err := os.ReadFile("../../config/crypto-policy.yaml")
	if err != nil {
		t.Fatal(err)
	}
	root := gitRepo(t, map[string]string{policyFile: string(policy), scrapeFile: testScrape, defaultRules: "groups: []\n"})
	if rc, _, errs := runCLI("rules", "-root", root, "-check"); rc != 1 || !strings.Contains(errs, "[FAIL]") {
		t.Errorf("rules that are out of date: rc %d %q", rc, errs)
	}
	if rc, _, errs := runCLI("rules", "-root", root); rc != 0 {
		t.Fatalf("rules: rc %d %q", rc, errs)
	}
	if rc, out, errs := runCLI("rules", "-root", root, "-check"); rc != 0 || !strings.Contains(out, "[PASS]") {
		t.Errorf("rules just written: rc %d %q %q", rc, out, errs)
	}
	if err := os.Remove(filepath.Join(root, defaultRules)); err != nil {
		t.Fatal(err)
	}
	if rc, _, _ := runCLI("rules", "-root", root, "-check"); rc != 1 {
		t.Errorf("no rules file: rc %d, want 1", rc)
	}
}

// Every status below the profile needs an entry, no other does.
func TestWhichStatusNeedsAnException(t *testing.T) {
	for status, needs := range map[string]bool{
		pqClassical: true, pqClassicalSig: true, pqHybridOpp: true, pqHybrid: true, pqPSKStatic: true, pqUnknown: true,
		pqHybridStrict: false, pqOnly: false, pqSignature: false, pqNA: false,
	} {
		got := lintExceptions([]Asset{{Path: "a.go", Kind: "x", PQStatus: status}}, nil, time.Now())
		if (len(got) > 0) != needs {
			t.Errorf("%s: %v, want a fault: %v", status, got, needs)
		}
	}
}

// The CBOM says which rule a row breaks and what it waits for.
func TestTheInventoryCarriesFindingAndException(t *testing.T) {
	root := gitRepo(t, map[string]string{"pkg/x/x.go": classicalPin, exceptionsFile: strings.Replace(oneEntry, " wireguard$", "^pkg/x/", 1)})
	rc, out, errs := runCLI("scan", "-root", root)
	if rc != 0 {
		t.Fatalf("rc %d %s", rc, errs)
	}
	for _, want := range []string{"check-pq-kex: " + ruleCurvePin, propBumpTo, "a hybrid", propWatch, "a release"} {
		if !strings.Contains(out, want) {
			t.Errorf("the CBOM has no %q:\n%s", want, out)
		}
	}
}

func goAssets(t *testing.T, imports, body string) []Asset {
	t.Helper()
	assets, err := scanGoFile("pkg/x/x.go", []byte("package x\nimport (\n\"crypto/tls\"\n"+imports+")\nvar _ tls.Config\n"+body))
	if err != nil {
		t.Fatal(err)
	}
	return assets
}

// A setting made by assignment without a crypto/tls name in it is still seen:
// the wire value of a version, a group list from elsewhere.
func TestScanGo_AssignmentsWithoutATLSName(t *testing.T) {
	for body, want := range map[string]string{
		"c.MaxVersion = 0x0303":          kindTLSCap + " " + pqClassical + " " + ruleCap,
		"c.MinVersion = 771":             kindTLSFloor + " " + pqHybridOpp + " " + ruleFloor,
		"c.CurvePreferences = pick()":    kindTLSGroups + " " + pqUnknown + " ",
		"c.CurvePreferences = nil":       "",
		"other.MaxVersion = 9":           "",
		"c.MinVersion = lowest":          "",
		"c.MaxVersion = 0x0304":          "",
		"c.CurvePreferences = old.Curve": kindTLSGroups + " " + pqUnknown + " ",
	} {
		var got []string
		for _, a := range goAssets(t, "", "func f(c *tls.Config) { "+body+" }\n") {
			got = append(got, a.Kind+" "+a.PQStatus+" "+strings.Join(rulesFor(a), ","))
		}
		if strings.Join(got, "|") != want {
			t.Errorf("%s: %q, want %q", body, got, want)
		}
	}
}

func TestScanGo_LinksOfOtherLibraries(t *testing.T) {
	const ssh, creds = "\"golang.org/x/crypto/ssh\"\n", "\"google.golang.org/grpc/credentials\"\n"
	for body, tc := range map[string]struct{ imports, kind, status string }{
		"func f() { ssh.Dial() }":                         {ssh, kindSSHImport, pqHybridOpp},
		"func f() { ssh.NewServerConn() }":                {ssh, kindSSHImport, pqHybridOpp},
		"func f() { ssh.ParsePublicKey() }":               {ssh, kindSSHImport, pqNA},
		"func f() { credentials.NewClientTLSFromFile() }": {creds, kindGRPCCreds, pqHybridOpp},
	} {
		got := goAssets(t, tc.imports, body+"\n")
		if len(got) != 1 || got[0].Kind != tc.kind || got[0].PQStatus != tc.status {
			t.Errorf("%s: %+v, want one %s, %s", body, got, tc.kind, tc.status)
		}
	}
}

// A profile lifts a cap below 1.3, as pkg/tls does.
func TestScanGo_AProfileLiftsALowCap(t *testing.T) {
	got := goAssets(t, "pq \"unheaded/pkg/tls\"\n", "func f() { c := &tls.Config{MaxVersion: tls.VersionTLS12}; pq.ApplyBrowser(c) }\n")
	if len(got) != 1 || got[0].PQStatus != pqHybridStrict || got[0].Cap != "1.3" {
		t.Errorf("%+v", got)
	}
}
