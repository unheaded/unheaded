// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"io"
	"strings"
	"testing"
)

// os/exec fills a command's output writer with io.Copy, which hands the whole
// stream to the writer's ReadFrom when it has one. A cap that lives in Write
// alone is then never asked.
func TestCappedHoldsUnderIOCopy(t *testing.T) {
	c := &capped{max: 16}
	n, err := io.Copy(c, strings.NewReader(strings.Repeat("x", 1<<20)))
	if err != nil || n != 1<<20 {
		t.Fatalf("copy: n=%d err=%v, want everything taken and no error", n, err)
	}
	if got := len(c.Bytes()); got != 16 {
		t.Fatalf("kept %d bytes, want the first 16", got)
	}
	if _, ok := any(c).(io.ReaderFrom); ok {
		t.Fatal("capped has a ReadFrom: io.Copy goes around Write")
	}
}
