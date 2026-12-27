// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The unit's ExecStop runs after an operator has switched the persona off or
// taken it out of the file; its namespace stayed on the host.
func TestPersonaNet_DownNeedsNoPersonaThatIsOn(t *testing.T) {
	for name, src := range map[string]string{
		"switched off": "personas:\n  - {name: web, kind: web, enabled: false}\n",
		"gone":         "personas: []\n",
		"host_subnet":  "persona_net: {mode: host_subnet, v4: \"10.10.20.200-10.10.20.207\", v6: \"\", parent: enp5s0}\npersonas:\n  - {name: web, kind: web}\n",
	} {
		c, err := parseConfig(strings.NewReader(src))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		down, err := renderDown(c, "web", hostNet{})
		if err != nil || !strings.Contains(text(down), "netns del hp-web") {
			t.Errorf("%s: down = %q, %v", name, text(down), err)
		}
	}
	if _, err := renderDown(Config{PersonaNet: defaultPersonaNet()}, "../x", hostNet{}); err == nil {
		t.Error("a name that is no persona's was taken")
	}
}

// In host_subnet mode down was refused for want of a prefix that only up
// reads. Without root the furthest it comes is the word that it needs root.
func TestPersonaNet_DownInHostSubnetComesToItsSteps(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("as root this would run the steps")
	}
	path := filepath.Join(t.TempDir(), "h.yaml")
	src := "persona_net: {mode: host_subnet, v4: \"10.10.20.200-10.10.20.207\", v6: \"\", parent: enp5s0}\npersonas:\n  - {name: web, kind: web}\n"
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errw bytes.Buffer
	if code := run([]string{"persona-net", "down", "-config", path, "web"}, &out, &errw); code != 1 || !strings.Contains(errw.String(), "need root") {
		t.Errorf("exit %d: %s", code, errw.String())
	}
}

// failingListener fails n times, then is closed.
type failingListener struct{ n int }

func (l *failingListener) Accept() (net.Conn, error) {
	if l.n--; l.n < 0 {
		return nil, net.ErrClosed
	}
	return nil, errors.New("accept4: too many open files")
}
func (*failingListener) Close() error   { return nil }
func (*failingListener) Addr() net.Addr { return &net.TCPAddr{} }

// A stranger who takes the last descriptor made the persona spin.
func TestPersona_AFailedAcceptWaits(t *testing.T) {
	ps := &persona{p: Persona{Name: "web", Kind: kindWeb}}
	start := time.Now()
	ps.accept(gated{Listener: &failingListener{n: 3}, ps: ps}, 80)
	if took := time.Since(start); took < 3*acceptPause {
		t.Errorf("three failed accepts in %v, want at least %v", took, 3*acceptPause)
	}
}
