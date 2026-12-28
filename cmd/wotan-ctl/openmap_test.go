// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"unheaded/pkg/upc"
)

const (
	asMain      = "WOTAN_CTL_TEST_MAIN"
	refuseAfter = "WOTAN_CTL_TEST_REFUSE"
)

// shortMap takes left updates and refuses the next.
type shortMap struct{ left int }

func (s *shortMap) ValueSize() uint32 { return 144 }
func (s *shortMap) Close() error      { return nil }
func (s *shortMap) Update(_, _ []byte) error {
	if s.left--; s.left < 0 {
		return errors.New("map refused")
	}
	return nil
}

// TestMain lets a test run this binary as wotan-ctl, for its exit status.
func TestMain(m *testing.M) {
	if os.Getenv(asMain) != "" {
		if spec := os.Getenv(refuseAfter); spec != "" { // MAP:N, a live map that takes N updates
			name, n, _ := strings.Cut(spec, ":")
			left, _ := strconv.Atoi(n)
			openMap = func(p string) (*BPFMap, error) {
				m := &shortMap{left: 1 << 30}
				if filepath.Base(p) == name {
					m.left = left
				}
				return &BPFMap{m: m}, nil
			}
		}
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

// A live map that refuses an update ends the command with exit status 1. It
// says how far it got, and never that it finished.
func TestExitStatusOfARefusedUpdate(t *testing.T) {
	image := filepath.Join(t.TempDir(), "prog.mbc")
	if err := os.WriteFile(image, make([]byte, 12), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		refuse, want string
		args         []string
	}{
		{"ROM_MAP:2", "stopped after 2 of 3 instructions (CPU state not set)", []string{"load-rom", "--file", image}},
		{"CPU_MAP:0", "the program is loaded but the CPU state is not set", []string{"load-rom", "--file", image}},
		{"RAM_MAP:5", "stopped after 5 of ", []string{"boot", "--kernel", image}},
		{"CPU_MAP:0", "the memory is written but the CPU state is not set", []string{"boot", "--kernel", image}},
		{"RAM_MAP:3", "stopped after 3 of ", []string{"mkfs"}},
	} {
		cmd := exec.CommandContext(t.Context(), os.Args[0], c.args...)
		cmd.Env = append(os.Environ(), asMain+"=1", refuseAfter+"="+c.refuse)
		var out, errOut strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &errOut
		_ = cmd.Run()
		if got := cmd.ProcessState.ExitCode(); got != 1 {
			t.Errorf("%v with %s: exit %d, want 1", c.args, c.refuse, got)
		}
		if !strings.Contains(errOut.String(), c.want) || !strings.Contains(errOut.String(), "map refused") {
			t.Errorf("%v with %s: stderr %q, want %q", c.args, c.refuse, errOut.String(), c.want)
		}
		if strings.Contains(out.String(), "Complete ===") || strings.Contains(out.String(), "Initialized CPU state") {
			t.Errorf("%v with %s: says it finished:\n%s", c.args, c.refuse, out.String())
		}
	}
}

// keepingMap keeps what is written.
type keepingMap map[uint32][]byte

func (k keepingMap) ValueSize() uint32 { return 144 }
func (k keepingMap) Close() error      { return nil }
func (k keepingMap) Update(key, value []byte) error {
	k[binary.LittleEndian.Uint32(key)] = bytes.Clone(value)
	return nil
}

// What the three commands write is what they were given: the program at its
// place, the ramdisk and the command line in RAM, the CPU at the kernel.
func TestWhatIsWritten(t *testing.T) {
	defer func(f func(string) (*BPFMap, error)) { openMap = f }(openMap)
	maps := map[string]keepingMap{}
	openMap = func(p string) (*BPFMap, error) {
		m := keepingMap{}
		maps[filepath.Base(p)] = m
		return &BPFMap{m: m}, nil
	}
	dir := t.TempDir()
	prog, disk := filepath.Join(dir, "prog.mbc"), filepath.Join(dir, "disk.img")
	for p, b := range map[string]string{prog: "AAAABBBB", disk: "DISK"} {
		if err := os.WriteFile(p, []byte(b), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if err := newLoadRomCmd().RunFunc(testContext(), []string{"--file", prog, "--flow-label", "0x1234567"}); err != nil {
		t.Fatal(err)
	}
	if rom := maps["ROM_MAP"]; len(rom) != 2 || string(rom[0]) != "AAAA" || string(rom[1]) != "BBBB" {
		t.Errorf("ROM_MAP holds %v", rom)
	}
	if cpu := maps["CPU_MAP"]; len(cpu) != 1 || len(cpu[0x234567]) != 144 {
		t.Errorf("CPU_MAP holds %v", cpu)
	}

	if err := newBootCmd().RunFunc(testContext(), []string{"--kernel", prog, "--ramdisk", disk, "--args", "con=0"}); err != nil {
		t.Fatal(err)
	}
	ram := maps["RAM_MAP"]
	for at, want := range map[uint32]string{upc.KernelBase >> 2: "AAAA", upc.RamdiskBase >> 2: "DISK", upc.BootArgsBaseWord: "con="} {
		if string(ram[at]) != want {
			t.Errorf("RAM word %#x is %q, want %q", at, ram[at], want)
		}
	}
	cpu := maps["CPU_MAP"][0]
	if pc, sp := binary.LittleEndian.Uint32(cpu[64:]), binary.LittleEndian.Uint32(cpu[60:]); pc != upc.KernelBase>>2 || sp != upc.StackTopDefault {
		t.Errorf("the CPU starts at word %#x with its stack at %#x", pc, sp)
	}

	// The image in the map and the image in the file are the same one.
	img := filepath.Join(dir, "fs.img")
	for _, args := range [][]string{nil, {"--output", img}} {
		if err := newMkfsCmd().RunFunc(testContext(), args); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(img)
	if err != nil || len(b) == 0 {
		t.Fatalf("image of %d bytes: %v", len(b), err)
	}
	ram = maps["RAM_MAP"]
	for i := 0; i+4 <= len(b); i += 4 {
		want := string(b[i : i+4])
		if got := string(ram[uint32(upc.RamdiskBase+i)>>2]); got != want && !(got == "" && want == "\x00\x00\x00\x00") {
			t.Fatalf("word %d is %q in the map and %q in the file", i/4, got, want)
		}
	}
	if err := newMkfsCmd().RunFunc(testContext(), []string{"--output", "/dev/full"}); err == nil {
		t.Error("an image that could not be written is no error")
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
