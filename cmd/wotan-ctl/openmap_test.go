// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const asMain = "WOTAN_CTL_TEST_MAIN"

// TestMain lets a test run this binary as wotan-ctl, for its exit status.
func TestMain(m *testing.M) {
	if os.Getenv(asMain) != "" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func writeImage(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "prog.mbc")
	if err := os.WriteFile(p, []byte{0, 0, 0, 0x28}, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// A map that cannot be opened ends the command with exit status 1; a dry run
// needs no map.
func TestExitStatusWithoutMaps(t *testing.T) {
	image := writeImage(t)
	noMaps := filepath.Join(t.TempDir(), "none")
	for _, args := range [][]string{
		{"load-rom", "--file", image, "--flow-label", "1"},
		{"boot", "--kernel", image},
		{"mkfs"},
	} {
		args = append(args, "--map-pin", noMaps)
		for _, dry := range []bool{false, true} {
			want := 1
			if dry {
				args, want = append(args, "--dry-run"), 0
			}
			cmd := exec.CommandContext(t.Context(), os.Args[0], args...)
			cmd.Env = append(os.Environ(), asMain+"=1")
			out, err := cmd.CombinedOutput()
			if got := cmd.ProcessState.ExitCode(); got != want {
				t.Errorf("%v: exit %d (%v), want %d\n%s", args, got, err, want, out)
			}
			if !dry && !strings.Contains(string(out), noMaps) {
				t.Errorf("%v: the map is not named in\n%s", args, out)
			}
		}
	}
}

// With one of its maps missing a command writes to neither, and closes what
// it had opened; with both it writes them.
func TestNothingIsWrittenUnlessEveryMapOpens(t *testing.T) {
	image := writeImage(t)
	defer func(f func(string) (*BPFMap, error)) { openMap = f }(openMap)
	for name, run := range map[string]func() error{
		"load-rom": func() error { return newLoadRomCmd().RunFunc(testContext(), []string{"--file", image}) },
		"boot":     func() error { return newBootCmd().RunFunc(testContext(), []string{"--kernel", image}) },
		"mkfs":     func() error { return newMkfsCmd().RunFunc(testContext(), nil) },
	} {
		for _, missing := range []string{"ROM_MAP", "RAM_MAP", "CPU_MAP", ""} {
			opened, closed, written, refused := 0, 0, 0, false
			openMap = func(p string) (*BPFMap, error) {
				if filepath.Base(p) == missing {
					refused = true
					return nil, os.ErrPermission
				}
				opened++
				return &BPFMap{m: &countingMap{written: &written, closed: &closed}}, nil
			}
			err := run()
			if errors.Is(err, os.ErrPermission) != refused || (err != nil) != refused {
				t.Errorf("%s without %q: %v", name, missing, err)
			}
			if (written == 0) != refused {
				t.Errorf("%s without %q: %d writes", name, missing, written)
			}
			if opened != closed {
				t.Errorf("%s without %q: %d maps opened, %d closed", name, missing, opened, closed)
			}
		}
	}
}

// load-rom reports a CPU state the map did not take.
func TestLoadRomReportsARefusedCpuState(t *testing.T) {
	image := writeImage(t)
	defer func(f func(string) (*BPFMap, error)) { openMap = f }(openMap)
	refused := errors.New("refused")
	openMap = func(p string) (*BPFMap, error) {
		m := &fakeElemMap{valueSize: 4}
		if filepath.Base(p) == "CPU_MAP" {
			m.err = refused
		}
		return &BPFMap{m: m}, nil
	}
	if err := loadRom(testContext(), 1, image, "x", false, false, false); !errors.Is(err, refused) {
		t.Errorf("load-rom: %v, want the map's refusal", err)
	}
}

type countingMap struct{ written, closed *int }

func (c *countingMap) ValueSize() uint32        { return 144 }
func (c *countingMap) Update(_, _ []byte) error { *c.written++; return nil }
func (c *countingMap) Close() error             { *c.closed++; return nil }
