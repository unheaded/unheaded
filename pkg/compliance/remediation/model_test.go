// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package remediation

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"unheaded/pkg/compliance/crosswalk"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	return filepath.Join("..", "..", "..")
}

func repoCatalog(t *testing.T) *crosswalk.Catalog {
	t.Helper()
	cat, err := crosswalk.LoadFS(os.DirFS(repoRoot(t)), "compliance/catalog/frameworks", "compliance/catalog/controls.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return cat
}

func repoModel(t *testing.T) *Model {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(repoRoot(t), "compliance/remediation/fixes.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestRepoModelValidAgainstCatalog(t *testing.T) {
	m := repoModel(t)
	if err := m.CheckCatalog(repoCatalog(t)); err != nil {
		t.Fatal(err)
	}
	if len(m.Fixes) != 19 {
		t.Errorf("%d fixes, want 19 (the 13 remediate.sh carried, plus rocm-log-perms, aide-install, apparmor-enforce, journald-caps-west, kmod-usb-storage, var-log-modes)", len(m.Fixes))
	}
}

func TestRepoProfilesAndHosts(t *testing.T) {
	m := repoModel(t)
	raw, err := os.ReadFile(filepath.Join(repoRoot(t), "compliance/profiles/profiles.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	ps, err := ParseProfiles(raw, m)
	if err != nil {
		t.Fatal(err)
	}
	if got := ps.Resolve("all"); len(got) != len(m.Fixes) {
		t.Errorf("all = %d fixes, want %d", len(got), len(m.Fixes))
	}
	if got := ps.Resolve("none"); len(got) != 0 {
		t.Errorf("none = %v", got)
	}
	for _, h := range KnownHosts {
		raw, err := os.ReadFile(filepath.Join(repoRoot(t), "compliance/hosts", h+".yaml"))
		if err != nil {
			t.Fatal(err)
		}
		b, err := ParseBinding(raw, ps)
		if err != nil {
			t.Fatalf("%s: %v", h, err)
		}
		if b.Host != h || b.Mode != "audit" {
			t.Errorf("%s: host %q mode %q", h, b.Host, b.Mode)
		}
		// Everything recorded as applied is in the bound profile: the
		// binding must describe the host as it is.
		on := map[string]bool{}
		for _, id := range ps.Resolve(b.Profile) {
			on[id] = true
		}
		for _, a := range b.Applied {
			if !on[a.Fix] {
				t.Errorf("%s: %s applied but not in profile %s", h, a.Fix, b.Profile)
			}
		}
	}
}

// DE4 and DE5c (Stevie, 2026-11-13). lab-audited is west's next profile:
// lab plus the audit rules, AIDE, the ROCm log modes and the /var/log
// ceiling, and nothing of lab-hardened's sshd or AppArmor changes.
func TestLabAuditedProfileAndVarLogModes(t *testing.T) {
	m := repoModel(t)
	raw, err := os.ReadFile(filepath.Join(repoRoot(t), "compliance/profiles/profiles.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	ps, err := ParseProfiles(raw, m)
	if err != nil {
		t.Fatal(err)
	}
	if !ps.Has("lab-audited") {
		t.Fatal("profile lab-audited missing")
	}
	in := func(profile string) map[string]bool {
		on := map[string]bool{}
		for _, id := range ps.Resolve(profile) {
			on[id] = true
		}
		return on
	}
	lab, audited, hardened := in("lab"), in("lab-audited"), in("lab-hardened")
	for id := range lab {
		if !audited[id] {
			t.Errorf("lab-audited lacks lab's %s", id)
		}
	}
	extra := []string{"auditd-rules", "aide-install", "rocm-log-perms", "var-log-modes"}
	for _, id := range extra {
		if !audited[id] {
			t.Errorf("lab-audited lacks %s", id)
		}
	}
	if len(audited) != len(lab)+len(extra) {
		t.Errorf("lab-audited has %d fixes, want lab's %d plus %v", len(audited), len(lab), extra)
	}
	for _, id := range []string{"sshd-safe", "apparmor-enforce"} {
		if audited[id] {
			t.Errorf("lab-audited holds %s, which DE4 leaves to lab-hardened", id)
		}
	}
	if !hardened["var-log-modes"] {
		t.Error("lab-hardened lacks var-log-modes")
	}

	f := fixByID(t, m, "var-log-modes")
	if f.Class != "fileperm" || f.Risk != "none" {
		t.Errorf("var-log-modes is class %s risk %s, want fileperm and none", f.Class, f.Risk)
	}
	if len(f.Closes) != 1 || f.Closes[0] != "host-probe:*:var-log-perms" {
		t.Errorf("var-log-modes closes %v, want the var-log-perms probe on every host", f.Closes)
	}
	if len(f.Actions) != 1 || f.Actions[0].Mode == nil || f.Actions[0].Mode.Ceiling != "var-log" {
		t.Errorf("var-log-modes is not one mode action with the var-log ceiling: %+v", f.Actions)
	}
	if !strings.Contains(f.Note, "rotat") {
		t.Error("the note does not say that rotation recreates some files looser")
	}
}

const minimal = `fixes:
  - id: f
    title: t
    controls: [UH-HOST-01]
    closes: []
    risk: none
    class: sysctl
    actions:
`

func TestParseRejects(t *testing.T) {
	cases := []struct{ name, actions string }{
		{"no actions", ""},
		{"two kinds in one action", "      - {run: \"sysctl --system\", validate: \"sshd -t\"}\n"},
		{"empty action", "      - {}\n"},
		{"run not allowlisted", "      - run: \"rm -rf /\"\n"},
		{"validate not allowlisted", "      - validate: \"true\"\n"},
		{"relative path", "      - file: {path: etc/x, mode: \"0644\", parts: [{text: a}]}\n"},
		{"path outside /etc", "      - file: {path: /usr/bin/x, mode: \"0644\", parts: [{text: a}]}\n"},
		{"dotdot", "      - file: {path: /etc/../root/x, mode: \"0644\", parts: [{text: a}]}\n"},
		{"world-writable", "      - file: {path: /etc/x, mode: \"0666\", parts: [{text: a}]}\n"},
		{"setuid", "      - file: {path: /etc/x, mode: \"4644\", parts: [{text: a}]}\n"},
		{"mode not octal", "      - file: {path: /etc/x, mode: \"rw\", parts: [{text: a}]}\n"},
		{"no content", "      - file: {path: /etc/x, mode: \"0644\"}\n"},
		{"parts and generator", "      - file: {path: /etc/x, mode: \"0644\", parts: [{text: a}], generator: root-and-group-members, generator_group: sudo}\n"},
		{"unknown generator", "      - file: {path: /etc/x, mode: \"0644\", generator: shell, generator_group: sudo}\n"},
		{"unknown host", "      - file: {path: /etc/x, mode: \"0644\", parts: [{text: a, hosts: [north]}]}\n"},
		{"unknown fact", "      - file: {path: /etc/x, mode: \"0644\", parts: [{text: a, unless_fact: moon}]}\n"},
		{"precheck not allowlisted", "      - file: {path: /etc/x, mode: \"0644\", precheck: sh, parts: [{text: a}]}\n"},
		{"bad unit", "      - service: {name: \"x; reboot\", enabled: false}\n"},
		{"bad package", "      - package: {name: \"-oDpkg::x\"}\n"},
		{"setting newline", "      - setting: {path: /etc/default/x, key: enabled, value: \"0\\nevil=1\"}\n"},
		{"absent outside /etc", "      - absent: /var/lib/x\n"},
		{"unknown field", "      - file: {path: /etc/x, mode: \"0644\", parts: [{text: a}], shell: yes}\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := Parse([]byte(minimal + c.actions)); !errors.Is(err, ErrInvalidModel) {
				t.Fatalf("got %v, want ErrInvalidModel", err)
			}
		})
	}
}

func TestParseRejectsFixLevel(t *testing.T) {
	ok := "      - run: \"sysctl --system\"\n"
	cases := map[string]string{
		"duplicate id": minimal + ok + strings.TrimPrefix(minimal, "fixes:\n") + ok,
		"bad id":       strings.Replace(minimal, "id: f", "id: F!", 1) + ok,
		"bad risk":     strings.Replace(minimal, "risk: none", "risk: spicy", 1) + ok,
		"bad class":    strings.Replace(minimal, "class: sysctl", "class: magic", 1) + ok,
		"second doc":   minimal + ok + "---\n" + minimal + ok,
		"too large":    minimal + ok + "# " + strings.Repeat("x", maxModelBytes),
	}
	for name, doc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse([]byte(doc)); !errors.Is(err, ErrInvalidModel) {
				t.Fatalf("got %v, want ErrInvalidModel", err)
			}
		})
	}
}

func TestCheckCatalogRejectsUnknownControlAndSource(t *testing.T) {
	cat := repoCatalog(t)
	for name, doc := range map[string]string{
		"control": strings.Replace(minimal, "UH-HOST-01", "UH-NOPE-99", 1) + "      - run: \"sysctl --system\"\n",
		"source":  strings.Replace(minimal, "closes: []", `closes: ["host-probe:*:no-such-probe"]`, 1) + "      - run: \"sysctl --system\"\n",
		"host":    strings.Replace(minimal, "closes: []", `closes: ["host-probe:north:shell-tmout"]`, 1) + "      - run: \"sysctl --system\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			m, err := Parse([]byte(doc))
			if err != nil {
				t.Fatal(err)
			}
			if err := m.CheckCatalog(cat); !errors.Is(err, ErrInvalidModel) {
				t.Fatalf("got %v, want ErrInvalidModel", err)
			}
		})
	}
}

func TestRenderPartsByHostAndFact(t *testing.T) {
	m, err := Parse([]byte(minimal + `      - file:
          path: /etc/x
          mode: "0644"
          parts:
            - text: "head\n"
            - {hosts: [east], text: "east only\n"}
            - {unless_fact: sudo-rs, text: "not under sudo-rs\n"}
            - text: "tail"
`))
	if err != nil {
		t.Fatal(err)
	}
	fa := m.Fixes[0].Actions[0].File
	for _, c := range []struct {
		host  string
		facts Facts
		want  string
	}{
		{"west", Facts{}, "head\nnot under sudo-rs\ntail\n"},
		{"east", Facts{}, "head\neast only\nnot under sudo-rs\ntail\n"},
		{"east", Facts{SudoRS: true}, "head\neast only\ntail\n"},
	} {
		got, err := fa.Render(c.host, c.facts, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got != c.want {
			t.Errorf("%s %+v: got %q, want %q", c.host, c.facts, got, c.want)
		}
	}
	if _, err := fa.Render("north", Facts{}, nil); err == nil {
		t.Error("unknown host rendered")
	}
}

func TestRenderGeneratorRootAndGroupMembers(t *testing.T) {
	fa := &FileAction{Path: "/etc/cron.allow", Mode: "0640", Generator: GenRootAndGroupMembers, GeneratorGroup: "sudo"}
	group := "root:x:0:\nsudo:x:27:govan,ops,root,govan\ncrontab:x:107:\n"
	got, err := fa.Render("west", Facts{}, strings.NewReader(group))
	if err != nil {
		t.Fatal(err)
	}
	if want := "root\ngovan\nops\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	// A missing group still yields root alone, never an empty allow list
	// (an empty cron.allow would take crontab from everyone).
	got, err = fa.Render("west", Facts{}, strings.NewReader("root:x:0:\n"))
	if err != nil || got != "root\n" {
		t.Errorf("no sudo group: %q %v", got, err)
	}
	if _, err := fa.Render("west", Facts{}, nil); err == nil {
		t.Error("generator rendered without a group file")
	}
}

func TestModeBits(t *testing.T) {
	fa := &FileAction{Mode: "0440"}
	if got, err := fa.Perm(); err != nil || got != 0o440 {
		t.Errorf("Perm = %o %v", got, err)
	}
}

// FND-011 stopgap (CVE-2026-53266): kmod-cis keeps ebtables and the two
// modules the exploit chain loads from being autoloaded, on both hosts,
// until a fixed kernel ships. Nothing on west or east uses ebtables (LXD
// filters with nftables; lsmod shows no ebt* module, 2026-10-27).
// cmd/unheaded-remediate TestExecutorMatchesRetiredScript pins what is written.
func TestKmodCISCarriesFND011Stopgap(t *testing.T) {
	m := repoModel(t)
	var fa *FileAction
	for i := range m.Fixes {
		if m.Fixes[i].ID != "kmod-cis" {
			continue
		}
		for _, a := range m.Fixes[i].Actions {
			if a.File != nil && a.File.Path == "/etc/modprobe.d/unheaded-cis.conf" {
				fa = a.File
			}
		}
	}
	if fa == nil {
		t.Fatal("kmod-cis has no /etc/modprobe.d/unheaded-cis.conf action")
	}
	for _, host := range KnownHosts {
		got, err := fa.Render(host, Facts{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, mod := range []string{"ebtables", "ebtable_nat", "ebt_snat"} {
			line := "install " + mod + " /bin/false\n"
			if !strings.Contains(got, line) {
				t.Errorf("%s: kmod-cis lacks %q", host, strings.TrimSpace(line))
			}
		}
		if !strings.Contains(got, "FND-011") {
			t.Errorf("%s: the stopgap lines carry no FND-011 comment", host)
		}
	}
}

// settingLines are the lines of a rendered file that set something: not
// blank and not a comment.
func settingLines(content string) []string {
	var out []string
	for _, line := range strings.Split(content, "\n") {
		if s := strings.TrimSpace(line); s != "" && !strings.HasPrefix(s, "#") {
			out = append(out, s)
		}
	}
	return out
}

// DP-09 (Stevie 2026-11-03): west's journal is capped at 4G/500M, east stays
// at 1G/200M. journald-caps-west is in the `all` profile ("every fix in the
// model"), so a run of that profile on east must not write west's caps there
// (decision pack 2026-11-18 row 41, M-215.1). West's file is byte for byte
// what is installed on west since 2026-11-04, so the guard needs no re-apply.
func TestJournaldCapsWestSetsNothingOnEast(t *testing.T) {
	m := repoModel(t)
	var fa *FileAction
	for i := range m.Fixes {
		if m.Fixes[i].ID != "journald-caps-west" {
			continue
		}
		for _, a := range m.Fixes[i].Actions {
			if a.File != nil && a.File.Path == "/etc/systemd/journald.conf.d/61-unheaded-west.conf" {
				fa = a.File
			}
		}
	}
	if fa == nil {
		t.Fatal("journald-caps-west has no /etc/systemd/journald.conf.d/61-unheaded-west.conf action")
	}
	west, err := fa.Render("west", Facts{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	const installed = "# DP-09: west's caps; overrides 60-unheaded.conf (last value wins).\n[Journal]\nSystemMaxUse=4G\nRuntimeMaxUse=500M\n"
	if west != installed {
		t.Errorf("west's file changed:\n got %q\nwant %q", west, installed)
	}
	east, err := fa.Render("east", Facts{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := settingLines(east); len(got) != 0 {
		t.Errorf("on east the file sets %q; east keeps 60-unheaded.conf's 1G/200M (DP-09)", got)
	}
	if !strings.Contains(east, "#") {
		t.Errorf("on east the file does not say why it is empty: %q", east)
	}
}

// A fix named for one host sets nothing on another: every file it writes
// there holds comments only. `all: true` hands every fix to every host.
func TestHostNamedFixesSetNothingElsewhere(t *testing.T) {
	m := repoModel(t)
	named := 0
	for _, f := range m.Fixes {
		for _, own := range KnownHosts {
			if !strings.HasSuffix(f.ID, "-"+own) {
				continue
			}
			named++
			for _, a := range f.Actions {
				if a.File == nil {
					if a.Run == "" {
						t.Errorf("fix %s: an action that is not a file or a run has no host guard this test can read", f.ID)
					}
					continue
				}
				for _, other := range KnownHosts {
					if other == own {
						continue
					}
					got, err := a.File.Render(other, Facts{}, nil)
					if err != nil {
						t.Fatal(err)
					}
					if set := settingLines(got); len(set) != 0 {
						t.Errorf("fix %s writes %q to %s on %s", f.ID, set, a.File.Path, other)
					}
				}
			}
		}
	}
	if named == 0 {
		t.Fatal("no fix is named for a host: journald-caps-west left the model, or this test no longer reads it")
	}
}

func TestSettingLines(t *testing.T) {
	if got := settingLines("# a\n\n  # b\n[Journal]\nSystemMaxUse=4G\n"); len(got) != 2 || got[0] != "[Journal]" || got[1] != "SystemMaxUse=4G" {
		t.Errorf("settingLines = %q", got)
	}
	if got := settingLines("# only\n\n"); len(got) != 0 {
		t.Errorf("settingLines of comments = %q", got)
	}
}

// A new optional field must not change the hash of a fix that does not use
// it: every journal entry already written records the old hash.
func TestNewFieldsKeepOldFixHashes(t *testing.T) {
	f := Fix{ID: "apparmor-utils", Title: "t", Controls: []string{"UH-MAC-01"}, Risk: "none", Class: "package",
		Actions: []Action{{Package: &PackageAction{Name: "apparmor-utils"}}, {Mode: &ModeAction{Paths: []string{"/etc/x"}, Mode: "0600", Owner: "root", Group: "root"}},
			{Service: &ServiceAction{Name: "x.service", Enabled: new(bool)}}}}
	got, err := f.SHA256()
	if err != nil {
		t.Fatal(err)
	}
	// sha256 of this fix's JSON before Step 267 (S-WELL-SPRING) added
	// apparmor and no_recommends (in pieces: a 64-hex literal reads as a key
	// to gitleaks).
	want := strings.Join([]string{"736ed113d64538e1", "87c2023af560955d", "db6253bc849eff93", "51a4319cd7f96f53"}, "")
	if got != want {
		t.Errorf("hash %s, want %s", got, want)
	}
}

// Step 267 (S-WELL-SPRING): the action set grows by what rocm-log-perms,
// aide-install and apparmor-enforce need, and by nothing broader.
func TestParseAcceptsHardeningActions(t *testing.T) {
	for name, a := range map[string]string{
		"mode on a log file":         "      - mode: {paths: [/var/log/rocm_smi_lib/ROCm-SMI-lib.log], mode: \"0640\", owner: root, group: root}\n",
		"package without recommends": "      - package: {name: aide, no_recommends: true}\n",
		"apparmor enforce":           "      - apparmor: {enforce: [Xorg]}\n",
		"apparmor enforce on a host": "      - apparmor: {enforce: [Xorg, usr.sbin.cupsd], hosts: [west]}\n",
		"aide config check":          "      - validate: \"aide --config=/etc/aide/aide-unheaded.conf --config-check\"\n",
		"mask a timer":               "      - service: {name: dailyaidecheck.timer, masked: true}\n",
		"divert a cron script":       "      - divert: /etc/cron.daily/dailyaidecheck\n",
		"daemon-reload":              "      - run: \"systemctl daemon-reload\"\n",
		"enable a timer":             "      - service: {name: dailyaidecheck.timer, enabled: true, active: true}\n",
		"ceiling on /var/log":        "      - mode: {ceiling: var-log}\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse([]byte(minimal + a)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestParseRejectsHardeningActionAbuse(t *testing.T) {
	for name, a := range map[string]string{
		"mode outside /etc and /var/log": "      - mode: {paths: [/usr/bin/sudo], mode: \"0640\", owner: root, group: root}\n",
		"mode dotdot out of /var/log":    "      - mode: {paths: [/var/log/../lib/x], mode: \"0640\", owner: root, group: root}\n",
		"mode on /var/log itself":        "      - mode: {paths: [/var/log], mode: \"0640\", owner: root, group: root}\n",
		"glob under /var/log":            "      - mode: {glob: \"/var/log/*\", mode: \"0640\", owner: root, group: root}\n",
		"unknown ceiling":                "      - mode: {ceiling: etc}\n",
		"ceiling with a mode":            "      - mode: {ceiling: var-log, mode: \"0600\"}\n",
		"ceiling with an owner":          "      - mode: {ceiling: var-log, owner: root, group: root}\n",
		"ceiling with paths":             "      - mode: {ceiling: var-log, paths: [/var/log/syslog], mode: \"0640\", owner: root, group: root}\n",
		"file under /var/log":            "      - file: {path: /var/log/x, mode: \"0644\", parts: [{text: a}]}\n",
		"absent under /var/log":          "      - absent: /var/log/x\n",
		"apparmor nothing to enforce":    "      - apparmor: {enforce: []}\n",
		"apparmor path in a name":        "      - apparmor: {enforce: [\"../shadow\"]}\n",
		"apparmor hidden name":           "      - apparmor: {enforce: [\".x\"]}\n",
		"apparmor unknown host":          "      - apparmor: {enforce: [Xorg], hosts: [north]}\n",
		"apparmor named twice":           "      - apparmor: {enforce: [Xorg, Xorg]}\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse([]byte(minimal + a)); !errors.Is(err, ErrInvalidModel) {
				t.Fatalf("got %v, want ErrInvalidModel", err)
			}
		})
	}
}

func TestAppArmorProfilesForHost(t *testing.T) {
	a := &AppArmorAction{Enforce: []string{"Xorg"}, Hosts: []string{"west"}}
	if got := a.ProfilesFor("west"); len(got) != 1 || got[0] != "Xorg" {
		t.Errorf("west: %v", got)
	}
	if got := a.ProfilesFor("east"); len(got) != 0 {
		t.Errorf("east: %v", got)
	}
	all := &AppArmorAction{Enforce: []string{"Xorg"}}
	if got := all.ProfilesFor("east"); len(got) != 1 {
		t.Errorf("no hosts means every host: %v", got)
	}
}
