// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package auth

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// auditDirWithNeighbour is a log directory and, beside it, a file the trail
// has no business with.
func auditDirWithNeighbour(t *testing.T) (dir, outside string) {
	t.Helper()
	base := t.TempDir()
	dir = filepath.Join(base, "log")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	outside = filepath.Join(base, "neighbour")
	if err := os.WriteFile(outside, []byte("not the trail\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, outside
}

func wantUntouched(t *testing.T, outside string) {
	t.Helper()
	if b, err := os.ReadFile(outside); err != nil || string(b) != "not the trail\n" {
		t.Fatalf("the file outside the log directory was written through a link: %q, %v", b, err)
	}
}

// descriptorsOn counts this process's open descriptors on dir itself.
func descriptorsOn(t *testing.T, dir string) int {
	t.Helper()
	fds, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skipf("no /proc/self/fd to count descriptors in: %v", err)
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	n := 0
	for _, fd := range fds {
		if target, err := os.Readlink(filepath.Join("/proc/self/fd", fd.Name())); err == nil && target == dir {
			n++
		}
	}
	return n
}

// A live file that is a link out of its directory is refused, relative or
// absolute, to a file that is there or to one that is not: the trail is not
// started anywhere but in the directory it was given.
func TestRotatingFile_LiveFileLinkOutOfTheDirectoryIsRefused(t *testing.T) {
	for _, target := range []string{"../neighbour", "abs", "../not-there"} {
		t.Run(target, func(t *testing.T) {
			dir, outside := auditDirWithNeighbour(t)
			if target == "abs" {
				target = outside
			}
			path := filepath.Join(dir, "audit.log")
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
			f, err := openRotatingFile(path, 100, 3)
			if err == nil {
				_ = f.Close()
				t.Fatal("a link out of the log directory was followed")
			}
			wantUntouched(t, outside)
			if n := descriptorsOn(t, dir); n != 0 {
				t.Fatalf("the refusal left %d descriptors on the log directory", n)
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "not-there")); !os.IsNotExist(err) {
				t.Fatalf("a file was made outside the log directory: %v", err)
			}
			if _, err := NewServiceAudit(ServiceAuthConfig{AuditLog: path, ServiceName: "svc"}); err == nil {
				t.Fatal("a service would start on a trail that leads out of its directory")
			}
		})
	}
}

// A spare name planted as a link out of the directory stops the rotation and
// nothing more: no event is written through it, none is lost, and the trail
// says it could not rotate.
func TestRotatingFile_SpareLinkOutOfTheDirectoryIsRefused(t *testing.T) {
	buf := withAuditStderr(t)
	dir, outside := auditDirWithNeighbour(t)
	path := filepath.Join(dir, "audit.log")
	f, err := openRotatingFile(path, 20, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := os.Symlink("../neighbour", path+".next"); err != nil {
		t.Fatal(err)
	}
	writeLines(t, f, 0, 10)
	wantUntouched(t, outside)
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(got), "\n") != 10 {
		t.Fatalf("events lost: %q", got)
	}
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("the live name is no longer a regular file: %v, %v", info, err)
	}
	if !strings.Contains(buf.String(), "rotate") {
		t.Fatalf("no word on stderr: %q", buf.String())
	}
}

// A generation name planted as a link out of the directory is moved up like
// any generation, as a link: nothing is read or written through it.
func TestRotatingFile_GenerationLinkIsMovedNotFollowed(t *testing.T) {
	withAuditStderr(t)
	dir, outside := auditDirWithNeighbour(t)
	path := filepath.Join(dir, "audit.log")
	if err := os.Symlink("../neighbour", path+".1"); err != nil {
		t.Fatal(err)
	}
	f, err := openRotatingFile(path, 20, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	writeLines(t, f, 0, 4)
	wantUntouched(t, outside)
	if info, err := os.Lstat(path + ".2"); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the planted link did not move up as a link: %v, %v", info, err)
	}
	if info, err := os.Lstat(path + ".1"); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("the newest generation is not the file that was live: %v, %v", info, err)
	}
}

// replaceDir moves dir aside and puts an empty directory at its name.
func replaceDir(t *testing.T, dir string) (old string) {
	t.Helper()
	old = dir + ".moved"
	if err := os.Rename(dir, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return old
}

// A log directory that is moved aside and replaced under a running service
// does not keep the trail in the directory that left: the next rotation says
// so and puts the live file back at the configured path. What was written
// before stays where it was, whole.
func TestRotatingFile_ReplacedDirectoryIsFollowedAndSaid(t *testing.T) {
	buf := withAuditStderr(t)
	dir, _ := auditDirWithNeighbour(t)
	path := filepath.Join(dir, "audit.log")
	f, err := openRotatingFile(path, 20, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	writeLines(t, f, 0, 1)
	old := replaceDir(t, dir)
	writeLines(t, f, 1, 8)

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("no live file at the configured path after a rotation: %v (stderr %q)", err, buf.String())
	}
	if !strings.HasSuffix(string(got), "line-0007\n") {
		t.Fatalf("the newest event is not at the configured path: %q", got)
	}
	if !strings.Contains(buf.String(), "replaced") || !strings.Contains(buf.String(), dir) {
		t.Fatalf("the trail moved without a word: %q", buf.String())
	}
	if n := strings.Count(buf.String(), "\n"); n != 1 {
		t.Fatalf("%d lines on stderr for one replacement: %q", n, buf.String())
	}
	if n := descriptorsOn(t, dir) + descriptorsOn(t, old); n != 1 {
		t.Fatalf("%d descriptors on the two directories after the move, want one, on the new one", n)
	}
	// Every event is in one directory or the other, once.
	all := heldLines(t, filepath.Join(old, "audit.log"), 3) + heldLines(t, path, 3)
	for i := 0; i < 8; i++ {
		if want := fmt.Sprintf("line-%04d\n", i); strings.Count(all, want) != 1 {
			t.Fatalf("%q is held %d times across both directories: %q", want, strings.Count(all, want), all)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".next") {
			t.Fatalf("spare file left behind in the new directory: %s", e.Name())
		}
	}
}

// A log directory that is gone, with nothing at its name, is a failed
// rotation like any other: the events stay in the open file and the trail
// says it could not rotate. When a directory is there again, the trail
// resumes in it.
func TestRotatingFile_RemovedDirectoryKeepsWritingThenResumes(t *testing.T) {
	buf := withAuditStderr(t)
	dir, _ := auditDirWithNeighbour(t)
	path := filepath.Join(dir, "audit.log")
	f, err := openRotatingFile(path, 20, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	writeLines(t, f, 0, 1)
	old := dir + ".moved"
	if err := os.Rename(dir, old); err != nil {
		t.Fatal(err)
	}
	writeLines(t, f, 1, 6)
	got, err := os.ReadFile(filepath.Join(old, "audit.log"))
	if err != nil || strings.Count(string(got), "\n") != 6 {
		t.Fatalf("events lost while the directory was away: %q, %v", got, err)
	}
	if !strings.Contains(buf.String(), "cannot rotate") {
		t.Fatalf("no word on stderr: %q", buf.String())
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeLines(t, f, 6, 12)
	if got, err := os.ReadFile(path); err != nil || !strings.HasSuffix(string(got), "line-0011\n") {
		t.Fatalf("the trail did not resume at the configured path: %q, %v", got, err)
	}
}

// The directory is held for as long as the file is, and let go with it.
func TestRotatingFile_CloseLetsTheDirectoryGo(t *testing.T) {
	dir := t.TempDir()
	f, err := openRotatingFile(filepath.Join(dir, "audit.log"), 20, 3)
	if err != nil {
		t.Fatal(err)
	}
	writeLines(t, f, 0, 20) // rotations, each of which looks at the directory again
	if n := descriptorsOn(t, dir); n != 1 {
		t.Fatalf("%d descriptors on the log directory while the log is open, want the one root", n)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.dir.Stat("."); err == nil {
		t.Fatal("the log directory is still held after Close")
	}
	if n := descriptorsOn(t, dir); n != 0 {
		t.Fatalf("%d descriptors on the log directory after Close", n)
	}
}

// A path that names no file is refused before anything is opened.
func TestRotatingFile_PathNamingNoFileIsRefused(t *testing.T) {
	dir := t.TempDir()
	for _, path := range []string{dir + string(filepath.Separator), ""} {
		f, err := openRotatingFile(path, 100, 3)
		if err == nil {
			_ = f.Close()
			t.Fatalf("%q opened as an audit log", path)
		}
		if !strings.Contains(err.Error(), "names no file") {
			t.Fatalf("%q refused without saying why: %v", path, err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("a file was made for a path that names none: %v", entries)
	}
}
