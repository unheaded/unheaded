// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package chat

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
	"time"
)

func TestTheHealthOfTheServices(t *testing.T) {
	b := newBench(t)
	want := "**Kingdom Service Health:**\n\n  ✓ zhen-agentd (gate)\n  ✗ kanban\n  ✓ the well (PG)\n\n**2/3 healthy**"
	for _, q := range []string{"health", "service health", "Check Health", "status"} {
		if got := b.command(q); got != want {
			t.Errorf("%q: %q", q, got)
		}
	}
	b.well.connected = false
	if got := b.command("health"); !strings.Contains(got, "✗ the well (PG)") || !strings.Contains(got, "**1/3 healthy**") {
		t.Errorf("no Well: %q", got)
	}
}

func TestADriftIsAServiceThatDoesNotAnswer(t *testing.T) {
	b := newBench(t)
	const checked = "\n\nChecked: the services this app knows (ZHEN_HEALTH_TARGETS), not the host's units."
	want := "**Bailiff Drift Report:**\n\n  ✓ zhen-agentd (gate) — running\n  ✗ kanban — **DRIFT: should be running but does not answer**\n  ✓ the well (PG) — running" +
		"\n\n**1 drift(s) detected.** The service-health-sweep runbook has the details." + checked
	for _, q := range []string{"drift check", "bailiff", "check drift", "Drift"} {
		if got := b.command(q); got != want {
			t.Errorf("%q: %q", q, got)
		}
	}
	b = newBench(t, func(c *Config) { c.Health = c.Health[:1] })
	want = "**Bailiff Drift Report:**\n\n  ✓ zhen-agentd (gate) — running\n  ✓ the well (PG) — running\n\n**No drift detected.** Every service answers." + checked
	if got := b.command("drift"); got != want {
		t.Errorf("none: %q", got)
	}
}

func TestTheKingdomsStatus(t *testing.T) {
	proc := meminfo("MemTotal:       14336000 kB\nMemFree:          100 kB\nMemAvailable:    9216000 kB\nSwapTotal:       2048000 kB\nSwapFree:        1024000 kB\nHugePages_Total:       0\n")
	b := newBench(t, func(c *Config) { c.Proc = proc })
	want := regexp.MustCompile(`^\*\*Kingdom Status Report\*\*\n\n\*\*Services:\*\* 2/3 healthy \(down: kanban\)\n\*\*Memory:\*\* 5000 MB / 14000 MB \(swap: 1000 MB\)\n` +
		`\*\*Disk /:\*\* \d+\.\d GiB used / \d+\.\d GiB \(\d+%\)$`)
	for _, q := range []string{"kingdom status", "Kingdom", "full status", "dashboard"} {
		if got := b.command(q); !want.MatchString(got) {
			t.Errorf("%q: %q", q, got)
		}
	}
	b = newBench(t, func(c *Config) { c.Health = c.Health[:1]; c.Proc = fstest.MapFS{} })
	if got := b.command("kingdom"); !strings.Contains(got, "**Services:** 2/2 healthy\n**Memory:** not readable here\n") {
		t.Errorf("no meminfo: %q", got)
	}
	// Without a setting it is the kernel's.
	if got := newBench(t).command("kingdom"); !regexp.MustCompile(`\*\*Memory:\*\* \d+ MB / [1-9]\d* MB`).MatchString(got) {
		t.Errorf("this host's: %q", got)
	}
}

func meminfo(text string) fs.FS { return fstest.MapFS{"meminfo": {Data: []byte(text)}} }

func TestAMeminfoThatIsNone(t *testing.T) {
	for _, text := range []string{"", "MemTotal: 10 kB\n", "MemAvailable: 10 kB\n", "MemTotal: x kB\nMemAvailable: 10 kB\n", "MemTotal: 10 kB\nMemAvailable: 20 kB\n"} {
		if got := memory(meminfo(text)); got != notReadable {
			t.Errorf("%q: %q", text, got)
		}
	}
}

// TestTheDiskAsDfCountsIt: what is kept for root is neither used nor free.
func TestTheDiskAsDfCountsIt(t *testing.T) {
	const gib = 1 << 30 / 4096
	for want, st := range map[string]syscall.Statfs_t{
		"60.0 GiB used / 100.0 GiB (64%)": {Bsize: 1 << 17, Frsize: 4096, Blocks: 100 * gib, Bfree: 40 * gib, Bavail: 35 * gib},
		"0.0 GiB used / 1.0 GiB (0%)":     {Bsize: 1 << 17, Frsize: 4096, Blocks: gib, Bfree: gib, Bavail: gib},
		notReadable:                       {Bsize: 1 << 17, Frsize: 4096},
	} {
		if got := usage(&st); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
	if got := disk(filepath.Join(t.TempDir(), "none")); got != notReadable {
		t.Errorf("a path that is not there: %q", got)
	}
}

// TestTheStatusCommandsAskTheTable: every address is a setting, and a service
// that hangs is given up on.
func TestTheStatusCommandsAskTheTable(t *testing.T) {
	src, err := os.ReadFile("status.go")
	if err != nil {
		t.Fatal(err)
	}
	if found := regexp.MustCompile(`\b\d{5}\b|\b8081\b|https?:|localhost|127\.`).Find(src); found != nil {
		t.Errorf("status.go names %s", found)
	}
	hold := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-hold }))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(hold) }) // before the server's own Close
	b := newBench(t, func(c *Config) {
		c.Health = []Target{{"one", srv.URL}, {"two", srv.URL}, {"three", srv.URL}}
		c.Probes.Timeout = 1500 * time.Millisecond
	})
	for _, q := range []string{"health", "kingdom", "drift"} {
		began := time.Now()
		if got := b.command(q); !strings.Contains(got, "three") {
			t.Errorf("%q: %q", q, got)
		}
		if took := time.Since(began); took > 2900*time.Millisecond { // two in a row would be 3 s
			t.Errorf("%q took %s", q, took)
		}
	}
	if got := b.daemon.paths(); got != nil {
		t.Errorf("the daemon was called: %q", got)
	}
	if status, got := b.ask("health of wotan"); status != http.StatusOK || got["from_command"] != nil {
		t.Errorf("a question is a command: %v", got)
	}
}
