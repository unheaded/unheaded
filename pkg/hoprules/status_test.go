// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package hoprules

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// statusMaps is a MapReader over map name -> key bytes -> value bytes.
type statusMaps map[string]map[string][]byte

func (f statusMaps) Lookup(mapName string, key []byte) ([]byte, error) {
	m, ok := f[mapName]
	if !ok {
		return nil, errors.New("no such pin: " + mapName)
	}
	return m[string(key)], nil
}

func (f statusMaps) Iterate(string, func(key, value []byte) error) error { return nil }

func le32(n uint32) string { return string(binary.LittleEndian.AppendUint32(nil, n)) }
func le64(n uint64) []byte { return binary.LittleEndian.AppendUint64(nil, n) }

func TestReadStatus_ModeLimitsAndCounters(t *testing.T) {
	maps := statusMaps{
		"CONFIG": {le32(0): le64(7), le32(3): le64(12), le32(4): le64(1)},
		"STATS":  {le32(0): le64(900), le32(3): le64(5), le32(15): le64(4), le32(16): le64(1), le32(18): le64(0)},
	}
	st, err := ReadStatus(maps)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode != ModeObserve || st.HopID != 7 || st.MaxHops != 12 {
		t.Errorf("mode %v hop %d max hops %d, want observe 7 12", st.Mode, st.HopID, st.MaxHops)
	}
	want := map[string]uint64{"packets_total": 900, "monad_found": 5, "checks_run": 4, "checks_failed": 1, "checks_enforced": 0, "checks_enforce_refused": 0}
	got := map[string]uint64{}
	for _, c := range st.Counters {
		got[c.Name] = c.Value
	}
	for name, v := range want {
		if g, ok := got[name]; !ok || g != v {
			t.Errorf("%s = %d (present %v), want %d", name, g, ok, v)
		}
	}
	if len(st.Counters) != len(StatNames) {
		t.Errorf("%d counters, want every one of the %d named", len(st.Counters), len(StatNames))
	}
	for i := 1; i < len(st.Counters); i++ {
		if st.Counters[i-1].Key >= st.Counters[i].Key {
			t.Fatalf("counters are not in key order: %v", st.Counters)
		}
	}
}

// A hop that has seen no packet has empty maps: everything reads as zero and
// the mode as off, which is what the object does with them.
func TestReadStatus_EmptyMapsAreOffAndZero(t *testing.T) {
	st, err := ReadStatus(statusMaps{"CONFIG": {}, "STATS": {}})
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode != ModeOff || st.HopID != 0 || st.MaxHops != 0 {
		t.Errorf("status of empty maps: %+v", st)
	}
	for _, c := range st.Counters {
		if c.Value != 0 {
			t.Errorf("%s = %d in an empty map", c.Name, c.Value)
		}
	}
}

// The object treats a mode it does not know as off, and so does the reader.
func TestReadStatus_AnUnknownModeIsOff(t *testing.T) {
	st, err := ReadStatus(statusMaps{"CONFIG": {le32(4): le64(9)}, "STATS": {}})
	if err != nil || st.Mode != ModeOff {
		t.Fatalf("mode %d err %v, want off", uint64(st.Mode), err)
	}
	st, err = ReadStatus(statusMaps{"CONFIG": {le32(4): le64(2)}, "STATS": {}})
	if err != nil || st.Mode != ModeEnforce {
		t.Fatalf("mode %d err %v, want enforce as written", uint64(st.Mode), err)
	}
}

func TestReadStatus_RefusesAValueOfAnotherSize(t *testing.T) {
	for _, maps := range []statusMaps{
		{"CONFIG": {le32(4): {1, 0, 0, 0}}, "STATS": {}},
		{"CONFIG": {}, "STATS": {le32(15): {1}}},
	} {
		if _, err := ReadStatus(maps); err == nil {
			t.Errorf("%v accepted", maps)
		}
	}
}

func TestReadStatus_PassesOnAMissingPin(t *testing.T) {
	if _, err := ReadStatus(statusMaps{"CONFIG": {}}); err == nil || !strings.Contains(err.Error(), "STATS") {
		t.Fatalf("err = %v, want one naming STATS", err)
	}
}

func TestCheckModeString(t *testing.T) {
	for m, want := range map[CheckMode]string{ModeOff: "off", ModeObserve: "observe", ModeEnforce: "enforce", 9: "off"} {
		if got := m.String(); got != want {
			t.Errorf("CheckMode(%d) = %q, want %q", uint64(m), got, want)
		}
	}
}

var statConst = regexp.MustCompile(`(?m)^const STAT_([A-Z0-9_]+): u32 = (\d+);`)

// StatNames is hop-ebpf's own list: every STAT_ key of the object under its
// name in lower case, and nothing else.
func TestStatNamesMatchTheObject(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "ebpf", "hop-ebpf", "src", "main.rs"))
	if err != nil {
		t.Fatal(err)
	}
	found := statConst.FindAllStringSubmatch(string(raw), -1)
	if len(found) < 19 {
		t.Fatalf("read %d STAT_ constants from hop-ebpf, want at least the 19 of ADR-125's day", len(found))
	}
	seen := map[uint32]bool{}
	for _, m := range found {
		n, err := strconv.ParseUint(m[2], 10, 32)
		if err != nil {
			t.Fatal(err)
		}
		key := uint32(n)
		seen[key] = true
		if got, want := StatNames[key], strings.ToLower(m[1]); got != want {
			t.Errorf("STATS key %d is %q here and %q in hop-ebpf", key, got, want)
		}
	}
	for key, name := range StatNames {
		if !seen[key] {
			t.Errorf("STATS key %d (%s) is not in hop-ebpf", key, name)
		}
	}
}
