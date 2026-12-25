// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build unix

package auth

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"unheaded/pkg/metrics"
)

// Which values of AUTH_AUDIT_LOG are the process's own streams, and which
// descriptor each one is. Everything else is a file.
func TestAuditStreamFD(t *testing.T) {
	streams := map[string]int{
		"/dev/stdout":        1,
		"/dev/stderr":        2,
		"/dev/fd/0":          0,
		"/dev/fd/7":          7,
		"/dev/fd/123":        123,
		"/dev//stderr":       2,
		"/dev/./fd/9":        9,
		"/var/../dev/stdout": 1,
	}
	for path, want := range streams {
		if fd, ok := auditStreamFD(path); !ok || fd != want {
			t.Errorf("auditStreamFD(%q) = %d, %v, want %d", path, fd, ok, want)
		}
	}
	for _, path := range []string{"", "audit.log", "/var/log/unheaded/x/auth-audit.log", "/dev/null", "/dev/stdin", "/dev/fd",
		"/dev/fd/", "/dev/fd/x", "/dev/fd/-1", "/dev/fd/+1", "/dev/fd/1/2", "/dev/fd/1x", "/dev/fd/99999999999999999999",
		"dev/stderr", "/proc/self/fd/2", "/dev/stderr.log", "/dev/stderrs"} {
		if fd, ok := auditStreamFD(path); ok {
			t.Errorf("auditStreamFD(%q) = %d: taken for a stream", path, fd)
		}
	}
}

// AUTH_AUDIT_LOG=/dev/fd/N is that descriptor: every decision is written to
// it, nothing rotates, no directory is opened, and closing the logger leaves
// the descriptor it was given open.
func TestAuditStream_DescriptorIsWrittenNotRotated(t *testing.T) {
	isolateServiceTrails(t)
	dir := t.TempDir()
	sink, err := os.OpenFile(filepath.Join(dir, "sink"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()
	path := fmt.Sprintf("/dev/fd/%d", sink.Fd())
	l, err := NewFileAuditLogger(path, "svc")
	if err != nil {
		t.Fatalf("%s is refused: %v", path, err)
	}
	if _, rotating := l.w.(*rotatingFile); rotating {
		t.Fatal("a stream was given a rotating file")
	}
	if n := descriptorsOn(t, "/dev/fd") + descriptorsOn(t, "/proc/self/fd") + descriptorsOn(t, dir); n != 0 {
		t.Fatalf("%d directories held open for a stream", n)
	}
	before := auditWriteFailures.Value()
	l.Log(AuditEvent{EventType: AuditAuthenticated, Result: resultAllowed, Subject: "to-the-descriptor"})
	if got := auditWriteFailures.Value() - before; got != 0 {
		t.Fatalf("%v audit lines failed", got)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := sink.WriteString("the descriptor is still open\n"); err != nil {
		t.Fatalf("closing the logger closed the descriptor it was given: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "sink"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), `"subject":"to-the-descriptor"`) || !strings.HasSuffix(string(got), "still open\n") {
		t.Fatalf("the descriptor holds %q", got)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("%d files beside the sink: a stream was given a spare or a generation", len(entries)-1)
	}
	// NewServiceAudit, as a service calls it.
	audit, err := NewServiceAudit(ServiceAuthConfig{AuditLog: path, ServiceName: "svc"})
	if err != nil {
		t.Fatal(err)
	}
	audit(AuditEvent{EventType: AuditAuthenticated, Result: resultAllowed, Subject: "through-the-service"})
	if got, _ := os.ReadFile(filepath.Join(dir, "sink")); !strings.Contains(string(got), "through-the-service") {
		t.Fatalf("an allowed request is not in the stream: %q", got)
	}
}

// A descriptor that is not open is refused at start, with the setting's value.
func TestAuditStream_DescriptorNotOpenIsRefused(t *testing.T) {
	isolateServiceTrails(t)
	f, err := os.CreateTemp(t.TempDir(), "gone")
	if err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/dev/fd/%d", f.Fd())
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = NewServiceAudit(ServiceAuthConfig{AuditLog: path, ServiceName: "svc"})
	if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "AUTH_AUDIT_LOG") {
		t.Fatalf("refusal = %v, want the setting and its value", err)
	}
}

const auditStreamChildEnv = "UNHEADED_TEST_AUDIT_STREAM"

// TestAuditStreamChild is the body of the child process the next test runs.
func TestAuditStreamChild(t *testing.T) {
	path := os.Getenv(auditStreamChildEnv)
	if path == "" {
		t.Skip("run by TestAuditStream_StandardStreams")
	}
	audit, err := NewServiceAudit(ServiceAuthConfig{AuditLog: path, ServiceName: "child"})
	if err != nil {
		fmt.Println("CHILD-REFUSED:", err)
		os.Exit(3)
	}
	audit(AuditEvent{EventType: AuditAuthenticated, Result: resultAllowed, Subject: "child-allowed"})
	audit(AuditEvent{EventType: AuditUnauthorized, Result: "denied", Subject: "child-denied"})
	os.Exit(0)
}

// AUTH_AUDIT_LOG=/dev/stderr or /dev/stdout is the service's own stream, as a
// read-only container logs: the service starts, and every decision, allowed
// ones too, is in that stream and not in the other. The streams here are
// pipes, as a container's are.
func TestAuditStream_StandardStreams(t *testing.T) {
	for path, into := range map[string]string{"/dev/stderr": "stderr", "/dev/stdout": "stdout"} {
		t.Run(path, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestAuditStreamChild$")
			cmd.Env = append(os.Environ(), auditStreamChildEnv+"="+path)
			cmd.Dir = t.TempDir()
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			if err := cmd.Run(); err != nil {
				t.Fatalf("a service with AUTH_AUDIT_LOG=%s does not start: %v\nstdout: %s\nstderr: %s", path, err, stdout.String(), stderr.String())
			}
			in, other := stderr.String(), stdout.String()
			if into == "stdout" {
				in, other = other, in
			}
			for _, subject := range []string{"child-allowed", "child-denied"} {
				if !strings.Contains(in, `"subject":"`+subject+`"`) {
					t.Errorf("%s is not in %s: %q", subject, into, in)
				}
				if strings.Contains(other, subject) {
					t.Errorf("%s is in the other stream: %q", subject, other)
				}
			}
			if entries, _ := os.ReadDir(cmd.Dir); len(entries) != 0 {
				t.Errorf("a file was made for a stream: %v", entries)
			}
		})
	}
}

// A replaced log directory is counted when a rotation finds it, once, and a
// rotation that finds the same directory counts nothing.
func TestRotatingFile_ReplacedDirectoryIsCounted(t *testing.T) {
	withAuditStderr(t)
	dir, _ := auditDirWithNeighbour(t)
	path := filepath.Join(dir, "audit.log")
	f, err := openRotatingFile(path, 20, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	before := auditDirReplaced.Value()
	writeLines(t, f, 0, 9) // rotations in the directory that was opened
	if got := auditDirReplaced.Value() - before; got != 0 {
		t.Fatalf("%v replacements counted with the directory in place", got)
	}
	replaceDir(t, dir)
	writeLines(t, f, 9, 30) // many rotations, one replacement
	if got := auditDirReplaced.Value() - before; got != 1 {
		t.Fatalf("%v replacements counted, want 1", got)
	}
	var series strings.Builder
	if err := metrics.DefaultRegistry.Gather(&series); err != nil || !strings.Contains(series.String(), "unheaded_auth_audit_directory_replaced_total") {
		t.Fatalf("the counter is not on /metrics under its name (%v)", err)
	}
}

// A live name that is not a regular file is refused at once, with the path:
// a FIFO nobody reads (which would hold the open for ever), a FIFO somebody
// reads, a directory, a device.
func TestRotatingFile_LiveNameMustBeARegularFile(t *testing.T) {
	check := func(t *testing.T, path string) {
		t.Helper()
		done := make(chan error, 1)
		go func() {
			f, err := openRotatingFile(path, 100, 3)
			if err == nil {
				_ = f.Close()
			}
			done <- err
		}()
		select {
		case err := <-done:
			if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "not a regular file") {
				t.Fatalf("refusal = %v, want the path and that it is not a regular file", err)
			}
		case <-time.After(3 * time.Second):
			// Let the stuck open go, so the test binary can end.
			if r, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil {
				<-done
				_ = r.Close()
			}
			t.Fatal("the open of the audit log waits on what is under its name")
		}
	}
	t.Run("fifo nobody reads", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "audit.log")
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			t.Skipf("no FIFO here: %v", err)
		}
		check(t, path)
	})
	t.Run("fifo with a reader", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "audit.log")
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			t.Skipf("no FIFO here: %v", err)
		}
		r, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		check(t, path)
	})
	t.Run("directory", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "audit.log")
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		check(t, path)
	})
	t.Run("device", func(t *testing.T) {
		if _, err := os.Stat("/dev/null"); err != nil {
			t.Skip("no /dev/null")
		}
		check(t, "/dev/null")
	})
}

// A FIFO planted under the spare's name does not hold the rotation, and with
// it the logger's lock and every request that records a decision: it is
// removed like anything else under that name.
func TestRotatingFile_SpareFIFODoesNotHoldTheLogger(t *testing.T) {
	buf := withAuditStderr(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.log")
	f, err := openRotatingFile(path, 300, 10)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Mkfifo(path+".next", 0o600); err != nil {
		t.Skipf("no FIFO here: %v", err)
	}
	l := NewAuditLogger(f, "svc")
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 8; i++ {
			l.Log(AuditEvent{Timestamp: "t", EventType: AuditUnauthorized, Subject: fmt.Sprintf("fifo-%d", i)})
		}
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		if r, err := os.OpenFile(path+".next", os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil {
			<-done
			_ = r.Close()
		}
		t.Fatal("a FIFO under the spare's name holds every audit write")
	}
	held := heldLines(t, path, 10)
	for i := 0; i < 8; i++ {
		if !strings.Contains(held, fmt.Sprintf("fifo-%d", i)) {
			t.Fatalf("event %d is in no file: %q", i, held)
		}
	}
	if _, err := os.Lstat(path + ".1"); err != nil {
		t.Fatalf("no rotation happened: %v (stderr %q)", err, buf.String())
	}
}

// A stream is one trail by its descriptor, whichever name it is given: one
// logger and one duplicate of the descriptor, and the gauge of open files
// does not count it.
func TestServiceAudit_OneLoggerAStream(t *testing.T) {
	isolateServiceTrails(t)
	sink, err := os.OpenFile(filepath.Join(t.TempDir(), "sink"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()
	files := auditFilesOpen.Value()
	name := fmt.Sprintf("/dev/fd/%d", sink.Fd())
	one, err := serviceTrailFor(name, "svc")
	if err != nil {
		t.Fatal(err)
	}
	for _, spelling := range []string{name, fmt.Sprintf("/dev//fd/%d", sink.Fd()), fmt.Sprintf("/dev/fd/0%d", sink.Fd())} {
		if again, err := serviceTrailFor(spelling, "svc"); err != nil || again != one {
			t.Fatalf("%s gave another logger for the same descriptor (%v)", spelling, err)
		}
	}
	if got := descriptorsOnFile(t, sink.Name()); got != 2 {
		t.Fatalf("%d descriptors on the stream's file, want the test's own and the trail's one", got)
	}
	if got := auditFilesOpen.Value() - files; got != 0 {
		t.Fatalf("the gauge of open audit files moved by %v for a stream", got)
	}
	stderr, err := serviceTrailFor("/dev/stderr", "svc")
	if err != nil {
		t.Fatal(err)
	}
	if again, err := serviceTrailFor("/dev/fd/2", "svc"); err != nil || again != stderr {
		t.Fatalf("/dev/fd/2 is another logger than /dev/stderr (%v)", err)
	}
	if stderr == one {
		t.Fatal("two streams share a logger")
	}
	// A second descriptor on the same open file is the same trail; a
	// descriptor on another file is another.
	second, err := syscall.Dup(int(sink.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(second)
	if again, err := serviceTrailFor(fmt.Sprintf("/dev/fd/%d", second), "svc"); err != nil || again != one {
		t.Fatalf("a second descriptor on the same file is another trail (%v)", err)
	}
	other, err := os.OpenFile(filepath.Join(t.TempDir(), "other"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if another, err := serviceTrailFor(fmt.Sprintf("/dev/fd/%d", other.Fd()), "svc"); err != nil || another == one {
		t.Fatalf("a descriptor on another file shares the trail, or fails: %v", err)
	}
	if got := descriptorsOnFile(t, sink.Name()); got != 3 {
		t.Fatalf("%d descriptors on the stream's file, want the test's two and the trail's one", got)
	}
	if _, err := NewServiceAudit(ServiceAuthConfig{AuditLog: "/dev/stderr", ServiceName: "someone-else"}); err == nil || !strings.Contains(err.Error(), "program") {
		t.Fatalf("two service names share one stream: %v", err)
	}
}
