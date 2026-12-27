// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package wal

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
)

// Segment represents a single WAL segment file.
type Segment struct {
	path       string
	file       *os.File
	writer     *bufio.Writer
	mu         sync.Mutex
	size       int64
	torn       int64
	syncWrites bool
	closed     bool
	firstSeq   uint64
	lastSeq    uint64
}

// CreateSegment creates a new segment file.
func CreateSegment(path string, syncWrites bool) (*Segment, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_TRUNC|os.O_APPEND, 0o600) // #nosec G304 -- a timestamped name under the configured WAL dir; a segment holds message payloads, so it is owner-only
	if err != nil {
		return nil, fmt.Errorf("create segment: %w", err)
	}

	return &Segment{
		path:       path,
		file:       file,
		writer:     bufio.NewWriterSize(file, 64*1024), // 64KB buffer
		syncWrites: syncWrites,
	}, nil
}

// OpenSegment opens an existing segment file.
func OpenSegment(path string, syncWrites bool) (*Segment, error) {
	// O_APPEND, here and in CreateSegment: Read and Scan move the file's
	// offset, and an entry written after one must still go to the end.
	file, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND, 0) // #nosec G304 -- a *.wal entry listed in the configured WAL dir
	if err != nil {
		return nil, fmt.Errorf("open segment: %w", err)
	}

	stat, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("stat segment: %w", err)
	}

	// A segment written before CreateSegment made them owner-only.
	if stat.Mode().Perm()&0o077 != 0 {
		if err := file.Chmod(0o600); err != nil {
			_ = file.Close()
			return nil, fmt.Errorf("narrow segment mode: %w", err)
		}
	}

	segment := &Segment{
		path:       path,
		file:       file,
		writer:     bufio.NewWriterSize(file, 64*1024),
		size:       stat.Size(),
		syncWrites: syncWrites,
	}

	// Scan to find first and last sequence
	whole, err := segment.scanSequences()
	if err == nil && whole < segment.size {
		err = segment.cutTorn(whole)
	}
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("scan sequences: %w", err)
	}

	return segment, nil
}

// cutTorn drops what follows the last whole entry, at offset whole: the entry
// a crash cut short, which no Write reported as written. The bytes are kept
// beside the segment, as <segment>.torn, in case it was damage and not a crash.
func (s *Segment) cutTorn(whole int64) error {
	dir, err := os.OpenRoot(filepath.Dir(s.path))
	if err != nil {
		return err
	}
	defer dir.Close()
	torn, err := dir.OpenFile(filepath.Base(s.path)+".torn", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(torn, io.NewSectionReader(s.file, whole, s.size-whole))
	if err == nil {
		err = torn.Sync()
	}
	if cerr := torn.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("keep the torn tail: %w", err)
	}
	if err := s.file.Truncate(whole); err != nil {
		return err
	}
	s.torn = s.size - whole
	s.size = whole
	return nil
}

// Torn is how many bytes OpenSegment cut from the end.
func (s *Segment) Torn() int64 { return s.torn }

// scanSequences scans the segment to find first and last sequence numbers.
// It returns where the last whole entry ends.
func (s *Segment) scanSequences() (whole int64, err error) {
	s.firstSeq, s.lastSeq = 0, 0
	if s.size == 0 {
		return 0, nil
	}

	// Seek to beginning
	if _, err := s.file.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}

	reader := bufio.NewReader(s.file)
	header := make([]byte, entryHeaderSize)
	first := true

	for {
		// Read header
		_, err := io.ReadFull(reader, header)
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			break
		}
		if err != nil {
			return 0, err
		}

		seq := binary.BigEndian.Uint64(header[0:8])
		length := binary.BigEndian.Uint32(header[8:12])

		// Skip data
		if _, err := reader.Discard(int(length)); err == io.EOF {
			break
		} else if err != nil {
			return 0, err
		}

		if first {
			s.firstSeq = seq
			first = false
		}
		s.lastSeq = seq
		whole += entryHeaderSize + int64(length)
	}

	return whole, nil
}

// Write writes an entry to the segment.
func (s *Segment) Write(seq uint64, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return ErrCorruptedEntry
	}

	entry := encodeEntry(seq, data)

	n, err := s.writer.Write(entry)
	if err != nil {
		return fmt.Errorf("write entry: %w", err)
	}

	atomic.AddInt64(&s.size, int64(n))

	// Update sequence tracking
	if s.firstSeq == 0 {
		s.firstSeq = seq
	}
	s.lastSeq = seq

	if s.syncWrites {
		if err := s.writer.Flush(); err != nil {
			return fmt.Errorf("flush writer: %w", err)
		}
		if err := s.file.Sync(); err != nil {
			return fmt.Errorf("sync file: %w", err)
		}
	}

	return nil
}

// Read reads an entry by sequence number.
func (s *Segment) Read(seq uint64) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return nil, ErrCorruptedEntry
	}

	// Flush any pending writes
	if err := s.writer.Flush(); err != nil {
		return nil, fmt.Errorf("flush writer: %w", err)
	}

	// Seek to beginning
	if _, err := s.file.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}

	reader := bufio.NewReader(s.file)
	header := make([]byte, entryHeaderSize)

	for {
		// Read header
		n, err := io.ReadFull(reader, header)
		if err == io.EOF || n == 0 {
			return nil, ErrSequenceNotFound
		}
		if err != nil {
			return nil, err
		}

		entrySeq := binary.BigEndian.Uint64(header[0:8])
		length := binary.BigEndian.Uint32(header[8:12])
		crc := binary.BigEndian.Uint32(header[12:16])

		if entrySeq == seq {
			// Found it - read data
			data, err := s.readBody(reader, length)
			if err != nil {
				return nil, err
			}

			// Verify CRC
			if crc32ChecksumIEEE(data) != crc {
				return nil, ErrCorruptedEntry
			}

			return data, nil
		}

		// Skip data
		if _, err := reader.Discard(int(length)); err != nil {
			return nil, err
		}
	}
}

// readBody reads an entry's body. length comes from the file, so it is held
// against the file's size before anything is allocated for it.
func (s *Segment) readBody(r io.Reader, length uint32) ([]byte, error) {
	info, err := s.file.Stat()
	if err != nil {
		return nil, err
	}
	if int64(length) > info.Size() {
		return nil, ErrCorruptedEntry
	}
	data := make([]byte, length)
	if _, err := io.ReadFull(r, data); err != nil {
		return nil, err
	}
	return data, nil
}

// Scan iterates over entries in the segment.
func (s *Segment) Scan(startSeq uint64, fn func(seq uint64, data []byte) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return ErrCorruptedEntry
	}

	// Flush any pending writes
	if err := s.writer.Flush(); err != nil {
		return fmt.Errorf("flush writer: %w", err)
	}

	// Seek to beginning
	if _, err := s.file.Seek(0, io.SeekStart); err != nil {
		return err
	}

	reader := bufio.NewReader(s.file)
	header := make([]byte, entryHeaderSize)

	for {
		// Read header
		n, err := io.ReadFull(reader, header)
		if err == io.EOF || n == 0 {
			return nil
		}
		if err != nil {
			return err
		}

		seq := binary.BigEndian.Uint64(header[0:8])
		length := binary.BigEndian.Uint32(header[8:12])
		crc := binary.BigEndian.Uint32(header[12:16])

		// Read data
		data, err := s.readBody(reader, length)
		if err != nil {
			return err
		}

		// Skip entries before startSeq
		if seq < startSeq {
			continue
		}

		// Verify CRC
		if crc32ChecksumIEEE(data) != crc {
			return ErrCorruptedEntry
		}

		if err := fn(seq, data); err != nil {
			return err
		}
	}
}

// Sync flushes and syncs the segment to disk.
func (s *Segment) Sync() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return nil
	}

	if err := s.writer.Flush(); err != nil {
		return fmt.Errorf("flush writer: %w", err)
	}

	if err := s.file.Sync(); err != nil {
		return fmt.Errorf("sync file: %w", err)
	}

	return nil
}

// Close closes the segment.
func (s *Segment) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return nil
	}

	s.closed = true

	if err := s.writer.Flush(); err != nil {
		return fmt.Errorf("flush writer: %w", err)
	}

	if err := s.file.Close(); err != nil {
		return fmt.Errorf("close file: %w", err)
	}

	return nil
}

// Path returns the segment file path.
func (s *Segment) Path() string {
	return s.path
}

// Size returns the current segment size.
func (s *Segment) Size() int64 {
	return atomic.LoadInt64(&s.size)
}

// FirstSequence returns the first sequence number in the segment.
func (s *Segment) FirstSequence() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.firstSeq
}

// LastSequence returns the last sequence number in the segment.
func (s *Segment) LastSequence() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastSeq
}

// EntryCount returns the number of entries in the segment.
func (s *Segment) EntryCount() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return 0, ErrCorruptedEntry
	}

	// Flush any pending writes
	if err := s.writer.Flush(); err != nil {
		return 0, fmt.Errorf("flush writer: %w", err)
	}

	// Seek to beginning
	if _, err := s.file.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}

	reader := bufio.NewReader(s.file)
	header := make([]byte, entryHeaderSize)
	count := 0

	for {
		n, err := io.ReadFull(reader, header)
		if err == io.EOF || n == 0 {
			break
		}
		if err != nil {
			return 0, err
		}

		length := binary.BigEndian.Uint32(header[8:12])
		count++

		// Skip data
		if _, err := reader.Discard(int(length)); err != nil {
			return 0, err
		}
	}

	return count, nil
}

// Truncate truncates the segment file.
func (s *Segment) Truncate(size int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return ErrCorruptedEntry
	}

	if err := s.writer.Flush(); err != nil {
		return fmt.Errorf("flush writer: %w", err)
	}

	if err := s.file.Truncate(size); err != nil {
		return fmt.Errorf("truncate file: %w", err)
	}

	atomic.StoreInt64(&s.size, size)

	// Re-scan sequences after truncation
	_, err := s.scanSequences()
	return err
}

// Repair attempts to repair a corrupted segment.
func (s *Segment) Repair() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return ErrCorruptedEntry
	}

	// Flush any pending writes
	if err := s.writer.Flush(); err != nil {
		return fmt.Errorf("flush writer: %w", err)
	}

	// Seek to beginning
	if _, err := s.file.Seek(0, io.SeekStart); err != nil {
		return err
	}

	reader := bufio.NewReader(s.file)
	header := make([]byte, entryHeaderSize)
	validSize := int64(0)

	for {
		n, err := io.ReadFull(reader, header)
		if err == io.EOF || n == 0 {
			break
		}
		if err != nil || n < entryHeaderSize {
			// Corruption detected - truncate here
			break
		}

		length := binary.BigEndian.Uint32(header[8:12])
		crc := binary.BigEndian.Uint32(header[12:16])

		// Read data
		data, err := s.readBody(reader, length)
		if err != nil {
			break
		}

		// Verify CRC
		if crc32ChecksumIEEE(data) != crc {
			break
		}

		// Entry is valid
		validSize += int64(entryHeaderSize + len(data))
	}

	// Truncate to valid size
	if validSize < s.size {
		if err := s.file.Truncate(validSize); err != nil {
			return fmt.Errorf("truncate file: %w", err)
		}
		atomic.StoreInt64(&s.size, validSize)
	}

	// Re-scan sequences
	_, err := s.scanSequences()
	return err
}

// crc32ChecksumIEEE calculates CRC32 checksum.
func crc32ChecksumIEEE(data []byte) uint32 {
	return crc32.ChecksumIEEE(data)
}

// ReadAll reads all entries from the segment.
func (s *Segment) ReadAll() ([]Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return nil, ErrCorruptedEntry
	}

	// Flush any pending writes
	if err := s.writer.Flush(); err != nil {
		return nil, fmt.Errorf("flush writer: %w", err)
	}

	// Seek to beginning
	if _, err := s.file.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}

	reader := bufio.NewReader(s.file)
	header := make([]byte, entryHeaderSize)
	var entries []Entry

	for {
		n, err := io.ReadFull(reader, header)
		if err == io.EOF || n == 0 {
			break
		}
		if err != nil {
			return nil, err
		}

		seq := binary.BigEndian.Uint64(header[0:8])
		length := binary.BigEndian.Uint32(header[8:12])
		crc := binary.BigEndian.Uint32(header[12:16])

		// Read data
		data, err := s.readBody(reader, length)
		if err != nil {
			return nil, err
		}

		// Verify CRC
		if crc32ChecksumIEEE(data) != crc {
			return nil, ErrCorruptedEntry
		}

		entries = append(entries, Entry{
			Sequence: seq,
			Data:     data,
		})
	}

	return entries, nil
}

// IsEmpty returns true if the segment has no entries.
func (s *Segment) IsEmpty() bool {
	return atomic.LoadInt64(&s.size) == 0
}

// IsFull returns true if the segment has reached the maximum size.
func (s *Segment) IsFull(maxSize int64) bool {
	return atomic.LoadInt64(&s.size) >= maxSize
}
