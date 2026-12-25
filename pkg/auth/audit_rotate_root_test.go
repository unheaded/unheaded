// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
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

// descriptorsUnder counts this process's open descriptors on dir and on
// anything in it, files that were removed while open included.
func descriptorsUnder(t *testing.T, dir string) int {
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
		target, err := os.Readlink(filepath.Join("/proc/self/fd", fd.Name()))
		if err == nil && (target == dir || strings.HasPrefix(target, dir+string(filepath.Separator))) {
			n++
		}
	}
	return n
}

// A live name that is a symbolic link is refused wherever the link leads: out
// of the directory, to a file in it (relative or absolute), to nothing. The
// refusal is one line that names the configured path, says it is a link and
// where it leads, and says what to set instead. Nothing is made or written
// through the link.
func TestRotatingFile_LiveFileLinkIsRefusedAndSaysWhy(t *testing.T) {
	for _, target := range []string{"../neighbour", "abs-out", "../not-there", "real.log", "abs-in", "not-there.log"} {
		t.Run(target, func(t *testing.T) {
			dir, outside := auditDirWithNeighbour(t)
			real := filepath.Join(dir, "real.log")
			if err := os.WriteFile(real, []byte("held\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			switch target {
			case "abs-out":
				target = outside
			case "abs-in":
				target = real
			}
			path := filepath.Join(dir, "audit.log")
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
			f, err := openRotatingFile(path, 100, 3)
			if err == nil {
				_ = f.Close()
				t.Fatal("a symbolic link was taken for the audit log")
			}
			for _, want := range []string{path, "symbolic link", target, "name the file itself", "/dev/stderr"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal does not hold %q: %v", want, err)
				}
			}
			if strings.Contains(err.Error(), "\n") {
				t.Errorf("the refusal is more than one line: %q", err)
			}
			wantUntouched(t, outside)
			if b, _ := os.ReadFile(real); string(b) != "held\n" {
				t.Fatalf("the link's target in the directory was written: %q", b)
			}
			if n := descriptorsUnder(t, dir); n != 0 {
				t.Fatalf("the refusal left %d descriptors in the log directory", n)
			}
			for _, made := range []string{filepath.Join(filepath.Dir(dir), "not-there"), filepath.Join(dir, "not-there.log")} {
				if _, err := os.Lstat(made); !os.IsNotExist(err) {
					t.Fatalf("a file was made through the link: %s (%v)", made, err)
				}
			}
			if _, err := NewServiceAudit(ServiceAuthConfig{AuditLog: path, ServiceName: "svc"}); err == nil || !strings.Contains(err.Error(), "AUTH_AUDIT_LOG") {
				t.Fatalf("a service would start on a trail that is a link, or not learn which setting: %v", err)
			}
		})
	}
}

// An error that is neither a link nor a wrong kind of file still names the
// configured path: the line in the journal says which setting to look at.
func TestRotatingFile_OpenErrorNamesTheConfiguredPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "no-such-directory", "audit.log")
	f, err := openRotatingFile(path, 100, 3)
	if err == nil {
		_ = f.Close()
		t.Fatal("opened in a directory that is not there")
	}
	if !strings.Contains(err.Error(), "audit log "+path) || !os.IsNotExist(errors.Unwrap(err)) && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refusal = %v, want the configured path and the cause", err)
	}
	if os.Geteuid() == 0 {
		return
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	path = filepath.Join(dir, "audit.log")
	if f, err = openRotatingFile(path, 100, 3); err == nil {
		_ = f.Close()
		t.Fatal("opened in a directory that cannot be written")
	}
	if !strings.Contains(err.Error(), "audit log "+path) || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("refusal = %v, want the configured path and the cause", err)
	}
	if n := descriptorsUnder(t, dir); n != 0 {
		t.Fatalf("the refusal left %d descriptors in the log directory", n)
	}
}

// A path with no directory part is a file in the working directory, as
// before the directory was held: it opens, rotates there, and is the same
// trail as its absolute spelling.
func TestRotatingFile_BareNameIsInTheWorkingDirectory(t *testing.T) {
	withAuditStderr(t)
	dir := t.TempDir()
	t.Chdir(dir)
	f, err := openRotatingFile("audit.log", 20, 3)
	if err != nil {
		t.Fatalf("a bare name is refused: %v", err)
	}
	defer f.Close()
	writeLines(t, f, 0, 6)
	for _, name := range []string{"audit.log", "audit.log.1"} {
		if info, err := os.Lstat(filepath.Join(dir, name)); err != nil || !info.Mode().IsRegular() {
			t.Fatalf("%s is not in the working directory: %v", name, err)
		}
	}
	if got := heldLines(t, filepath.Join(dir, "audit.log"), 3); !strings.HasSuffix(got, "line-0005\n") {
		t.Fatalf("the trail in the working directory = %q", got)
	}
	audit, err := NewServiceAudit(ServiceAuthConfig{AuditLog: "service-audit.log", ServiceName: "svc"})
	if err != nil {
		t.Fatalf("a service with a bare AUTH_AUDIT_LOG does not start: %v", err)
	}
	audit(AuditEvent{EventType: AuditUnauthorized, Result: "denied", Subject: "bare-name"})
	if b, err := os.ReadFile(filepath.Join(dir, "service-audit.log")); err != nil || !strings.Contains(string(b), "bare-name") {
		t.Fatalf("the service's trail is not in the working directory: %q, %v", b, err)
	}
}

// A spare name planted as a link is removed as a link and the rotation goes
// on with a file of its own: nothing is written through the link, whether it
// leads out of the directory or to the oldest generation inside it, and every
// event is held.
func TestRotatingFile_SpareLinkIsReplacedNotFollowed(t *testing.T) {
	for _, target := range []string{"../neighbour", "audit.log.3", "nowhere"} {
		t.Run(target, func(t *testing.T) {
			buf := withAuditStderr(t)
			dir, outside := auditDirWithNeighbour(t)
			path := filepath.Join(dir, "audit.log")
			fillGenerations(t, path, 2)
			f, err := openRotatingFile(path, 40, 3)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if err := os.Symlink(target, path+".next"); err != nil {
				t.Fatal(err)
			}
			writeLines(t, f, 0, 7) // 4 fit, the 5th rotates
			wantUntouched(t, outside)
			held := heldLines(t, path, 3)
			for i := 0; i < 7; i++ {
				if want := fmt.Sprintf("line-%04d\n", i); strings.Count(held, want) != 1 {
					t.Fatalf("%q is held %d times: %q", want, strings.Count(held, want), held)
				}
			}
			if !strings.Contains(held, "gen-1\n") || !strings.Contains(held, "gen-2\n") {
				t.Fatalf("a generation that had room went with the link: %q", held)
			}
			for _, name := range []string{"audit.log", "audit.log.1", "audit.log.2", "audit.log.3"} {
				if info, err := os.Lstat(filepath.Join(dir, name)); err != nil || !info.Mode().IsRegular() {
					t.Fatalf("%s is not a regular file after the rotation: %v", name, err)
				}
			}
			for _, name := range []string{"audit.log.next", "nowhere"} {
				if _, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) {
					t.Fatalf("%s is left in the directory: %v", name, err)
				}
			}
			if buf.Len() != 0 {
				t.Fatalf("a rotation that worked reported a failure: %q", buf.String())
			}
		})
	}
}

// What cannot be removed from under the spare's name (a directory that holds
// something) fails the rotation like any other step: events stay in the live
// file and the trail says so.
func TestRotatingFile_SpareThatCannotBeClearedFailsTheRotation(t *testing.T) {
	buf := withAuditStderr(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.log")
	f, err := openRotatingFile(path, 20, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := os.Mkdir(path+".next", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path+".next", "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	writeLines(t, f, 0, 6)
	if got, _ := os.ReadFile(path); strings.Count(string(got), "\n") != 6 {
		t.Fatalf("events lost: %q", got)
	}
	if !strings.Contains(buf.String(), "cannot rotate") {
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
	if n := descriptorsUnder(t, dir); n != 2 {
		t.Fatalf("%d descriptors in the log directory after rotations, want the root and the live file", n)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.dir.Stat("."); err == nil {
		t.Fatal("the log directory is still held after Close")
	}
	if n := descriptorsUnder(t, dir); n != 0 {
		t.Fatalf("%d descriptors in the log directory after Close", n)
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

// nonEmptyDir puts a directory that holds a file at path: a name no rename
// can take and no Remove can clear.
func nonEmptyDir(t *testing.T, path string) {
	t.Helper()
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// Whatever step of a rotation fails, and however often, the log holds two
// descriptors in its directory: the root and the file events land in. No
// spare and no file that was live stays open behind a failed step.
func TestRotatingFile_FailedStepsLeaveNoDescriptor(t *testing.T) {
	steps := map[string]func(t *testing.T, path string, f *rotatingFile){
		"the spare cannot be made": func(t *testing.T, path string, f *rotatingFile) {
			nonEmptyDir(t, path+".next")
		},
		"the shift fails": func(t *testing.T, path string, f *rotatingFile) {
			fillGenerations(t, path, 2)
			nonEmptyDir(t, path+".3")
		},
		"live to .1 fails": func(t *testing.T, path string, f *rotatingFile) {
			f.keep = 1 // no shift: the directory at .1 meets the live file's rename
			nonEmptyDir(t, path+".1")
		},
		"spare to live fails": func(t *testing.T, path string, f *rotatingFile) {
			open := f.open
			f.open = func(name string) (*os.File, error) {
				file, err := open(name)
				if err == nil {
					_ = os.Remove(path + ".next")
				}
				return file, err
			}
		},
	}
	for name, breakIt := range steps {
		t.Run(name, func(t *testing.T) {
			buf := withAuditStderr(t)
			dir := t.TempDir()
			path := filepath.Join(dir, "audit.log")
			f, err := openRotatingFile(path, 20, 3)
			if err != nil {
				t.Fatal(err)
			}
			breakIt(t, path, f)
			writeLines(t, f, 0, 40)
			if !strings.Contains(buf.String(), "cannot rotate") {
				t.Fatalf("the step did not fail: %q", buf.String())
			}
			if n := descriptorsUnder(t, dir); n != 2 {
				t.Fatalf("%d descriptors in the log directory after failed rotations, want the root and one file", n)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			if n := descriptorsUnder(t, dir); n != 0 {
				t.Fatalf("%d descriptors in the log directory after Close", n)
			}
		})
	}
}

// One path is one file in a process, however many open it and however they
// spell it: the same rotating file comes back, it stays open until its last
// user closes it, and then it is gone from the process.
func TestRotatingFile_OnePathIsOneFileInAProcess(t *testing.T) {
	withAuditStderr(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.log")
	a, err := openRotatingFile(path, 20, 3)
	if err != nil {
		t.Fatal(err)
	}
	b, err := openRotatingFile(dir+"/./audit.log", 20, 3)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	c, err := openRotatingFile("audit.log", 20, 3)
	if err != nil {
		t.Fatal(err)
	}
	if a != b || a != c {
		t.Fatal("one path gave more than one rotating file in one process")
	}
	if n := descriptorsUnder(t, dir); n != 2 {
		t.Fatalf("%d descriptors in the log directory for three users of one path, want the root and the file", n)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	writeLines(t, b, 0, 5) // rotates, too
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(c, "last-user\n"); err != nil {
		t.Fatalf("the file was closed under its last user: %v", err)
	}
	if got := heldLines(t, path, 3); !strings.Contains(got, "line-0000\n") || !strings.HasSuffix(got, "last-user\n") {
		t.Fatalf("the trail = %q", got)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if n := descriptorsUnder(t, dir); n != 0 {
		t.Fatalf("%d descriptors in the log directory after the last user closed", n)
	}
	if err := c.Close(); err == nil {
		t.Fatal("a Close past the last one reports nothing")
	}
	d, err := openRotatingFile(path, 20, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if d == a {
		t.Fatal("a closed rotating file was handed out again")
	}
	if _, err := fmt.Fprintf(d, "after-reopen\n"); err != nil {
		t.Fatal(err)
	}
	if got := heldLines(t, path, 3); !strings.HasSuffix(got, "after-reopen\n") {
		t.Fatalf("the trail after a reopen = %q", got)
	}
}

// A logger closed twice gives up its file once: the second Close does not
// close the file under another logger of the same path.
func TestAuditLogger_SecondCloseTakesNothingFromAnotherLogger(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	one, err := NewFileAuditLogger(path, "one")
	if err != nil {
		t.Fatal(err)
	}
	two, err := NewFileAuditLogger(path, "two")
	if err != nil {
		t.Fatal(err)
	}
	defer two.Close()
	if one.w != two.w {
		t.Fatal("two loggers of one path do not share its file")
	}
	if err := errors.Join(one.Close(), one.Close()); err != nil {
		t.Fatal(err)
	}
	before := auditWriteFailures.Value()
	two.Log(AuditEvent{EventType: AuditUnauthorized, Result: "denied", Subject: "still-open"})
	if got := auditWriteFailures.Value() - before; got != 0 {
		t.Fatalf("%v audit lines failed after another logger's second Close", got)
	}
	if b, _ := os.ReadFile(path); !strings.Contains(string(b), "still-open") {
		t.Fatalf("the event is not in the file: %q", b)
	}
}

// heldSubjects is the subject of every event the trail holds, oldest first;
// a line that is not one whole event fails the test.
func heldSubjects(t *testing.T, path string, keep int) []string {
	t.Helper()
	var out []string
	for _, line := range strings.Split(strings.TrimSuffix(heldLines(t, path, keep), "\n"), "\n") {
		var e AuditEvent
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("a line of the trail is not one event: %q (%v)", line, err)
		}
		out = append(out, e.Subject)
	}
	return out
}

// Two loggers on one path, as wotan opens them (one for gRPC, one for HTTP)
// and protocol-api (three): one busy, one quiet, across many more rotations
// than generations. What the trail holds is the newest run of everything
// both wrote, in the order it was written, with nothing missing inside it;
// nothing is written to a file that has left the trail.
func TestRotatingFile_TwoLoggersOnOnePathLoseNothing(t *testing.T) {
	withAuditStderr(t)
	// The quiet logger writes less than one file's worth in all, so it never
	// has cause to rotate by its own count.
	const maxBytes, keep = 400, 3
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.log")
	open := func(service string) *AuditLogger {
		f, err := openRotatingFile(path, maxBytes, keep)
		if err != nil {
			t.Fatal(err)
		}
		return NewAuditLogger(f, service)
	}
	busy, quiet := open("busy"), open("quiet")
	n, lastQuiet := 0, -1
	log := func(l *AuditLogger) {
		l.Log(AuditEvent{Timestamp: "t", EventType: AuditAuthenticated, Result: "allowed", Subject: fmt.Sprintf("%06d", n)})
		if l == quiet {
			lastQuiet = n
		}
		n++
	}
	log(quiet)
	for i := 0; i < 400; i++ {
		log(busy)
		if i == 199 {
			log(quiet) // generations after its first
		}
	}
	log(quiet)
	log(busy)

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != keep+1 {
		t.Fatalf("%d files, want the live one and %d generations: more rotations than generations did not happen", len(entries), keep)
	}
	for _, e := range entries {
		if info, err := e.Info(); err != nil || info.Size() > maxBytes {
			t.Fatalf("%s is past the bound: %v, %v", e.Name(), info, err)
		}
	}
	held := heldSubjects(t, path, keep)
	if len(held) < keep {
		t.Fatalf("the trail holds %d events", len(held))
	}
	for i, subject := range held {
		if want := fmt.Sprintf("%06d", n-len(held)+i); subject != want {
			t.Fatalf("event %d of the trail is %s, want %s: an event inside the kept generations is missing or out of order (%v)", i, subject, want, held)
		}
	}
	if lastQuiet < n-len(held) {
		t.Fatalf("the test is wrong: the quiet logger's last event (%d) is older than the trail", lastQuiet)
	}
	if got := descriptorsUnder(t, dir); got != 2 {
		t.Fatalf("%d descriptors in the log directory for two loggers, want the root and the one live file: a logger writes somewhere else", got)
	}
	if err := errors.Join(busy.Close(), quiet.Close()); err != nil {
		t.Fatal(err)
	}
	if got := descriptorsUnder(t, dir); got != 0 {
		t.Fatalf("%d descriptors left after both loggers closed", got)
	}
}

// The same with both loggers writing at once: each logger's events in the
// trail are the newest run of its own, whole, and the quiet one's last event,
// written when the busy one has rotated far past the generations, is held.
func TestRotatingFile_TwoLoggersAtOnce(t *testing.T) {
	withAuditStderr(t)
	const maxBytes, keep = 400, 4
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.log")
	open := func(service string) *AuditLogger {
		f, err := openRotatingFile(path, maxBytes, keep)
		if err != nil {
			t.Fatal(err)
		}
		return NewAuditLogger(f, service)
	}
	busy, quiet := open("busy"), open("quiet")
	defer busy.Close()
	defer quiet.Close()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 3000; i++ {
			busy.Log(AuditEvent{Timestamp: "t", EventType: AuditAuthenticated, Subject: fmt.Sprintf("busy-%06d", i)})
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 2; i++ { // with the last one below, less than one file's worth
			quiet.Log(AuditEvent{Timestamp: "t", EventType: AuditAuthenticated, Subject: fmt.Sprintf("quiet-%06d", i)})
			time.Sleep(2 * time.Millisecond)
		}
	}()
	wg.Wait()
	quiet.Log(AuditEvent{Timestamp: "t", EventType: AuditAuthenticated, Subject: "quiet-last"})

	held := heldSubjects(t, path, keep)
	if held[len(held)-1] != "quiet-last" {
		t.Fatalf("the quiet logger's last event is not the newest of the trail: %v", held)
	}
	next := map[string]int{}
	for _, subject := range held[:len(held)-1] {
		who, number, _ := strings.Cut(subject, "-")
		var i int
		if _, err := fmt.Sscanf(number, "%d", &i); err != nil {
			t.Fatalf("subject %q", subject)
		}
		if want, seen := next[who]; seen && i != want {
			t.Fatalf("%s: event %d follows %d in the trail: one is missing or out of order", who, i, want-1)
		}
		next[who] = i + 1
	}
	if next["busy"] != 3000 {
		t.Fatalf("the busy logger's newest event in the trail is %d, want 2999", next["busy"]-1)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if info, err := e.Info(); err != nil || info.Size() > maxBytes {
			t.Fatalf("%s is past the bound: %v, %v", e.Name(), info, err)
		}
	}
	if got := descriptorsUnder(t, dir); got != 2 {
		t.Fatalf("%d descriptors in the log directory, want the root and the one live file", got)
	}
}

// A directory replaced by one the service cannot write: the trail does not
// say it continues there until it does. It says the directory was replaced
// and that the rotation failed, events stay in the file that was open, and
// once the new directory can be written the trail moves and says so.
func TestRotatingFile_ReplacedByADirectoryThatCannotBeWritten(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory modes")
	}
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
	if err := os.Mkdir(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	writeLines(t, f, 1, 8)
	said := buf.String()
	if strings.Contains(said, "continues") {
		t.Fatalf("the trail says it continues in a directory it could not write: %q", said)
	}
	if !strings.Contains(said, "cannot rotate") || !strings.Contains(said, "replaced") || !strings.Contains(said, dir) {
		t.Fatalf("stderr does not say the directory was replaced and the rotation failed: %q", said)
	}
	if got, _ := os.ReadFile(filepath.Join(old, "audit.log")); strings.Count(string(got), "\n") != 8 {
		t.Fatalf("events are not all in the file that was open: %q", got)
	}
	buf.Reset()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeLines(t, f, 8, 16)
	if got, err := os.ReadFile(path); err != nil || !strings.HasSuffix(string(got), "line-0015\n") {
		t.Fatalf("the trail did not move once the directory could be written: %q, %v", got, err)
	}
	if said := buf.String(); strings.Count(said, "continues") != 1 || !strings.Contains(said, dir) {
		t.Fatalf("the move, once true, is not said once: %q", said)
	}
	all := heldLines(t, filepath.Join(old, "audit.log"), 3) + heldLines(t, path, 3)
	for i := 0; i < 16; i++ {
		if want := fmt.Sprintf("line-%04d\n", i); strings.Count(all, want) != 1 {
			t.Fatalf("%q is held %d times across both directories", want, strings.Count(all, want))
		}
	}
}

// One file is one trail in a process under every name it can be reached by:
// through a directory that is a link, by a relative path, and by a hard link
// to the live file. The quiet logger of one name loses nothing to the busy
// logger of another, across many more rotations than generations.
func TestRotatingFile_OneFileIsOneTrailUnderEveryName(t *testing.T) {
	withAuditStderr(t)
	const maxBytes, keep = 400, 3
	base := t.TempDir()
	dir := filepath.Join(base, "log")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "audit.log")
	linked := filepath.Join(base, "linked")
	if err := os.Symlink(dir, linked); err != nil {
		t.Fatal(err)
	}
	first, err := openRotatingFile(path, maxBytes, keep)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	hard := filepath.Join(dir, "second-name.log")
	if err := os.Link(path, hard); err != nil {
		t.Skipf("no hard links here: %v", err)
	}
	t.Chdir(base)
	names := map[string]string{
		"a directory that is a link":         filepath.Join(linked, "audit.log"),
		"a relative path":                    filepath.Join("log", "audit.log"),
		"a hard link":                        hard,
		"a hard link, by a linked directory": filepath.Join(linked, "second-name.log"),
	}
	for how, name := range names {
		again, err := openRotatingFile(name, maxBytes, keep)
		if err != nil {
			t.Fatalf("%s: %v", how, err)
		}
		defer again.Close()
		if again != first {
			t.Errorf("the same file by %s is a second rotating file", how)
		}
	}
	if got := descriptorsUnder(t, dir); got != 2 {
		t.Fatalf("%d descriptors in the log directory for five names of one file, want the root and the file", got)
	}

	// The loss this is about: a quiet logger by one name, a busy one by another.
	quietFile, err := openRotatingFile(filepath.Join(linked, "audit.log"), maxBytes, keep)
	if err != nil {
		t.Fatal(err)
	}
	defer quietFile.Close()
	busy, quiet := NewAuditLogger(first, "busy"), NewAuditLogger(quietFile, "quiet")
	n := 0
	log := func(l *AuditLogger) {
		l.Log(AuditEvent{Timestamp: "t", EventType: AuditAuthenticated, Result: "allowed", Subject: fmt.Sprintf("%06d", n)})
		n++
	}
	log(quiet)
	for i := 0; i < 300; i++ {
		log(busy)
	}
	log(quiet)
	log(busy)
	held := heldSubjects(t, path, keep)
	for i, subject := range held {
		if want := fmt.Sprintf("%06d", n-len(held)+i); subject != want {
			t.Fatalf("event %d of the trail is %s, want %s: the logger of another name wrote somewhere else (%v)", i, subject, want, held)
		}
	}
	// A hard link made now, to the file that is live after the rotations, is
	// found by that file.
	current := filepath.Join(dir, "name-of-the-live-file-now.log")
	if err := os.Link(path, current); err != nil {
		t.Fatal(err)
	}
	if again, err := openRotatingFile(current, maxBytes, keep); err != nil || again != first {
		t.Errorf("a hard link to the file that is live now is a second rotating file (%v)", err)
	} else {
		defer again.Close()
	}
	// After rotations the names still find the one trail: the directory by
	// its link, and the path as it was first written.
	for _, name := range []string{filepath.Join(linked, "audit.log"), path, filepath.Join("log", "audit.log")} {
		again, err := openRotatingFile(name, maxBytes, keep)
		if err != nil {
			t.Fatal(err)
		}
		defer again.Close()
		if again != first {
			t.Errorf("%s is a second rotating file after rotations", name)
		}
	}
}

// A rotating file that is written after its last Close is refused: it does
// not open its directory and a file again behind the table's back (where the
// next opener of the path would get a second rotating file), says nothing
// false about a replaced directory, and the line is counted as failed.
func TestRotatingFile_WriteAfterTheLastCloseIsRefused(t *testing.T) {
	buf := withAuditStderr(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.log")
	f, err := openRotatingFile(path, 20, 3)
	if err != nil {
		t.Fatal(err)
	}
	l := NewAuditLogger(f, "svc")
	writeLines(t, f, 0, 2) // at the limit: the next write rotates
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	replaced, failed, files := auditDirReplaced.Value(), auditWriteFailures.Value(), auditFilesOpen.Value()
	if _, err := fmt.Fprintf(f, "line-after-close\n"); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("a write after the last Close = %v, want it refused as closed", err)
	}
	l.Log(AuditEvent{EventType: "after-close"})
	if got := auditWriteFailures.Value() - failed; got != 1 {
		t.Fatalf("%v failed lines counted for a logger of a closed file, want 1", got)
	}
	if got := descriptorsUnder(t, dir); got != 0 {
		t.Fatalf("a closed rotating file holds %d descriptors again", got)
	}
	if buf.Len() != 0 || auditDirReplaced.Value() != replaced || auditFilesOpen.Value() != files {
		t.Fatalf("a write after Close said %q, counted %v replaced directories and %v files", buf.String(), auditDirReplaced.Value()-replaced, auditFilesOpen.Value()-files)
	}
	if got, _ := os.ReadFile(path); strings.Contains(string(got), "after-close") {
		t.Fatalf("a line was written after the last Close: %q", got)
	}
	// The path is free: one new rotating file, and the old one's stray Close
	// does not take it out of the table.
	again, err := openRotatingFile(path, 20, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if again == f {
		t.Fatal("the closed rotating file was handed out again")
	}
	if err := f.Close(); err == nil {
		t.Fatal("a Close with no user left reports nothing")
	}
	third, err := openRotatingFile(path, 20, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer third.Close()
	if third != again {
		t.Fatal("a stray Close of a closed file took the open one out of the table: the path has two rotating files")
	}
	if _, err := fmt.Fprintf(again, "still-open\n"); err != nil {
		t.Fatalf("a stray Close of a closed file closed the open one: %v", err)
	}
}

// After a rotation has followed a replaced directory, the trail is found by
// the directory it rotates in now, under that directory's other names too.
func TestRotatingFile_FoundByItsDirectoryAfterAReplacement(t *testing.T) {
	withAuditStderr(t)
	base := t.TempDir()
	dir := filepath.Join(base, "log")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	first, err := openRotatingFile(filepath.Join(dir, "audit.log"), 20, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	writeLines(t, first, 0, 1)
	replaceDir(t, dir)
	writeLines(t, first, 1, 6) // rotations: the trail is in the new directory now
	linked := filepath.Join(base, "linked")
	if err := os.Symlink(dir, linked); err != nil {
		t.Fatal(err)
	}
	again, err := openRotatingFile(filepath.Join(linked, "audit.log"), 20, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if again != first {
		t.Fatal("the trail is not found by the directory it moved to: a second rotating file on its names")
	}
	// The directory that left holds a file of the same name: it is not this trail.
	old, err := openRotatingFile(filepath.Join(dir+".moved", "audit.log"), 20, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	if old == first {
		t.Fatal("the file left behind in the directory that was moved aside is taken for the trail")
	}
}

// Two moments when only one of the three ways finds the trail. The live file
// has been removed and not put back yet: the directory finds it, where
// opening the name would make a second file to rotate. The directory has
// been replaced and no rotation has followed yet: the path as written finds
// it, where the new directory would get a rotating file of its own for the
// first one to walk into.
func TestRotatingFile_FoundWhenItsFileOrItsDirectoryIsGone(t *testing.T) {
	withAuditStderr(t)
	base := t.TempDir()
	dir := filepath.Join(base, "log")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "audit.log")
	linked := filepath.Join(base, "linked")
	if err := os.Symlink(dir, linked); err != nil {
		t.Fatal(err)
	}
	first, err := openRotatingFile(path, 100, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	byDirectory, err := openRotatingFile(filepath.Join(linked, "audit.log"), 100, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer byDirectory.Close()
	if byDirectory != first {
		t.Fatal("with its live file removed, the trail is not found by its directory: a second rotating file")
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("looking for the trail made a file under its name: %v", err)
	}
	replaceDir(t, dir)
	byPath, err := openRotatingFile(path, 100, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer byPath.Close()
	if byPath != first {
		t.Fatal("with its directory replaced and no rotation yet, the trail is not found by its path: a second rotating file")
	}
	if got := descriptorsUnder(t, dir); got != 0 {
		t.Fatalf("%d descriptors in the new directory before any rotation has followed", got)
	}
}
