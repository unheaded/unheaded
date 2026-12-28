// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

//go:build linux

package ebpf

import "testing"

func TestKernelVersion_AtLeast(t *testing.T) {
	v := KernelVersion{Major: 5, Minor: 10, Patch: 3}
	for _, c := range []struct {
		major, minor, patch int
		want                bool
	}{
		{5, 10, 3, true}, {5, 10, 2, true}, {5, 9, 99, true}, {4, 99, 99, true},
		{5, 10, 4, false}, {5, 11, 0, false}, {6, 0, 0, false},
	} {
		if got := v.AtLeast(c.major, c.minor, c.patch); got != c.want {
			t.Errorf("%s at least %d.%d.%d = %v", v, c.major, c.minor, c.patch, got)
		}
	}
}

func TestParseKernelVersion(t *testing.T) {
	for in, want := range map[string]string{
		"7.0.0-48-generic": "7.0.0", "6.12.63": "6.12.63", "6.12-rc1": "6.12.0", "5.15.0+": "5.15.0",
	} {
		if got, err := parseKernelVersion(in); err != nil || got.String() != want {
			t.Errorf("%q = %s, %v; want %s", in, got, err, want)
		}
	}
	for _, in := range []string{"", "6", "x.1.2", "6.x.2"} {
		if got, err := parseKernelVersion(in); err == nil {
			t.Errorf("%q = %s", in, got)
		}
	}
}
