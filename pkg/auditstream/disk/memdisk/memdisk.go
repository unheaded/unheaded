// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package memdisk is a disk in memory for tests: it can lose its power before
// any step, and it can be full.
package memdisk

import (
	"errors"
	"io"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"
	"syscall"

	"unheaded/pkg/auditstream/disk"
)

// ErrPower is every call's answer once the power is gone.
var ErrPower = errors.New("no power")

type node struct {
	names, durable map[string]*node // of a directory
	data, synced   []byte           // of a file
	sealed         bool
	// lost is where bytes begin that a failed sync let go: the file shows them,
	// the disk has none, and no later sync writes them. 0 is none, else one more.
	lost int
}

func newDir() *node { return &node{names: map[string]*node{}, durable: map[string]*node{}} }

// Disk is a disk.FS in memory.
type Disk struct {
	mu    sync.Mutex
	root  *node
	steps int
	limit int    // no step after this many; -1 for no limit
	fail  int    // syncs of files that fail from now on
	size  uint64 // bytes it can hold; 0 for no limit
}

// New is an empty disk.
func New() *Disk { return &Disk{root: newDir(), limit: -1} }

// PowerAfter lets n more changes happen, then none.
func (d *Disk) PowerAfter(n int) { d.mu.Lock(); d.limit = d.steps + n; d.mu.Unlock() }

// FailSync makes the next n syncs of a file fail.
func (d *Disk) FailSync(n int) { d.mu.Lock(); d.fail = n; d.mu.Unlock() }

// Steps is how many changes there were.
func (d *Disk) Steps() int { d.mu.Lock(); defer d.mu.Unlock(); return d.steps }

// SetSize makes the disk hold n bytes; 0 for no limit.
func (d *Disk) SetSize(n uint64) { d.mu.Lock(); d.size = n; d.mu.Unlock() }

// Loss is what a power loss leaves of what was never synced.
type Loss struct {
	Names bool // the new names are there
	Data  Kept
}

// Kept is what is left of bytes that were not synced.
type Kept int

// The ways to lose them.
const (
	KeptNone Kept = iota
	KeptHalf
	KeptAll
	KeptZeros // the length is there, the bytes are not
)

// Losses is every combination.
func Losses() []Loss {
	var l []Loss
	for _, names := range []bool{false, true} {
		for k := KeptNone; k <= KeptZeros; k++ {
			l = append(l, Loss{names, k})
		}
	}
	return l
}

// After is the disk as it is found when the power is back.
func (d *Disk) After(l Loss) *Disk {
	d.mu.Lock()
	defer d.mu.Unlock()
	return &Disk{root: d.root.after(l), limit: -1, size: d.size}
}

// Copy is the disk as it stands: a backup.
func (d *Disk) Copy() *Disk { return d.After(Loss{Names: true, Data: KeptAll}) }

func (n *node) after(l Loss) *node {
	if n.names == nil {
		same := same(n.data, n.synced)
		data := n.onDisk()
		switch l.Data {
		case KeptNone:
			data = slices.Clone(n.synced)
		case KeptHalf:
			data = data[:same+(len(data)-same)/2]
		case KeptZeros:
			clear(data[same:])
		}
		return &node{data: data, synced: slices.Clone(data), sealed: n.sealed}
	}
	names := n.durable
	if l.Names {
		names = n.names
	}
	c := newDir()
	for k, v := range names {
		c.names[k] = v.after(l)
	}
	c.durable = maps.Clone(c.names)
	return c
}

func same(a, b []byte) (n int) {
	for n < len(a) && n < len(b) && a[n] == b[n] {
		n++
	}
	return n
}

// onDisk is what a sync would leave of the file.
func (n *node) onDisk() []byte {
	b := slices.Clone(n.data)
	if n.lost > 0 {
		clear(b[min(n.lost-1, len(b)):])
	}
	return b
}

// Rewrite implements disk.FS.
func (d *Disk) Rewrite(name string, _ int64) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := d.find(name)
	if n == nil {
		return fs.ErrNotExist
	}
	if n.sealed {
		return fs.ErrPermission
	}
	if err := d.step(); err != nil {
		return err
	}
	if d.fail > 0 {
		d.fail--
		return syscall.EIO
	}
	n.lost, n.synced = 0, slices.Clone(n.data)
	return nil
}

func (d *Disk) step() error {
	if d.limit >= 0 && d.steps >= d.limit {
		return ErrPower
	}
	d.steps++
	return nil
}

func (d *Disk) find(name string) *node {
	n := d.root
	for p := range strings.SplitSeq(path.Clean(name), "/") {
		if p == "." {
			continue
		}
		if n == nil || n.names == nil {
			return nil
		}
		n = n.names[p]
	}
	return n
}

func (d *Disk) used(n *node) uint64 {
	sum := uint64(len(n.data))
	for _, c := range n.names {
		sum += d.used(c)
	}
	return sum
}

// Append implements disk.FS.
func (d *Disk) Append(name string) (disk.File, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if n := d.find(name); n != nil {
		if n.sealed {
			return nil, fs.ErrPermission
		}
		return &file{d, n, true}, nil
	}
	if err := d.step(); err != nil {
		return nil, err
	}
	dir := d.find(path.Dir(name))
	if dir == nil {
		return nil, fs.ErrNotExist
	}
	n := &node{}
	dir.names[path.Base(name)] = n
	return &file{d, n, true}, nil
}

// Open implements disk.FS.
func (d *Disk) Open(name string) (disk.File, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if n := d.find(name); n != nil && n.names == nil {
		return &file{d, n, false}, nil
	}
	return nil, fs.ErrNotExist
}

// List implements disk.FS.
func (d *Disk) List(dir string) ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if n := d.find(dir); n != nil {
		return slices.Sorted(maps.Keys(n.names)), nil
	}
	return nil, nil
}

// MkdirAll implements disk.FS.
func (d *Disk) MkdirAll(dir string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := d.root
	for p := range strings.SplitSeq(path.Clean(dir), "/") {
		if p == "." {
			continue
		}
		if n.names[p] == nil {
			if err := d.step(); err != nil {
				return err
			}
			n.names[p] = newDir()
		}
		n.durable[p] = n.names[p]
		n = n.names[p]
	}
	return nil
}

// Rename implements disk.FS.
func (d *Disk) Rename(from, to string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := d.find(from)
	if n == nil {
		return fs.ErrNotExist
	}
	if err := d.step(); err != nil {
		return err
	}
	delete(d.find(path.Dir(from)).names, path.Base(from))
	d.find(path.Dir(to)).names[path.Base(to)] = n
	return nil
}

// Remove implements disk.FS.
func (d *Disk) Remove(name string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.find(name) == nil {
		return fs.ErrNotExist
	}
	if err := d.step(); err != nil {
		return err
	}
	delete(d.find(path.Dir(name)).names, path.Base(name))
	return nil
}

// RemoveAll implements disk.FS.
func (d *Disk) RemoveAll(name string) error {
	err := d.Remove(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// SyncDir implements disk.FS.
func (d *Disk) SyncDir(dir string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.step(); err != nil {
		return err
	}
	n := d.find(dir)
	if n == nil {
		return fs.ErrNotExist
	}
	n.durable = maps.Clone(n.names)
	return nil
}

// Seal implements disk.FS.
func (d *Disk) Seal(name string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.step(); err != nil {
		return err
	}
	n := d.find(name)
	if n == nil {
		return fs.ErrNotExist
	}
	n.sealed = true
	return nil
}

// Sealed reports whether name can be written to no more.
func (d *Disk) Sealed(name string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := d.find(name)
	return n != nil && n.sealed
}

func (d *Disk) free() uint64 { return d.size - min(d.used(d.root), d.size) }

// Space implements disk.FS.
func (d *Disk) Space() (free, total uint64, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.size == 0 {
		return 1 << 40, 1 << 40, nil
	}
	return d.free(), d.size, nil
}

// Read is the content of a file; nil when there is none.
func (d *Disk) Read(name string) []byte {
	d.mu.Lock()
	defer d.mu.Unlock()
	if n := d.find(name); n != nil {
		return slices.Clone(n.data)
	}
	return nil
}

// Write puts data in the place of a file's content, as somebody with a hand on
// the disk would.
func (d *Disk) Write(name string, data []byte) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if n := d.find(name); n != nil {
		n.data, n.synced = slices.Clone(data), slices.Clone(data)
	}
}

// Files is every file's name.
func (d *Disk) Files() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var all []string
	var walk func(string, *node)
	walk = func(at string, n *node) {
		if n.names == nil {
			all = append(all, at)
		}
		for k, c := range n.names {
			walk(path.Join(at, k), c)
		}
	}
	walk("", d.root)
	slices.Sort(all)
	return all
}

type file struct {
	d     *Disk
	n     *node
	write bool
}

func (f *file) Write(p []byte) (int, error) {
	f.d.mu.Lock()
	defer f.d.mu.Unlock()
	if !f.write {
		return 0, fs.ErrPermission
	}
	if err := f.d.step(); err != nil {
		return 0, err
	}
	fit := len(p)
	if f.d.size > 0 {
		for fit > 0 && uint64(fit) > f.d.free() {
			fit--
		}
	}
	f.n.data = append(f.n.data, p[:fit]...)
	if fit < len(p) {
		return fit, syscall.ENOSPC
	}
	return fit, nil
}

func (f *file) ReadAt(p []byte, off int64) (int, error) {
	f.d.mu.Lock()
	defer f.d.mu.Unlock()
	if off >= int64(len(f.n.data)) {
		return 0, io.EOF
	}
	n := copy(p, f.n.data[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (f *file) Sync() error {
	f.d.mu.Lock()
	defer f.d.mu.Unlock()
	if err := f.d.step(); err != nil {
		return err
	}
	if f.d.fail > 0 {
		f.d.fail--
		if f.n.lost == 0 {
			f.n.lost = same(f.n.data, f.n.synced) + 1
		}
		return syscall.EIO
	}
	f.n.synced = f.n.onDisk()
	return nil
}

func (f *file) Truncate(size int64) error {
	f.d.mu.Lock()
	defer f.d.mu.Unlock()
	if !f.write {
		return fs.ErrPermission
	}
	if err := f.d.step(); err != nil {
		return err
	}
	f.n.data = slices.Clone(f.n.data[:size])
	if f.n.lost > int(size) {
		f.n.lost = 0
	}
	return nil
}

func (f *file) Size() (int64, error) {
	f.d.mu.Lock()
	defer f.d.mu.Unlock()
	return int64(len(f.n.data)), nil
}

func (f *file) Close() error { return nil }
