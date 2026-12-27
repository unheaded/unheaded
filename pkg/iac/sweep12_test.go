// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package iac

import (
	"maps"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"unheaded/pkg/compliance/remediation"
)

// The same config renders the same files: a map's order put the environment
// in another one on each run.
func TestRenderIsDeterministic(t *testing.T) {
	cfg := DefaultServiceConfig("wotan", 18000)
	for _, k := range strings.Split("ABCDEFGH", "") {
		cfg.Environment[k] = k
	}
	for _, b := range AllBackends() {
		r, err := NewRenderer(b)
		if err != nil {
			t.Fatal(err)
		}
		first, err := r.Render(cfg)
		if err != nil {
			t.Fatal(err)
		}
		for range 20 {
			again, err := r.Render(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(first.Files, again.Files) {
				t.Errorf("%s: two renders of one config differ", b)
				break
			}
		}
	}
	bare := cfg
	bare.Environment = nil
	for range 20 {
		if DiffConfigs(cfg, bare) != DiffConfigs(cfg, bare) || DiffConfigs(bare, cfg) != DiffConfigs(bare, cfg) {
			t.Fatal("two diffs of one pair differ")
		}
	}
}

// An Ansible variable name takes no hyphen, and three of the services the
// CLI renders have one in their name.
func TestAnsibleVariablesOfHyphenatedNames(t *testing.T) {
	cfg := DefaultServiceConfig("kanban-app", 20001)
	cfg.GRPCPort = 20002
	out, err := (&AnsibleRenderer{}).RenderAll([]ServiceConfig{cfg})
	if err != nil {
		t.Fatal(err)
	}
	if tasks := out.Files["roles/kanban-app/tasks/main.yml"]; !strings.Contains(tasks, "{{ kanban_app_port }}") {
		t.Errorf("tasks:\n%s", tasks)
	}
	var defaults map[string]any
	if err := yaml.Unmarshal([]byte(out.Files["roles/kanban-app/defaults/main.yml"]), &defaults); err != nil {
		t.Fatal(err)
	}
	if len(defaults) < 3 {
		t.Fatalf("defaults: %v", defaults)
	}
	for k := range defaults {
		if strings.Contains(k, "-") {
			t.Errorf("default %q is no variable name", k)
		}
	}
	if inv := out.Files["inventory/hosts.yml"]; !strings.Contains(inv, " kanban_app_port: 20001") {
		t.Errorf("inventory:\n%s", inv)
	}
}

// The role says that every file it changed was restored: a setting too.
func TestRemediationRescueRestoresASetting(t *testing.T) {
	tasks, err := fixTasks(remediation.Fix{ID: "apport-off", Actions: []remediation.Action{
		{Setting: &remediation.SettingAction{Path: "/etc/default/apport", Key: "enabled", Value: "0"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	rescue := tasks[len(tasks)-1].(task)["rescue"].([]any)
	first := rescue[0].(task)
	if len(rescue) != 2 || first["when"] != "uh_apport_off_1.backup_file is defined" || first["ansible.builtin.copy"].(task)["dest"] != "/etc/default/apport" {
		t.Fatalf("rescue: %v", rescue)
	}
}
