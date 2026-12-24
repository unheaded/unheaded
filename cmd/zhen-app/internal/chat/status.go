// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package chat

import (
	"context"
	"fmt"
	"io/fs"
	"math"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// The status commands read the probes' answers, the kernel's memory table and
// the size of the root file system. They start no program and ask nothing that
// is not in the settings.

const (
	theWell     = "the well (PG)"
	notReadable = "not readable here"
)

// service is one line of the status views.
type service struct {
	name string
	up   bool
}

// services is every service of the settings, and the Well.
func (c *Chat) services(ctx context.Context) []service {
	urls := make([]string, len(c.cfg.Health))
	for i, t := range c.cfg.Health {
		urls[i] = t.URL
	}
	var all []service
	for i, up := range c.cfg.Probes.Up(ctx, urls...) {
		all = append(all, service{c.cfg.Health[i].Label, up})
	}
	return append(all, service{theWell, c.cfg.Well.Connected()})
}

// down is the names of those that do not answer.
func down(all []service) []string {
	var names []string
	for _, s := range all {
		if !s.up {
			names = append(names, s.name)
		}
	}
	return names
}

func (c *Chat) healthCommand(ctx context.Context) string {
	all := c.services(ctx)
	text := "**Kingdom Service Health:**\n"
	for _, s := range all {
		mark := "✗"
		if s.up {
			mark = "✓"
		}
		text += "\n  " + mark + " " + s.name
	}
	return fmt.Sprintf("%s\n\n**%d/%d healthy**", text, len(all)-len(down(all)), len(all))
}

func (c *Chat) driftCommand(ctx context.Context) string {
	all := c.services(ctx)
	text := "**Bailiff Drift Report:**\n"
	for _, s := range all {
		if s.up {
			text += "\n  ✓ " + s.name + " — running"
		} else {
			text += "\n  ✗ " + s.name + " — **DRIFT: should be running but does not answer**"
		}
	}
	if n := len(down(all)); n > 0 {
		text += fmt.Sprintf("\n\n**%d drift(s) detected.** The service-health-sweep runbook has the details.", n)
	} else {
		text += "\n\n**No drift detected.** Every service answers."
	}
	return text + "\n\nChecked: the services this app knows (ZHEN_HEALTH_TARGETS), not the host's units."
}

func (c *Chat) kingdomCommand(ctx context.Context) string {
	all := c.services(ctx)
	away := down(all)
	text := fmt.Sprintf("**Kingdom Status Report**\n\n**Services:** %d/%d healthy", len(all)-len(away), len(all))
	if len(away) > 0 {
		text += " (down: " + strings.Join(away, ", ") + ")"
	}
	proc := c.cfg.Proc
	if proc == nil {
		proc = os.DirFS("/proc")
	}
	return text + "\n**Memory:** " + memory(proc) + "\n**Disk /:** " + disk("/")
}

// memory is what is in use of a host's memory, from the kernel's table.
func memory(proc fs.FS) string {
	text, err := fs.ReadFile(proc, "meminfo")
	if err != nil {
		return notReadable
	}
	kib := map[string]int64{}
	for line := range strings.Lines(string(text)) {
		if words := strings.Fields(line); len(words) > 1 {
			if n, err := strconv.ParseInt(words[1], 10, 64); err == nil {
				kib[strings.TrimSuffix(words[0], ":")] = n
			}
		}
	}
	total, there := kib["MemTotal"]
	free, known := kib["MemAvailable"]
	if !there || !known || free > total {
		return notReadable
	}
	return fmt.Sprintf("%d MB / %d MB (swap: %d MB)", (total-free)/1024, total/1024, (kib["SwapTotal"]-kib["SwapFree"])/1024)
}

// disk is what is in use of the file system path is on.
func disk(path string) string {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return notReadable
	}
	return usage(&st)
}

// usage counts as df does: the part of what a user can have, rounded up. The
// blocks kept for root are in the size alone.
func usage(st *syscall.Statfs_t) string {
	const gib = 1 << 30
	block := float64(st.Frsize) // Bsize is the size to read by, and larger on some file systems
	size, used, free := float64(st.Blocks)*block, float64(st.Blocks-st.Bfree)*block, float64(st.Bavail)*block
	if used+free <= 0 {
		return notReadable
	}
	return fmt.Sprintf("%.1f GiB used / %.1f GiB (%.0f%%)", used/gib, size/gib, math.Ceil(100*used/(used+free)))
}
