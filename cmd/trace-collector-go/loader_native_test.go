// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

//go:build linux

package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"unheaded/pkg/ebpf"
)

// The latency-probe object holds six kprobe functions; pkg/ebpf's loader
// submits one program per object, so the native path loaded one of them,
// attached none (every per-function Attach was "program not found"), and
// main still reported latency_probe as loaded. LoadLatencyKprobes
// (cilium/ebpf) is the only path that can load it.
func TestNativeBPFLoader_RefusesKprobeObject(t *testing.T) {
	n := &NativeBPFLoader{programs: make(map[string]*nativeProgram)}
	for _, p := range []string{"/x/latency-probe", "/x/latency_probe"} {
		if err := n.Load(p); !errors.Is(err, errKprobeObjectUnsupported) {
			t.Errorf("Load(%q) = %v, want errKprobeObjectUnsupported", p, err)
		}
	}
	if len(n.programs) != 0 {
		t.Errorf("refused load registered %d programs", len(n.programs))
	}
}

// A program that could not be attached is an error of the call: it was a log
// line, and the collector went on to say that its programs are attached.
func TestAttachSaysWhatItCouldNotAttach(t *testing.T) {
	l, err := NewNativeBPFLoader(context.Background(), NativeBPFLoaderConfig{})
	if err != nil {
		t.Skipf("no native loader here: %v", err)
	}
	defer func() { _ = l.Close() }()
	if err := l.AttachXDP("lo"); err != nil {
		t.Fatalf("nothing to attach: %v", err)
	}
	l.programs["packet_marker"] = &nativeProgram{name: "packet_marker", specName: "packet_marker", progType: ebpf.TypeXDP}
	l.programs["other"] = &nativeProgram{name: "other", specName: "other", progType: ebpf.TypeTracepoint}
	if err := l.AttachXDP("lo"); err == nil || !strings.Contains(err.Error(), "packet_marker") || !strings.Contains(err.Error(), "other") {
		t.Fatalf("AttachXDP = %v, want both programs named", err)
	}
}
