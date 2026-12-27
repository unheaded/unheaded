// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"slices"
	"testing"
)

func TestListenSetting(t *testing.T) {
	for _, c := range []struct {
		port, listen string
		want         []string
	}{
		{"", "", []string{":19000"}},
		{"19555", "", []string{":19555"}},
		{"19555", "127.0.0.1:19001,[::1]:19001", []string{"127.0.0.1:19001", "[::1]:19001"}},
	} {
		t.Setenv("PORT", c.port)
		t.Setenv("TIMEGURU_LISTEN", c.listen)
		got, err := loadConfig()
		if err != nil || !slices.Equal(got.Listen, c.want) {
			t.Errorf("PORT=%q TIMEGURU_LISTEN=%q: %q, %v; want %q", c.port, c.listen, got.Listen, err, c.want)
		}
	}
	t.Setenv("TIMEGURU_LISTEN", "127.0.0.1")
	if _, err := loadConfig(); err == nil {
		t.Error("an address with no port was taken")
	}
}
