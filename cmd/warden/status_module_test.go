// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// A row left out because its module is switched off says which module, in a
// field of its own: the collector's probe (expectations-present) takes "off"
// from there and never from the reason, which it does not read. Only a
// switch that says off names it: a module that is on, and a switch that
// cannot be read, leave the row owed and name nothing.
func TestStatusNamesTheModuleOfARowThatIsOff(t *testing.T) {
	h := newHost(t)
	h.start(row("unit", "chat", "match: chat.service\nboot: enabled\nmodule: zhen") + unitRow("app", "enabled"))
	h.units["app.service"] = running
	find := func(rows map[string]outcome, signal string) outcome {
		t.Helper()
		o, ok := rows[signal]
		if !ok {
			t.Fatalf("no row %s", signal)
		}
		return o
	}

	// Unreadable: no file, then a file that says nothing.
	if o := find(h.cycle(), "west/unit/chat"); o.State != stateMissing || o.Module != "" {
		t.Errorf("no switch file: %+v", o)
	}
	h.write("textfile/module_zhen.prom", "garbage\n", 0)
	if o := find(h.cycle(), "west/unit/chat"); o.State != stateMissing || o.Module != "" {
		t.Errorf("a switch file that cannot be read: %+v", o)
	}
	// On.
	h.write("textfile/module_zhen.prom", "unheaded_module_enabled{module=\"zhen\"} 1\n", 0)
	if o := find(h.cycle(), "west/unit/chat"); o.State != stateMissing || o.Module != "" {
		t.Errorf("a module that is on: %+v", o)
	}
	// Off.
	h.write("textfile/module_zhen.prom", "unheaded_module_enabled{module=\"zhen\"} 0\n", 0)
	rows := h.cycle()
	off := find(rows, "west/unit/chat")
	if off.State != stateOff || off.Module != "zhen" {
		t.Errorf("a module that is off: %+v", off)
	}
	if o := find(rows, "west/unit/app"); o.Module != "" {
		t.Errorf("a row of no module names one: %+v", o)
	}
	raw, err := json.Marshal(off)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"module":"zhen"`) {
		t.Errorf("the status file's row: %s", raw)
	}
	raw, _ = json.Marshal(find(rows, "west/unit/app"))
	if strings.Contains(string(raw), "module") {
		t.Errorf("a row of no module has the field: %s", raw)
	}
}
