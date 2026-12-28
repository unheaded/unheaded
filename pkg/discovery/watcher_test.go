// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package discovery

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestConfigWatcher(t *testing.T) {
	const config = `service: {name: svc, version: "%s"}
network: {port: 19000}
deployment: {tier: presentation}
runtime: {binary: svc}
`
	dir := t.TempDir()
	path := filepath.Join(dir, "svc", "config.yaml")
	if err := os.Mkdir(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	events := make(chan ConfigEvent, 16)
	w := NewConfigWatcher(dir, time.Hour)
	w.OnChange(func(e ConfigEvent) { events <- e })
	for _, step := range []struct{ name, content, want string }{
		{"no file", "", ""},
		{"new", fmt.Sprintf(config, "1.0.0"), "added svc 1.0.0"},
		{"the same", fmt.Sprintf(config, "1.0.0"), ""},
		{"changed", fmt.Sprintf(config, "2.0.0"), "modified svc 2.0.0"},
		{"broken", "service: {name: svc}", ""},
		{"gone", "", "removed svc"},
		{"still gone", "", ""},
	} {
		if step.content == "" {
			_ = os.Remove(path)
		} else if err := os.WriteFile(path, []byte(step.content), 0o644); err != nil {
			t.Fatal(err)
		}
		w.scan()
		got := ""
		for len(events) > 0 {
			e := <-events
			got += e.Type.String() + " " + e.ServiceName
			if e.Config != nil {
				got += " " + e.Config.Service.Version
			}
		}
		if got != step.want {
			t.Errorf("%s: events %q, want %q", step.name, got, step.want)
		}
	}

	// Start scans at once and again every interval.
	w.interval = time.Millisecond
	w.Start()
	defer w.Stop()
	for i, v := range []string{"3.0.0", "4.0.0"} {
		// By rename, so that the watcher never reads half a file.
		if err := os.WriteFile(path+".new", []byte(fmt.Sprintf(config, v)), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".new", path); err != nil {
			t.Fatal(err)
		}
		select {
		case e := <-events:
			if e.Config == nil || e.Config.Service.Version != v {
				t.Fatalf("event %d: %+v, want version %s", i, e, v)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("version %s not seen", v)
		}
	}
}

func TestConfigEventType_String(t *testing.T) {
	tests := []struct {
		t    ConfigEventType
		want string
	}{
		{ConfigAdded, "added"},
		{ConfigModified, "modified"},
		{ConfigRemoved, "removed"},
		{ConfigEventType(99), "unknown(99)"},
	}

	for _, tt := range tests {
		if got := tt.t.String(); got != tt.want {
			t.Errorf("ConfigEventType(%d).String() = %q, want %q", int(tt.t), got, tt.want)
		}
	}
}
