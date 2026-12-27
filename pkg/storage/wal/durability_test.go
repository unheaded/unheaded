// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package wal

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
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
