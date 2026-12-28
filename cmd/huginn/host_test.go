// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import (
	"fmt"
	"strings"
	"testing"
)

// Each series serves the reading it is named for: a different number in every
// field, and the whole text.
func TestPromText_EachSeriesItsOwnReading(t *testing.T) {
	got := promText("west", HostSummary{
		CPUPercent: 1, MemoryTotal: 2, MemoryUsed: 3, MemoryPercent: 4, SwapTotal: 5, SwapUsed: 6,
		Load1m: 7, Load5m: 8, Load15m: 9, UptimeSeconds: 10,
		NetConns:     NetConnections{Established: 11, TimeWait: 12, CloseWait: 13},
		ProcessTotal: 14, ProcessZombie: 15, Hostname: "west", Kernel: "7.0",
		Disks: []DiskInfo{{Mount: "/", Filesystem: "/dev/a", SizeBytes: 16, UsedBytes: 17, AvailBytes: 18, UsePercent: 19}},
	})
	var want strings.Builder
	for i, n := range strings.Fields(`host_cpu_percent host_memory_total_bytes host_memory_used_bytes host_memory_percent
		host_swap_total_bytes host_swap_used_bytes host_load1 host_load5 host_load15 host_uptime_seconds
		host_net_tcp_established host_net_tcp_time_wait host_net_tcp_close_wait host_procs_total host_procs_zombie`) {
		fmt.Fprintf(&want, "%s{host=\"west\"} %d\n", n, i+1)
	}
	for i, n := range []string{"total_bytes", "used_bytes", "avail_bytes", "use_percent"} {
		fmt.Fprintf(&want, "host_disk_%s{host=\"west\",mount=\"/\",device=\"/dev/a\"} %d\n", n, i+16)
	}
	want.WriteString("host_info{host=\"west\",hostname=\"west\",kernel=\"7.0\"} 1\n")
	if got != want.String() {
		t.Errorf("got:\n%s\nwant:\n%s", got, want.String())
	}
}

// A device whose first mount is a file, or is not there to ask, is reported at
// the next one, once; what is no disk is not reported.
func TestDisksIn(t *testing.T) {
	dir, other := t.TempDir(), t.TempDir()
	got := disksIn(strings.NewReader(strings.Join([]string{
		"/dev/a /proc/version ext4 rw 0 0",
		"/dev/a " + dir + "/none ext4 rw 0 0",
		"/dev/a " + dir + " ext4 rw 0 0",
		"/dev/a " + other + " ext4 rw 0 0",
		"/dev/loop3 " + other + " ext4 rw 0 0",
		"/dev/b " + other + " squashfs ro 0 0",
		"none " + other + " ext4 rw 0 0",
		"short line",
	}, "\n")))
	if len(got) != 1 || got[0].Mount != dir || got[0].Filesystem != "/dev/a" || got[0].SizeBytes == 0 ||
		got[0].UsedBytes > got[0].SizeBytes || got[0].UsePercent < 0 || got[0].UsePercent > 100 {
		t.Errorf("got %+v, want /dev/a at %s alone", got, dir)
	}
}
