// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"os/exec"
	"strings"
	"testing"
)

// TestPageUnderOtherWriters runs testdata/board_writers.cjs under node: what
// the page sends when it saves, and what it does when the card has changed,
// is deleted, or the Well is away.
func TestPageUnderOtherWriters(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	if out, err := exec.Command(node, "testdata/board_writers.cjs", "static/js").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// TestStreamClient runs testdata/stream.cjs under node: the page says when its
// stream is gone, and comes back by itself however long the server was away.
func TestStreamClient(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	if out, err := exec.Command(node, "testdata/stream.cjs", "static/js").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// Every id the page's scripts need for a notice is in the page.
func TestPageHasItsNotices(t *testing.T) {
	page, err := staticFiles.ReadFile("static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"boardState", "taskNotice", "detailNotice", "detailNoticeText", "detailReload", "deleteNotice"} {
		if strings.Count(string(page), `id="`+id+`"`) != 1 {
			t.Errorf("index.html: want one element with id %s", id)
		}
	}
	archive, err := staticFiles.ReadFile("static/js/archive.js")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(archive), "setInterval(") {
		t.Error("archive.js reads its list on a timer: every open page would ask the Well")
	}
}
