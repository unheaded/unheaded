// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package disk

import (
	"io/fs"
	"testing"
)

func TestOthers(t *testing.T) {
	for _, c := range []struct {
		mode        fs.FileMode
		owner, self int64
		want        bool
	}{{0o644, 0, 5, false}, {0o600, 5, 5, false}, {0o644, 6, 5, true}, {0o664, 0, 5, true}, {0o646, 0, 5, true}, {0o640, 6, 0, true}} {
		if got := others(c.mode, c.owner, c.self); got != c.want {
			t.Errorf("%o of %d for %d: %v", c.mode, c.owner, c.self, got)
		}
	}
}
