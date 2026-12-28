// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// LICH-010 (real target, corrected): pkg/storage/wal
//
// lich_010_wal_integrity_test.go names "pkg/storage/wal — entry encoding,
// decoding, CRC verification" and imports nothing, fuzzing a WAL written
// inside the test file.
//
// The first repoint of LICH-010 (services/wotan/internal/store) was aimed at
// the wrong thing: that is the WAL *store*, a JSON message codec layered on
// top. pkg/storage/wal — the actual segmented write-ahead log the harness
// named — does exist, is reachable from here (it is under pkg/), and was
// still unfuzzed. Both are worth covering; this is the one the inventory
// always meant.
//
// On-disk record format, from encodeEntry:
//
//	[seq:8][length:4][crc32:4][data:length]     big-endian
//
// A WAL exists to be read back after a crash, so the bytes it parses are
// bytes that have survived something bad. Corruption is the expected input,
// not the adversarial edge case.
//
// Invariants:
//   - Opening and scanning an arbitrary file never panics
//   - A corrupt record is reported, not returned as data
//   - A record whose CRC does not match its data is never returned
//   - Parsing a corrupt header does not allocate proportionally to an
//     attacker-controlled length field
package harnesses

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"os"
	"path/filepath"
	"testing"

	"unheaded/pkg/storage/wal"
)

// walRecord is one record as the log writes it.
func walRecord(seq uint64, data []byte) []byte {
	b := binary.BigEndian.AppendUint64(nil, seq)
	b = binary.BigEndian.AppendUint32(b, uint32(len(data)))
	b = binary.BigEndian.AppendUint32(b, crc32.ChecksumIEEE(data))
	return append(b, data...)
}

// writeSegmentFile drops raw bytes where a WAL expects a segment.
func writeSegmentFile(t *testing.T, data []byte) string {
	t.Helper()
	dir := t.TempDir()
	// Segment naming is an implementation detail; a real WAL is created
	// first so the directory has whatever shape New() expects, then the
	// segment is overwritten with the fuzzer's bytes.
	w, err := wal.New(walConfig(dir))
	if err != nil {
		t.Fatalf("wal.New: %v", err)
	}
	if _, err := w.Write(context.Background(), []byte("seed")); err != nil {
		t.Fatalf("seed write: %v", err)
	}
	_ = w.Close()

	matches, _ := filepath.Glob(filepath.Join(dir, "*"))
	if len(matches) == 0 {
		t.Fatal("no segment file created")
	}
	if err := os.WriteFile(matches[0], data, 0o600); err != nil {
		t.Fatalf("overwrite segment: %v", err)
	}
	return dir
}

func walConfig(dir string) wal.Config {
	cfg := wal.DefaultConfig()
	cfg.Path = dir
	return cfg
}

// FuzzRealStorageWALScanCorrupt replaces a segment with arbitrary bytes and
// scans it, which is exactly what recovery does after a crash.
func FuzzRealStorageWALScanCorrupt(f *testing.F) {
	// A well-formed single entry.
	good := make([]byte, 16+4)
	binary.BigEndian.PutUint64(good[0:8], 1)
	binary.BigEndian.PutUint32(good[8:12], 4)
	binary.BigEndian.PutUint32(good[12:16], 0)
	copy(good[16:], "data")
	f.Add(good) // its checksum is wrong
	f.Add(walRecord(1, []byte("data")))
	f.Add(append(walRecord(1, []byte("data")), good...))

	f.Add([]byte{})
	f.Add([]byte{0, 0, 0, 0, 0, 0, 0, 1})                                     // truncated header
	f.Add(make([]byte, 16))                                                   // header, no data
	f.Add([]byte{0, 0, 0, 0, 0, 0, 0, 1, 0xff, 0xff, 0xff, 0xff, 0, 0, 0, 0}) // huge length

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<16 {
			data = data[:1<<16]
		}
		dir := writeSegmentFile(t, data)

		w, err := wal.New(walConfig(dir))
		if err != nil {
			return // refusing to open a corrupt WAL is a valid outcome
		}
		defer func() { _ = w.Close() }()

		// Scanning must not panic and must not hand back a record whose
		// bytes failed their own checksum.
		n := 0
		scanErr := w.Scan(context.Background(), 0, func(seq uint64, got []byte) error {
			n++
			if !bytes.Contains(data, walRecord(seq, got)) {
				t.Errorf("scan gave record %d (%x), which is not in the file with a right checksum", seq, got)
			}
			return nil
		})
		if whole := walRecord(1, []byte("data")); bytes.Equal(data, whole) && (n != 1 || scanErr != nil) {
			t.Errorf("a sound log gave %d records, %v", n, scanErr)
		}
	})
}

// The record length field is not validated where it is used, but it is
// bounded where the segment is opened — and that is what keeps it safe.
//
// Segment.Read takes an entry's length straight from the record header, which
// looks like an unbounded allocation driven by a value on disk. Nothing past
// the last whole entry is reachable: OpenSegment walks every record first and
// cuts what runs past EOF, keeping the bytes beside the segment as .torn.
//
// Predicted as a bug from reading Read() in isolation, then falsified by
// testing it. Pinned here because the protection lives in a different function
// from the risk.
func TestOpenSegment_CutsLengthPastEOF(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "000001.wal")

	// [seq=1][length=0xFFFFFFFF][crc=0] with no data behind it.
	corrupt := make([]byte, 16)
	binary.BigEndian.PutUint64(corrupt[0:8], 1)
	binary.BigEndian.PutUint32(corrupt[8:12], 0xFFFFFFFF)
	binary.BigEndian.PutUint32(corrupt[12:16], 0)
	if err := os.WriteFile(path, corrupt, 0o600); err != nil {
		t.Fatalf("write segment: %v", err)
	}

	seg, err := wal.OpenSegment(path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = seg.Close() }()
	if seg.Torn() != int64(len(corrupt)) || seg.LastSequence() != 0 {
		t.Fatalf("cut %d bytes, last sequence %d: the entry is still in the segment", seg.Torn(), seg.LastSequence())
	}
	if _, err := seg.Read(1); !errors.Is(err, wal.ErrSequenceNotFound) {
		t.Fatalf("Read of the cut entry: %v", err)
	}
	if kept, err := os.ReadFile(path + ".torn"); err != nil || !bytes.Equal(kept, corrupt) {
		t.Fatalf("the cut bytes are not kept: %x, %v", kept, err)
	}
}
