// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package wal

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"testing"
)

func openWAL(t *testing.T, dir string, segment int64) *WAL {
	t.Helper()
	w, err := New(Config{Path: dir, SegmentSize: segment, SyncWrites: true, MaxSegments: 100})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	return w
}

func put(t *testing.T, w *WAL, from, to int) {
	t.Helper()
	for i := from; i <= to; i++ {
		seq, err := w.Write(t.Context(), payload(i))
		if err != nil || seq != uint64(i) {
			t.Fatalf("write %d: seq %d, %v", i, seq, err)
		}
	}
}

func payload(i int) []byte { return bytes.Repeat([]byte{byte(i)}, 3000) }

// holds checks that w scans and reads entries 1 to n, whole and in order.
func holds(t *testing.T, w *WAL, n int) {
	t.Helper()
	next := 1
	err := w.Scan(t.Context(), 0, func(seq uint64, data []byte) error {
		if seq != uint64(next) || !bytes.Equal(data, payload(next)) {
			return fmt.Errorf("entry %d where %d belongs", seq, next)
		}
		next++
		return nil
	})
	if err != nil || next != n+1 {
		t.Fatalf("scan: %d of %d entries, %v", next-1, n, err)
	}
	for i := 1; i <= n; i++ {
		if data, err := w.Read(t.Context(), uint64(i)); err != nil || !bytes.Equal(data, payload(i)) {
			t.Fatalf("read %d: %d bytes, %v", i, len(data), err)
		}
	}
}

func segmentFiles(t *testing.T, dir string) []string {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(dir, "*.wal"))
	if err != nil || len(names) == 0 {
		t.Fatalf("segments %v, %v", names, err)
	}
	sort.Strings(names)
	return names
}

// Reading an old entry left the file's offset in the middle, and the next
// entry was written over what stood there.
func TestWrite_AfterAReadGoesToTheEnd(t *testing.T) {
	dir := t.TempDir()
	w := openWAL(t, dir, 1<<20)
	put(t, w, 1, 10)
	if _, err := w.Read(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	put(t, w, 11, 11)
	holds(t, w, 11)
	_ = w.Close()
	// The same on a segment opened again.
	w = openWAL(t, dir, 1<<20)
	if _, err := w.Read(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	put(t, w, 12, 12)
	holds(t, w, 12)
}

// A segment that is full is still read.
func TestRead_AfterRotation(t *testing.T) {
	w := openWAL(t, t.TempDir(), 5000)
	put(t, w, 1, 9)
	if w.Segments() < 3 {
		t.Fatalf("%d segments, want a rotation", w.Segments())
	}
	holds(t, w, 9)
}

// A crash in the middle of an entry costs that entry, not its segment.
func TestNew_TornLastEntry(t *testing.T) {
	for name, cut := range map[string]int64{"in the body": 100, "in the header": 3000 + entryHeaderSize - 5} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			w := openWAL(t, dir, 1<<20)
			put(t, w, 1, 5)
			_ = w.Close()
			seg := segmentFiles(t, dir)[0]
			fi, err := os.Stat(seg)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(seg, fi.Size()-cut); err != nil {
				t.Fatal(err)
			}
			w = openWAL(t, dir, 1<<20)
			holds(t, w, 4)
			put(t, w, 5, 6)
			holds(t, w, 6)
			if torn, err := os.Stat(seg + ".torn"); err != nil || torn.Size() != 3000+entryHeaderSize-cut || torn.Mode().Perm() != 0o600 {
				t.Errorf("torn tail kept: %v, %v", torn, err)
			}
		})
	}
}

// held lists the sequence numbers a scan gives.
func held(t *testing.T, w *WAL) []uint64 {
	t.Helper()
	var got []uint64
	if err := w.Scan(t.Context(), 0, func(seq uint64, _ []byte) error { got = append(got, seq); return nil }); err != nil {
		t.Fatal(err)
	}
	return got
}

// Truncate takes the segments whose every entry is older, with their files,
// and no entry from beforeSeq on.
func TestTruncate_KeepsFromTheSequenceOn(t *testing.T) {
	dir := t.TempDir()
	w := openWAL(t, dir, 5000) // two entries to a segment
	put(t, w, 1, 9)
	if err := w.Truncate(t.Context(), 4); err != nil {
		t.Fatal(err)
	}
	if got := held(t, w); !slices.Equal(got, []uint64{3, 4, 5, 6, 7, 8, 9}) {
		t.Errorf("after Truncate(4): %v", got)
	}
	if n := len(segmentFiles(t, dir)); n != 4 || w.Segments() != 4 {
		t.Errorf("%d files, %d segments, want 4", n, w.Segments())
	}
	if err := w.Truncate(t.Context(), 100); err != nil { // the current one stays
		t.Fatal(err)
	}
	put(t, w, 10, 10)
	if got := held(t, w); !slices.Equal(got, []uint64{9, 10}) {
		t.Errorf("after Truncate(100): %v", got)
	}
}

func TestCheckpoint_KeepsMaxSegments(t *testing.T) {
	for limit, first := range map[int]uint64{0: 1, 2: 7, 5: 1} {
		w, err := New(Config{Path: t.TempDir(), SegmentSize: 5000, MaxSegments: limit})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = w.Close() })
		put(t, w, 1, 9)
		if err := w.Checkpoint(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := held(t, w); got[0] != first || got[len(got)-1] != 9 || len(got) != int(10-first) {
			t.Errorf("limit %d: %v, want %d to 9", limit, got, first)
		}
	}
}

// With SyncWrites an entry is in the file when Write returns; without it, once
// Sync or Close does.
func TestWrite_ReachesTheFile(t *testing.T) {
	size := func(dir string) int64 {
		fi, err := os.Stat(segmentFiles(t, dir)[0])
		if err != nil {
			t.Fatal(err)
		}
		return fi.Size()
	}
	const entry = 3000 + entryHeaderSize
	dir := t.TempDir()
	put(t, openWAL(t, dir, 1<<20), 1, 1)
	if got := size(dir); got != entry {
		t.Errorf("SyncWrites: %d bytes in the file, want %d", got, entry)
	}
	dir = t.TempDir()
	w, err := New(Config{Path: dir, SegmentSize: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	put(t, w, 1, 1)
	if err := w.Sync(); err != nil || size(dir) != entry {
		t.Errorf("Sync: %v, %d bytes in the file, want %d", err, size(dir), entry)
	}
	put(t, w, 2, 2)
	if err := w.Close(); err != nil || size(dir) != 2*entry {
		t.Errorf("Close: %v, %d bytes in the file, want %d", err, size(dir), 2*entry)
	}
}

// A changed byte is an error, never data.
func TestRead_ChangedByteIsCorruption(t *testing.T) {
	dir := t.TempDir()
	w := openWAL(t, dir, 1<<20)
	put(t, w, 1, 3)
	_ = w.Close()
	f, err := os.OpenFile(segmentFiles(t, dir)[0], os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte{0xff}, 3000+2*entryHeaderSize+50); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	w = openWAL(t, dir, 1<<20)
	if data, err := w.Read(t.Context(), 2); !errors.Is(err, ErrCorruptedEntry) {
		t.Errorf("Read: %d bytes, %v", len(data), err)
	}
	if data, err := w.Read(t.Context(), 3); err != nil || !bytes.Equal(data, payload(3)) {
		t.Errorf("the entry after it: %d bytes, %v", len(data), err)
	}
	last := uint64(0)
	err = w.Scan(t.Context(), 0, func(seq uint64, _ []byte) error { last = seq; return nil })
	if !errors.Is(err, ErrCorruptedEntry) || last != 1 {
		t.Errorf("Scan reached %d, %v", last, err)
	}
	if entries, err := w.segments[0].ReadAll(); !errors.Is(err, ErrCorruptedEntry) {
		t.Errorf("ReadAll: %d entries, %v", len(entries), err)
	}
}

// An empty newest segment does not start the numbering again.
func TestNew_EmptyNewestSegmentKeepsTheSequence(t *testing.T) {
	dir := t.TempDir()
	w := openWAL(t, dir, 1<<20)
	put(t, w, 1, 3)
	_ = w.Close()
	if err := os.WriteFile(filepath.Join(dir, "9999999999999999999.wal"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	w = openWAL(t, dir, 1<<20)
	put(t, w, 4, 4)
	holds(t, w, 4)
}

// A segment that cannot be opened is an error, not a gap.
func TestNew_UnopenableSegmentIsAnError(t *testing.T) {
	dir := t.TempDir()
	w := openWAL(t, dir, 1<<20)
	put(t, w, 1, 1)
	_ = w.Close()
	if err := os.Mkdir(filepath.Join(dir, "0000000000000000001.wal"), 0o700); err != nil {
		t.Fatal(err)
	}
	if w, err := New(Config{Path: dir, SegmentSize: 1 << 20}); err == nil {
		_ = w.Close()
		t.Fatal("opened without one of its segments")
	}
}
