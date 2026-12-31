// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package record

import "testing"

func TestExpand(t *testing.T) {
	if s, err := expand("{n} left", map[string]string{"n": "3"}); s != "3 left" || err != nil {
		t.Error(s, err)
	}
	if s, _ := expand("{n} left", map[string]string{"n": ""}); s != "not read left" {
		t.Errorf("a missing number must say so, got %q", s)
	}
	if _, err := expand("{typo}", nil); err == nil {
		t.Error("an unknown placeholder passed")
	}
}

func TestQuiet(t *testing.T) {
	q := quiet(map[string]int{"2026-01-01": 1, "2026-01-12": 1, "2026-01-24": 2})
	if len(q) != 1 || q[0] != (Quiet{"2026-01-12", "2026-01-24"}) {
		t.Error(q)
	}
}
