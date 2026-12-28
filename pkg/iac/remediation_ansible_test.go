// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package iac

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"unheaded/pkg/compliance/crosswalk"
	"unheaded/pkg/compliance/remediation"
)

// Modules a rendered task may use: the closed action set's Ansible forms.
// No shell, no raw, no script.
var allowedModules = map[string]bool{
	"ansible.builtin.copy": true, "ansible.builtin.file": true, "ansible.builtin.stat": true, "ansible.builtin.find": true,
	"ansible.builtin.replace": true, "ansible.builtin.systemd_service": true, "ansible.builtin.apt": true,
	"ansible.builtin.command": true, "ansible.builtin.slurp": true, "ansible.builtin.assert": true,
	"ansible.builtin.set_fact": true, "ansible.builtin.getent": true, "ansible.builtin.fail": true,
}

var taskKeywords = map[string]bool{"name": true, "register": true, "when": true, "changed_when": true,
	"failed_when": true, "loop": true, "loop_control": true, "block": true, "rescue": true}

func checkTasks(t *testing.T, file string, tasks []map[string]any) {
	t.Helper()
	for i, tk := range tasks {
		if _, ok := tk["name"].(string); !ok {
			t.Errorf("%s task %d has no name", file, i)
		}
		modules := 0
		for k := range tk {
			switch {
			case allowedModules[k]:
				modules++
			case taskKeywords[k]:
			default:
				t.Errorf("%s task %q: %q is not an allowed module or keyword", file, tk["name"], k)
			}
		}
		if _, ok := tk["block"]; ok {
			if modules != 0 {
				t.Errorf("%s: block with a module", file)
			}
			for _, part := range []string{"block", "rescue"} {
				var sub []map[string]any
				raw, _ := yaml.Marshal(tk[part])
				if err := yaml.Unmarshal(raw, &sub); err != nil {
					t.Fatal(err)
				}
				checkTasks(t, file+"/"+part, sub)
				rescue := fmt.Sprint(tk["rescue"])
				for _, s := range sub {
					cp, ok := s["ansible.builtin.copy"].(map[string]any)
					if part != "block" || !ok {
						continue
					}
					// Every variant's file is put back, and one that sudo reads
					// is checked before it is in place.
					reg, _ := s["register"].(string)
					if reg == "" || !strings.Contains(rescue, "{{ "+reg+".backup_file }}") {
						t.Errorf("%s task %q (%q): the rescue does not restore it", file, s["name"], reg)
					}
					if dest, _ := cp["dest"].(string); strings.HasPrefix(dest, "/etc/sudoers") && cp["validate"] != "visudo -cf %s" {
						t.Errorf("%s: %s written without visudo's check", file, dest)
					}
				}
				// A rescue that ends without a failure reports a failed
				// check as a success.
				if part == "rescue" && (len(sub) == 0 || sub[len(sub)-1]["ansible.builtin.fail"] == nil) {
					t.Errorf("%s: the rescue does not end in a failure", file)
				}
			}
			continue
		}
		if modules != 1 {
			t.Errorf("%s task %q uses %d modules, want 1", file, tk["name"], modules)
		}
		if cmd, ok := tk["ansible.builtin.command"].(map[string]any); ok {
			if _, argv := cmd["argv"]; !argv {
				t.Errorf("%s task %q: command without argv (would be split by a shell-like parser)", file, tk["name"])
			}
		}
	}
}

func TestRemediationAnsibleStructure(t *testing.T) {
	repo := filepath.Join("..", "..")
	raw, err := os.ReadFile(filepath.Join(repo, "compliance/remediation/fixes.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := remediation.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	praw, err := os.ReadFile(filepath.Join(repo, "compliance/profiles/profiles.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	ps, err := remediation.ParseProfiles(praw, m)
	if err != nil {
		t.Fatal(err)
	}
	out, err := RenderRemediationAnsible(m, ps, []remediation.Binding{{Host: "west", Profile: "lab", Mode: "audit"}, {Host: "east", Profile: "none", Mode: "audit"}})
	if err != nil {
		t.Fatal(err)
	}
	roles := 0
	for name, body := range out.Files {
		if !strings.HasPrefix(body, "# Generated from compliance/remediation/fixes.yaml") {
			t.Errorf("%s: no generated header", name)
		}
		if strings.Contains(body, "ansible.builtin.shell") || strings.Contains(body, "ansible.builtin.raw") {
			t.Errorf("%s uses a shell module", name)
		}
		if strings.HasPrefix(name, "roles/") {
			roles++
			var tasks []map[string]any
			if err := yaml.Unmarshal([]byte(body), &tasks); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			checkTasks(t, name, tasks)
		} else {
			var v any
			if err := yaml.Unmarshal([]byte(body), &v); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
	}
	if roles != len(m.Fixes) {
		t.Errorf("%d roles for %d fixes", roles, len(m.Fixes))
	}
	if !strings.Contains(out.Files["inventory.yml"], "profile_none") || !strings.Contains(out.Files["profile-lab.yml"], "- kmod-cis") {
		t.Errorf("inventory or lab playbook wrong:\n%s\n%s", out.Files["inventory.yml"], out.Files["profile-lab.yml"])
	}
	// Host-specific content is conditioned on the host; sudo-rs content on
	// the fact, as a bool.
	if s := out.Files["roles/sysctl-cis/tasks/main.yml"]; !strings.Contains(s, "inventory_hostname == 'east'") {
		t.Error("sysctl-cis east-only lines not conditioned on the host")
	}
	if s := out.Files["roles/sudo-cis/tasks/main.yml"]; !strings.Contains(s, "uh_sudo_rs | bool") || strings.Contains(s, "inventory_hostname") {
		t.Error("sudo-cis should vary by sudo flavour only")
	}
	// Two variants must never share a register: a skipped task still
	// overwrites it.
	for name, body := range out.Files {
		seen := map[string]int{}
		for _, l := range strings.Split(body, "\n") {
			if r, ok := strings.CutPrefix(strings.TrimSpace(l), "register: "); ok {
				seen[r]++
			}
		}
		for r, n := range seen {
			if n > 1 {
				t.Errorf("%s: register %s used %d times", name, r, n)
			}
		}
	}
}

// S-WELL-SPRING Step 267's actions: no recommends, enable+start, AppArmor
// enforce (only on its hosts, never over the operator's disable or
// force-complain), and the two new allowlisted commands.
func TestRemediationAnsibleHardeningActions(t *testing.T) {
	m, err := remediation.Parse([]byte(`fixes:
  - id: h
    title: t
    controls: [UH-FIM-01]
    closes: []
    risk: low
    class: package
    actions:
      - package: {name: aide, no_recommends: true}
      - run: "systemctl daemon-reload"
      - service: {name: dailyaidecheck.timer, masked: true}
      - divert: /etc/cron.daily/dailyaidecheck
      - validate: "aide --config=/etc/aide/aide-unheaded.conf --config-check"
      - service: {name: unheaded-aide-check.timer, enabled: true, active: true}
      - apparmor: {enforce: [Xorg], hosts: [west]}
      - mode: {paths: [/var/log/rocm_smi_lib/ROCm-SMI-lib.log], mode: "0640", owner: root, group: root}
      - mode: {ceiling: var-log}
`))
	if err != nil {
		t.Fatal(err)
	}
	ps, err := remediation.NewProfileSet([]remediation.Profile{{Name: "all", All: true}}, m)
	if err != nil {
		t.Fatal(err)
	}
	out, err := RenderRemediationAnsible(m, ps, nil)
	if err != nil {
		t.Fatal(err)
	}
	body := out.Files["roles/h/tasks/main.yml"]
	var tasks []map[string]any
	if err := yaml.Unmarshal([]byte(body), &tasks); err != nil {
		t.Fatal(err)
	}
	checkTasks(t, "h", tasks)
	for _, want := range []string{"install_recommends: false", "- daemon-reload", "masked: true", "- dpkg-divert", "- --listpackage",
		"- /etc/cron.daily/dailyaidecheck", "- --config-check", "state: started",
		"- aa-enforce", "/etc/apparmor.d/Xorg", "inventory_hostname in ['west']", "/etc/apparmor.d/disable/Xorg",
		"/etc/apparmor.d/force-complain/Xorg", "/var/log/rocm_smi_lib/ROCm-SMI-lib.log"} {
		if !strings.Contains(body, want) {
			t.Errorf("role lacks %q:\n%s", want, body)
		}
	}
	// The /var/log ceiling: every regular file in the tree, and each of the
	// probe's exceptions by the names the probe uses, with a mode that only
	// takes bits away.
	for _, want := range []string{"recurse: true", "file_type: file", "paths: /var/log",
		"u-xs,g-wxs,o-rwxt", "u-xs,g-xs,o-wxt", "u-xs,g-wxs,o-wxt", "u-xs,g-xs,o-rwxt", "README"} {
		if !strings.Contains(body, want) {
			t.Errorf("the ceiling's tasks lack %q:\n%s", want, body)
		}
	}
	for _, names := range [][]string{crosswalk.VarLogLoginRecords, crosswalk.VarLogWorldReadable, crosswalk.VarLogGroupWritableDirs} {
		for _, n := range names {
			if !strings.Contains(body, strings.ReplaceAll(n, ".", `\.`)) {
				t.Errorf("the ceiling's tasks do not name %s", n)
			}
		}
	}
	ceilings := 0
	for _, tk := range tasks[len(tasks)-1]["block"].([]any) {
		f, _ := tk.(map[string]any)["ansible.builtin.file"].(map[string]any)
		m, _ := f["mode"].(string)
		if !strings.Contains(m, "is match") {
			continue
		}
		ceilings++
		for _, q := range regexp.MustCompile(`'([^']*)'`).FindAllStringSubmatch(m, -1) {
			if regexp.MustCompile(`[ugoa][+=]|^0?[0-7]{3}$`).MatchString(q[1]) {
				t.Errorf("the ceiling's mode expression can add a bit or set a whole mode (%q)", q[1])
			}
		}
	}
	if ceilings != 1 {
		t.Errorf("%d tasks with the ceiling's mode expression, want 1", ceilings)
	}
	// No rendered task builds or updates an AIDE database (DE1).
	for _, bad := range []string{"aideinit", "--init", "--update"} {
		if strings.Contains(body, bad) {
			t.Errorf("role contains %q", bad)
		}
	}
}

func TestRemediationAnsibleNeedsModel(t *testing.T) {
	if _, err := RenderRemediationAnsible(nil, nil, nil); err == nil {
		t.Error("rendered without a model")
	}
}
