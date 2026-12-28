// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package osvfeed keeps a local copy of OSV's advisories for the ecosystems
// the Kingdom uses. OSV publishes every record of an ecosystem as one zip,
// <base>/<ecosystem>/all.zip; a pull fetches it (conditional GET: an
// unchanged dump costs one 304), checks the transfer against the CRC32C the
// bucket states, validates every record with pkg/threatfeed/osv, and swaps
// the new set in whole. Nothing about the Kingdom's own dependencies leaves
// the host: the dump is the same for everyone (Stevie 2026-12-07, ask 31).
//
// Layout under the state directory, per ecosystem:
//
//	<eco>/records-<UTC stamp>-<n>/<ID>.json   one validated record per file (0640)
//	<eco>/current -> records-<stamp>-<n>       what readers use (osv.LoadDir)
//	<eco>/state.json                       validators and counts
//
// The previous records directory is kept for one pull, so a reader that
// opened it mid-swap finishes; older ones are removed.
package osvfeed

import (
	"archive/zip"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"unheaded/pkg/threatfeed/osv"
)

// DefaultBaseURL is OSV's public bucket.
const DefaultBaseURL = "https://osv-vulnerabilities.storage.googleapis.com"

// DefaultEcosystems are the Kingdom's: go.mod, the Cargo.lock files and the
// pinned Python requirements.
var DefaultEcosystems = []string{osv.EcoGo, osv.EcoCrates, osv.EcoPyPI}

// Limits. A dump past MaxZipBytes, or one that unpacks past MaxTotalBytes,
// is refused whole (2026-12-07: Go 13 MB, crates.io 4 MB, PyPI 38 MB).
const (
	DefaultMaxZipBytes   = 256 << 20
	DefaultMaxTotalBytes = 4 << 30
	DefaultMaxRecords    = 400000
)

// DefaultMaxShrinkPercent is how much smaller than the copy held a dump may
// be. OSV keeps withdrawn records in its dumps, so a real one hardly shrinks.
const DefaultMaxShrinkPercent = 20

// ErrRefused wraps every reason a dump is not taken; the copy in place stays.
var ErrRefused = errors.New("osv dump refused")

// ErrShrunk is the ErrRefused of a dump with far fewer records than are held.
var ErrShrunk = fmt.Errorf("%w: far fewer records than are held", ErrRefused)

var (
	ecoPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,31}$`)
	namePattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,80}\.json$`)
)

// Options tune a pull; the zero value is the defaults.
type Options struct {
	BaseURL       string
	Client        *http.Client
	UserAgent     string
	MaxZipBytes   int64
	MaxTotalBytes uint64
	MaxRecords    int
	// MaxRejected is how many records may fail validation before the whole
	// dump is refused; 0 means one in a hundred.
	MaxRejected int
	// MaxShrinkPercent is how many percent fewer records than the copy held a
	// dump may have; 0 means DefaultMaxShrinkPercent, 100 takes any.
	MaxShrinkPercent int
	Now              func() time.Time
}

// State is <eco>/state.json.
type State struct {
	Ecosystem    string    `json:"ecosystem"`
	ETag         string    `json:"etag,omitempty"`
	LastModified string    `json:"last_modified,omitempty"`
	CRC32C       string    `json:"crc32c,omitempty"`
	FetchedAt    time.Time `json:"fetched_at"`
	CheckedAt    time.Time `json:"checked_at"`
	Records      int       `json:"records"`
	Rejected     int       `json:"rejected"`
	Current      string    `json:"current"`
}

// Result is one ecosystem's pull.
type Result struct {
	State   State
	Changed bool // a new dump was taken
}

// Pull brings dir/<eco> up to date with OSV's dump for eco.
func Pull(ctx context.Context, dir, eco string, o Options) (Result, error) {
	if !ecoPattern.MatchString(eco) {
		return Result{}, fmt.Errorf("ecosystem %q: not a name OSV uses", eco)
	}
	o = o.withDefaults()
	ecoDir := filepath.Join(dir, eco)
	if err := os.MkdirAll(ecoDir, 0o750); err != nil {
		return Result{}, err
	}
	prev, err := ReadState(dir, eco)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Result{}, err
	}
	now := o.Now().UTC()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(o.BaseURL, "/")+"/"+eco+"/all.zip", nil)
	if err != nil {
		return Result{}, err
	}
	req.Header.Set("User-Agent", o.UserAgent)
	// Validators only when the copy they describe is still there.
	have := prev.Current != "" && exists(filepath.Join(ecoDir, "current"))
	if have {
		if prev.ETag != "" {
			req.Header.Set("If-None-Match", prev.ETag)
		}
		if prev.LastModified != "" {
			req.Header.Set("If-Modified-Since", prev.LastModified)
		}
	}
	resp, err := o.Client.Do(req)
	if err != nil {
		return Result{}, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNotModified:
		if !have {
			return Result{}, fmt.Errorf("%s: HTTP 304 with no records in place", eco)
		}
		prev.Ecosystem, prev.CheckedAt = eco, now
		return Result{State: prev}, writeState(ecoDir, prev)
	case http.StatusOK:
	default:
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return Result{}, fmt.Errorf("%s: HTTP %d", eco, resp.StatusCode)
	}
	if resp.ContentLength > o.MaxZipBytes {
		return Result{}, fmt.Errorf("%w: %s is %d bytes, over %d", ErrRefused, eco, resp.ContentLength, o.MaxZipBytes)
	}
	want, err := statedCRC32C(resp.Header)
	if err != nil {
		return Result{}, fmt.Errorf("%w: %s: %v", ErrRefused, eco, err)
	}

	zipPath, sum, err := download(ecoDir, resp.Body, o.MaxZipBytes)
	if err != nil {
		return Result{}, fmt.Errorf("%s: %w", eco, err)
	}
	defer func() { _ = os.Remove(zipPath) }()
	if sum != want {
		return Result{}, fmt.Errorf("%w: %s: CRC32C %s, the bucket states %s", ErrRefused, eco, sum, want)
	}

	// A directory of its own for every pull, even two in one second: the
	// clean-up after a refusal removes only what this pull made.
	out, err := newRecordsDir(ecoDir, now)
	if err != nil {
		return Result{}, err
	}
	name := filepath.Base(out)
	records, rejected, err := unpack(zipPath, out, o)
	if err != nil {
		_ = os.RemoveAll(out)
		return Result{}, fmt.Errorf("%s: %w", eco, err)
	}
	if have && shrunk(records, prev.Records, o.MaxShrinkPercent) {
		_ = os.RemoveAll(out)
		return Result{}, fmt.Errorf("%s: %w: %d, held %d, at most %d%% fewer are taken", eco, ErrShrunk, records, prev.Records, o.MaxShrinkPercent)
	}
	if err := swap(ecoDir, name); err != nil {
		_ = os.RemoveAll(out)
		return Result{}, fmt.Errorf("%s: %w", eco, err)
	}
	st := State{
		Ecosystem: eco, ETag: resp.Header.Get("ETag"), LastModified: resp.Header.Get("Last-Modified"),
		CRC32C: sum, FetchedAt: now, CheckedAt: now, Records: records, Rejected: rejected, Current: name,
	}
	if err := writeState(ecoDir, st); err != nil {
		return Result{}, err
	}
	prune(ecoDir, name, prev.Current)
	return Result{State: st, Changed: true}, nil
}

// shrunk reports whether got is more than percent below held.
func shrunk(got, held, percent int) bool {
	return int64(got)*100 < int64(held)*int64(100-percent)
}

// newRecordsDir makes records-<stamp>-<random> in ecoDir, 0750 so the
// group's readers can open it (os.MkdirTemp would make it 0700).
func newRecordsDir(ecoDir string, now time.Time) (string, error) {
	for range 10 {
		var r [4]byte
		if _, err := rand.Read(r[:]); err != nil {
			return "", err
		}
		out := filepath.Join(ecoDir, fmt.Sprintf("records-%s-%08x", now.Format("20060102T150405Z"), binary.BigEndian.Uint32(r[:])))
		err := os.Mkdir(out, 0o750)
		if err == nil {
			return out, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	return "", errors.New("no free records directory name")
}

// Current is the directory of eco's records for osv.LoadDir.
func Current(dir, eco string) string { return filepath.Join(dir, eco, "current") }

// ReadState returns eco's state; a missing file is os.ErrNotExist.
func ReadState(dir, eco string) (State, error) {
	var st State
	if !ecoPattern.MatchString(eco) {
		return st, fmt.Errorf("ecosystem %q: not a name OSV uses", eco)
	}
	b, err := fs.ReadFile(os.DirFS(filepath.Join(dir, eco)), "state.json")
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return State{}, fmt.Errorf("%s state: %w", eco, err)
	}
	return st, nil
}

func (o Options) withDefaults() Options {
	if o.BaseURL == "" {
		o.BaseURL = DefaultBaseURL
	}
	if o.Client == nil {
		o.Client = http.DefaultClient
	}
	if o.UserAgent == "" {
		o.UserAgent = "unheaded-osv-poller/1 (+https://github.com/unheaded/unheaded)"
	}
	if o.MaxZipBytes <= 0 {
		o.MaxZipBytes = DefaultMaxZipBytes
	}
	if o.MaxTotalBytes == 0 {
		o.MaxTotalBytes = DefaultMaxTotalBytes
	}
	if o.MaxRecords <= 0 {
		o.MaxRecords = DefaultMaxRecords
	}
	if o.MaxShrinkPercent <= 0 {
		o.MaxShrinkPercent = DefaultMaxShrinkPercent
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o
}

// statedCRC32C is the crc32c= value of the bucket's x-goog-hash headers,
// in hex. A dump without one is refused: the transfer could not be checked.
// It is a check of the transfer, not of who made the dump: OSV signs
// nothing, and TLS to the bucket is the trust.
func statedCRC32C(h http.Header) (string, error) {
	for _, v := range h.Values("X-Goog-Hash") {
		for _, part := range strings.Split(v, ",") {
			b64, ok := strings.CutPrefix(strings.TrimSpace(part), "crc32c=")
			if !ok {
				continue
			}
			raw, err := base64.StdEncoding.DecodeString(b64)
			if err != nil || len(raw) != 4 {
				return "", fmt.Errorf("x-goog-hash crc32c %q is not a CRC32C", b64)
			}
			return fmt.Sprintf("%08x", binary.BigEndian.Uint32(raw)), nil
		}
	}
	return "", errors.New("no x-goog-hash crc32c to check the transfer against")
}

// download writes body to a temporary file in dir, at most max bytes.
func download(dir string, body io.Reader, max int64) (string, string, error) {
	f, err := os.CreateTemp(dir, ".all.zip.")
	if err != nil {
		return "", "", err
	}
	h := crc32.New(crc32.MakeTable(crc32.Castagnoli))
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(body, max+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > max {
		err = fmt.Errorf("%w: body over %d bytes", ErrRefused, max)
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return "", "", err
	}
	return f.Name(), fmt.Sprintf("%08x", h.Sum32()), nil
}

// unpack validates every record of the zip and writes the good ones to out.
func unpack(zipPath, out string, o Options) (records, rejected int, err error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return 0, 0, fmt.Errorf("%w: %v", ErrRefused, err)
	}
	defer zr.Close()
	if len(zr.File) > o.MaxRecords {
		return 0, 0, fmt.Errorf("%w: %d files, over %d", ErrRefused, len(zr.File), o.MaxRecords)
	}
	maxRejected := o.MaxRejected
	if maxRejected <= 0 {
		maxRejected = len(zr.File)/100 + 1
	}
	root, err := os.OpenRoot(out)
	if err != nil {
		return 0, 0, err
	}
	defer root.Close()
	var total uint64
	for _, zf := range zr.File {
		if zf.FileInfo().IsDir() {
			continue
		}
		data, ok, err := readRecord(zf, &total, o.MaxTotalBytes)
		if err != nil {
			return 0, 0, err
		}
		var v *osv.Vuln
		if ok {
			v, err = osv.Parse(data)
			ok = err == nil
		}
		if ok {
			ok, err = writeRecord(root, v.ID, data)
			if err != nil {
				return 0, 0, err
			}
		}
		if !ok {
			rejected++
			if rejected > maxRejected {
				return 0, 0, fmt.Errorf("%w: over %d records fail validation", ErrRefused, maxRejected)
			}
			continue
		}
		records++
	}
	if records == 0 {
		return 0, 0, fmt.Errorf("%w: no valid record", ErrRefused)
	}
	return records, rejected, nil
}

// readRecord reads one zip member. ok is false for a member that is not a
// record (a bad name, too large); err is for the dump as a whole.
func readRecord(zf *zip.File, total *uint64, maxTotal uint64) ([]byte, bool, error) {
	if !namePattern.MatchString(zf.Name) || zf.UncompressedSize64 > osv.MaxRecordBytes {
		return nil, false, nil
	}
	*total += zf.UncompressedSize64
	if *total > maxTotal {
		return nil, false, fmt.Errorf("%w: unpacks past %d bytes", ErrRefused, maxTotal)
	}
	rc, err := zf.Open()
	if err != nil {
		return nil, false, nil
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, osv.MaxRecordBytes+1))
	if err != nil || len(data) > osv.MaxRecordBytes {
		return nil, false, nil
	}
	return data, true, nil
}

// writeRecord stores a record under its own ID inside root; a second record
// with an ID already written is rejected, not merged. os.Root refuses any
// name that would leave the directory.
func writeRecord(root *os.Root, id string, data []byte) (bool, error) {
	f, err := root.OpenFile(id+".json", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if errors.Is(err, os.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return false, err
	}
	return true, f.Close()
}

// swap points current at name in one rename.
func swap(ecoDir, name string) error {
	tmp := filepath.Join(ecoDir, ".current.new")
	_ = os.Remove(tmp)
	if err := os.Symlink(name, tmp); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(ecoDir, "current"))
}

// prune removes records directories other than the new one and the one it
// replaced.
func prune(ecoDir, keep, prev string) {
	entries, err := os.ReadDir(ecoDir)
	if err != nil {
		return
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), "records-") && e.Name() != keep && e.Name() != prev {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for _, n := range names {
		_ = os.RemoveAll(filepath.Join(ecoDir, n))
	}
}

func writeState(ecoDir string, st State) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(ecoDir, ".state.json.")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o640); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(ecoDir, "state.json"))
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
