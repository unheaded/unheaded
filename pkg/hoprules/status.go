// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package hoprules

import (
	"encoding/binary"
	"fmt"
	"sort"
)

const (
	statsMap = "STATS"

	configKeyHopID   = uint32(0)
	configKeyMaxHops = uint32(3)
)

// StatNames are hop-ebpf's STATS keys under the object's own names (its
// STAT_ constants in lower case). A test holds the two lists together.
var StatNames = map[uint32]string{
	0:  "packets_total",
	1:  "packets_ipv6",
	2:  "packets_hbh",
	3:  "monad_found",
	4:  "crc_bad",
	5:  "hop_limit_exceeded",
	6:  "circuit_open",
	7:  "sophia_hits",
	8:  "events_sent",
	9:  "events_dropped",
	10: "chaos_skipped",
	11: "action_drop",
	12: "action_trace",
	13: "action_sample",
	14: "action_mirror",
	15: "checks_run",
	16: "checks_failed",
	17: "checks_enforced",
	18: "checks_enforce_refused",
	20: "settings_rejected",
	21: "dos_ecn_set",
	22: "dos_dropped",
	23: "flow_control",
	24: "flow_data",
	25: "flow_bulk",
	26: "flow_unknown",
	27: "enforce_no_validator",
}

// Counter is one STATS entry.
type Counter struct {
	Key   uint32
	Name  string
	Value uint64
}

// Status is what a loaded hop-ebpf says about itself: its check mode, the two
// CONFIG settings that decide what it does to a packet, and its counters.
type Status struct {
	// Mode is CONFIG key 4 as the object reads it: anything but 1 and 2 is off.
	Mode CheckMode
	// HopID is CONFIG key 0, half of every validator's key.
	HopID uint64
	// MaxHops is CONFIG key 3: 0 is no limit; at or above it the object drops
	// the packet in every build and mode (ADR-125, "Hop limit 2026-11-24").
	MaxHops uint64
	// Counters holds every key of StatNames in key order; a key the object
	// has not counted yet reads 0.
	Counters []Counter
}

// String names the mode as the object treats it: a value it does not know is
// off.
func (m CheckMode) String() string {
	switch m {
	case ModeObserve:
		return "observe"
	case ModeEnforce:
		return "enforce"
	}
	return "off"
}

// ReadStatus reads the mode, the hop id, the hop limit and the counters. It
// writes nothing: SetMode stays the one writer of the mode.
func ReadStatus(r MapReader) (Status, error) {
	var st Status
	cfg := func(key uint32) (uint64, error) { return readU64(r, configMap, key) }
	mode, err := cfg(configKeyCheck)
	if err != nil {
		return st, err
	}
	if st.Mode = CheckMode(mode); st.Mode != ModeObserve && st.Mode != ModeEnforce {
		st.Mode = ModeOff
	}
	if st.HopID, err = cfg(configKeyHopID); err != nil {
		return st, err
	}
	if st.MaxHops, err = cfg(configKeyMaxHops); err != nil {
		return st, err
	}
	keys := make([]uint32, 0, len(StatNames))
	for key := range StatNames {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	for _, key := range keys {
		v, err := readU64(r, statsMap, key)
		if err != nil {
			return st, err
		}
		st.Counters = append(st.Counters, Counter{Key: key, Name: StatNames[key], Value: v})
	}
	return st, nil
}

// readU64 reads one u32 -> u64 entry; an absent key is 0, as the object reads it.
func readU64(r MapReader, mapName string, key uint32) (uint64, error) {
	raw, err := r.Lookup(mapName, binary.LittleEndian.AppendUint32(nil, key))
	if err != nil {
		return 0, fmt.Errorf("hoprules: %s: %w", mapName, err)
	}
	if raw == nil {
		return 0, nil
	}
	if len(raw) != 8 {
		return 0, fmt.Errorf("hoprules: %s key %d holds %d bytes, want 8", mapName, key, len(raw))
	}
	return binary.LittleEndian.Uint64(raw), nil
}
