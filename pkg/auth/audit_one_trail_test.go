// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package auth

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// descriptorsOnFile counts this process's open descriptors on the file at
// path, whatever name it was opened by.
func descriptorsOnFile(t *testing.T, path string) int {
	t.Helper()
	fds, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skipf("no /proc/self/fd to count descriptors in: %v", err)
	}
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	n := 0
	for _, fd := range fds {
		if target, err := os.Readlink(filepath.Join("/proc/self/fd", fd.Name())); err == nil && target == path {
			n++
		}
	}
	return n
}

// isolateServiceTrails gives a test a process that holds no audit trail yet,
// and closes what the test opened when it ends. The trails of a process are
// kept for its life, so without this a test would meet the stream or the
// path of an earlier one.
func isolateServiceTrails(t *testing.T) {
	t.Helper()
	serviceTrails.Lock()
	saved := serviceTrails.byName
	serviceTrails.byName = map[string]*AuditLogger{}
	serviceTrails.Unlock()
	t.Cleanup(func() {
		serviceTrails.Lock()
		for _, l := range serviceTrails.byName {
			_ = l.Close()
		}
		serviceTrails.byName = saved
		serviceTrails.Unlock()
	})
}

// Every road by which one process reaches its audit trail, built against one
// AUTH_AUDIT_LOG as protocol-api builds three and wotan two: the HTTP chain
// (NewServiceHandler, NewServiceChain), the authenticator of the gRPC path
// (NewServiceAuthenticator), SetupMiddleware's fallback for a configuration
// it refuses, NewServiceAudit called by the service itself, and a chain that
// is handed its trail (ServiceRoutes.Audit). One event at a time down each
// road in turn, across many more rotations than generations: the trail holds
// the newest run of all of them in the order they were logged, with nothing
// missing inside it, and the process holds one descriptor on the log.
func TestServiceAudit_EveryRoadIsOneTrail(t *testing.T) {
	withAuditStderr(t)
	isolateServiceTrails(t)
	const maxBytes, keep = 600, 3
	cfg, _ := serviceHandlerFixture(t)
	dir := t.TempDir()
	cfg.AuditLog = filepath.Join(dir, "auth-audit.log")
	// The bound of a real trail is 64 MiB a file: this one is opened first
	// with a bound a test can pass, and every later opener of the path gets
	// the same file.
	first, err := openRotatingFile(cfg.AuditLog, maxBytes, keep)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()

	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	// A refused request leaves one event: where it was sent says which.
	viaHandler := func(h http.Handler) func(seq string) {
		return func(seq string) {
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/road/"+seq, nil))
		}
	}
	roads := map[string]func(seq string){}

	handler, err := NewServiceHandler(ok, cfg, ServiceRoutes{})
	if err != nil {
		t.Fatal(err)
	}
	roads["NewServiceHandler"] = viaHandler(handler)

	chain, err := NewServiceChain(cfg, ServiceRoutes{})
	if err != nil {
		t.Fatal(err)
	}
	roads["NewServiceChain"] = viaHandler(chain(ok))

	authn, err := NewServiceAuthenticator(cfg)
	if err != nil {
		t.Fatal(err)
	}
	roads["NewServiceAuthenticator"] = func(seq string) {
		r := httptest.NewRequest(http.MethodGet, "/road/"+seq, nil)
		if _, err := authn.Authenticate(context.Background(), r); err == nil {
			t.Error("a request with no credential was authenticated")
		}
	}

	refused := cfg
	refused.JWTSigningKey = []byte("the shared key ADR-103 retired") // NewServiceMiddleware refuses it
	fallback := SetupMiddleware(refused)
	if fallback == nil {
		t.Fatal("SetupMiddleware gave no middleware for a configuration it refuses")
	}
	roads["SetupMiddleware's fallback"] = viaHandler(fallback(ok))

	for _, name := range []string{"NewServiceAudit, first", "NewServiceAudit, again", "NewServiceAudit, a third time"} {
		audit, err := NewServiceAudit(cfg)
		if err != nil {
			t.Fatal(err)
		}
		roads[name] = func(seq string) {
			audit(AuditEvent{EventType: AuditAPIKeyFailure, Result: "denied", Method: http.MethodGet, Endpoint: "/road/" + seq})
		}
	}

	shared, err := NewServiceAudit(cfg)
	if err != nil {
		t.Fatal(err)
	}
	handed, err := NewServiceChain(cfg, ServiceRoutes{Audit: shared})
	if err != nil {
		t.Fatal(err)
	}
	roads["ServiceRoutes.Audit"] = viaHandler(handed(ok))

	names := make([]string, 0, len(roads))
	for name := range roads {
		names = append(names, name)
	}
	const rounds = 40
	n := 0
	for round := 0; round < rounds; round++ {
		for _, name := range names {
			roads[name](fmt.Sprintf("%06d", n))
			n++
		}
	}

	raw := heldLines(t, cfg.AuditLog, keep)
	events := auditEvents(t, []byte(raw))
	if len(events) < keep || len(events) >= n {
		t.Fatalf("the trail holds %d of %d events: it did not rotate past its generations, or holds nothing", len(events), n)
	}
	for i, e := range events {
		if want := fmt.Sprintf("/road/%06d", n-len(events)+i); e.Endpoint != want {
			t.Fatalf("event %d of the trail is %s, want %s: a road's event is missing or out of order", i, e.Endpoint, want)
		}
		if e.Service != cfg.ServiceName || e.Result != "denied" {
			t.Fatalf("event %d = %+v", i, e)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != keep+1 {
		t.Fatalf("%d files in the log directory, want the live one and %d generations", len(entries), keep)
	}
	if got := descriptorsOnFile(t, cfg.AuditLog); got != 1 {
		t.Fatalf("%d descriptors on the audit log for %d roads, want 1", got, len(roads))
	}
	if got := descriptorsUnder(t, dir); got != 2 {
		t.Fatalf("%d descriptors in the log directory, want the log and its directory", got)
	}
}

// The trail of a destination is one logger, however the path is spelled, and
// a stream is one too; a second service name on it is the program's fault
// and is refused in words that say so.
func TestServiceAudit_OneLoggerADestination(t *testing.T) {
	isolateServiceTrails(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.log")
	one, err := serviceTrailFor(path, "svc")
	if err != nil {
		t.Fatal(err)
	}
	for _, spelling := range []string{path, dir + "/./audit.log", dir + "//audit.log"} {
		again, err := serviceTrailFor(spelling, "svc")
		if err != nil {
			t.Fatal(err)
		}
		if again != one {
			t.Fatalf("%s gave another logger for the same file", spelling)
		}
	}
	if other, err := serviceTrailFor(filepath.Join(dir, "other.log"), "svc"); err != nil || other == one {
		t.Fatalf("another path shares the logger, or fails: %v", err)
	}
	_, err = NewServiceAudit(ServiceAuthConfig{AuditLog: path, ServiceName: "someone-else"})
	if err == nil {
		t.Fatal("two service names share one audit trail")
	}
	for _, want := range []string{path, `"svc"`, `"someone-else"`, "program"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not hold %s: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "unusable") {
		t.Errorf("the refusal blames the setting: %v", err)
	}
	if got := descriptorsOnFile(t, path); got != 1 {
		t.Fatalf("%d descriptors on the audit log, want 1", got)
	}
}

// The trail is one logger for one file, not for one spelling: a second name
// of the same file (its directory by a link, a hard link) gets the same
// logger, and a second service name by that other name is refused like one
// by the same name.
func TestServiceAudit_OneLoggerAFileUnderEveryName(t *testing.T) {
	isolateServiceTrails(t)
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
	one, err := serviceTrailFor(path, "svc")
	if err != nil {
		t.Fatal(err)
	}
	names := []string{filepath.Join(linked, "audit.log")}
	if err := os.Link(path, filepath.Join(dir, "second-name.log")); err == nil {
		names = append(names, filepath.Join(dir, "second-name.log"))
	}
	for _, name := range names {
		again, err := serviceTrailFor(name, "svc")
		if err != nil {
			t.Fatal(err)
		}
		if again != one {
			t.Errorf("%s gave another logger for the same file", name)
		}
		if _, err := NewServiceAudit(ServiceAuthConfig{AuditLog: name, ServiceName: "someone-else"}); err == nil || !strings.Contains(err.Error(), "program") {
			t.Errorf("a second service name shares the trail by its other name %s: %v", name, err)
		}
	}
	if got := descriptorsUnder(t, dir); got != 2 {
		t.Fatalf("%d descriptors in the log directory, want the root and the file", got)
	}
}

// The gauge reads the rotating files the process holds: one more for a file,
// none for a stream, none for a second logger of a path already open.
func TestServiceAudit_FilesOpenGauge(t *testing.T) {
	isolateServiceTrails(t)
	before := auditFilesOpen.Value()
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.log")
	if _, err := NewServiceAudit(ServiceAuthConfig{AuditLog: path, ServiceName: "gauge"}); err != nil {
		t.Fatal(err)
	}
	if got := auditFilesOpen.Value() - before; got != 1 {
		t.Fatalf("the gauge moved by %v for one file, want 1", got)
	}
	if _, err := NewServiceAudit(ServiceAuthConfig{AuditLog: path, ServiceName: "gauge"}); err != nil {
		t.Fatal(err)
	}
	if got := auditFilesOpen.Value() - before; got != 1 {
		t.Fatalf("the gauge moved by %v for one file opened twice, want 1", got)
	}
	// A file that is closed by its last user leaves the gauge.
	f, err := openRotatingFile(filepath.Join(dir, "short-lived.log"), 100, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got := auditFilesOpen.Value() - before; got != 2 {
		t.Fatalf("the gauge moved by %v with a second file open, want 2", got)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if got := auditFilesOpen.Value() - before; got != 1 {
		t.Fatalf("the gauge moved by %v after the second file closed, want 1", got)
	}
}

// Lines written whole are counted; a line that fails is not.
func TestAuditLogger_LinesAreCounted(t *testing.T) {
	var w countingWriter
	l := NewAuditLogger(&w, "svc")
	before, failed := auditLines.Value(), auditWriteFailures.Value()
	for i := 0; i < 5; i++ {
		l.Log(AuditEvent{EventType: "test"})
	}
	NewAuditLogger(failingWriter{}, "svc").Log(AuditEvent{EventType: "test"})
	NewAuditLogger(failingWriter{short: true}, "svc").Log(AuditEvent{EventType: "test"})
	if got := auditLines.Value() - before; got != 5 {
		t.Fatalf("%v lines counted, want 5", got)
	}
	if got := auditWriteFailures.Value() - failed; got != 2 {
		t.Fatalf("%v failures counted, want 2", got)
	}
}

// TestNobodyElseOpensTheAuditTrail: outside pkg/auth, no program opens a
// service's audit trail for itself. NewServiceAudit is the one door, which is
// what makes the trail one per process: a second file on the same path,
// opened by hand, rotates under the first and loses events.
//
// The rule is about names, not about calls, so that no indirection passes:
// a non-test Go file outside pkg/auth fails if it mentions the identifier
// NewFileAuditLogger (called, taken as a value, dot-imported, under any
// import name), a field or selector AuditLog (read into a variable, passed
// to a wrapper, given to os or io/ioutil), or the text AUTH_AUDIT_LOG in a
// string (read by os, by syscall, through a constant). A unit file, an env
// file and the docs name the setting; they are not Go and are not looked at.
func TestNobodyElseOpensTheAuditTrail(t *testing.T) {
	root := filepath.Join("..", "..")
	auth, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	files := 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			if abs, _ := filepath.Abs(path); abs == auth {
				return filepath.SkipDir // this package: the door itself
			}
			switch d.Name() {
			case ".git", "node_modules", "vendor", "testdata", "target":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return nil // the build judges it
		}
		files++
		for _, fault := range auditTrailFaults(fset, f) {
			t.Errorf("%s", fault)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files < 900 {
		t.Fatalf("parsed only %d files from the repository's root: the walk is broken", files)
	}
}

// auditTrailFaults is where f names the audit trail's opener, a config's
// AuditLog or the setting.
func auditTrailFaults(fset *token.FileSet, f *ast.File) []string {
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.Ident:
			switch v.Name {
			case "NewFileAuditLogger":
				out = append(out, fmt.Sprintf("%s: NewFileAuditLogger is named: a service's trail comes from auth.NewServiceAudit and from nowhere else", fset.Position(v.Pos())))
			case "AuditLog":
				out = append(out, fmt.Sprintf("%s: a config's AuditLog is named: only pkg/auth reads it, and only auth.NewServiceAudit opens it", fset.Position(v.Pos())))
			}
		case *ast.BasicLit:
			if v.Kind == token.STRING && strings.Contains(v.Value, "AUTH_AUDIT_LOG") {
				out = append(out, fmt.Sprintf("%s: AUTH_AUDIT_LOG is named in a string: the setting is pkg/auth's to read (LoadServiceAuthConfig) and to open (NewServiceAudit)", fset.Position(v.Pos())))
			}
		}
		return true
	})
	return out
}

// The rule above sees every way round it that the second review tried, and
// nothing in a file that only takes its trail from NewServiceAudit: a rule
// that cannot fail proves nothing.
func TestNobodyElseOpensTheAuditTrail_SeesEachFault(t *testing.T) {
	faulty := map[string]string{
		"called": `package x
import "unheaded/pkg/auth"
func f() { l, _ := auth.NewFileAuditLogger("/var/log/x", "x"); _ = l }`,
		"auth imported under another name": `package x
import a "unheaded/pkg/auth"
func f() { l, _ := a.NewFileAuditLogger("/var/log/x", "x"); _ = l }`,
		"auth dot-imported": `package x
import . "unheaded/pkg/auth"
func f() { l, _ := NewFileAuditLogger("/var/log/x", "x"); _ = l }`,
		"the function taken as a value": `package x
import "unheaded/pkg/auth"
var open = auth.NewFileAuditLogger
func f() { l, _ := open("/var/log/x", "x"); _ = l }`,
		"the setting read by os": `package x
import "os"
func f() string { return os.Getenv("AUTH_AUDIT_LOG") }`,
		"the setting looked up under another name for os": `package x
import stdos "os"
func f() { v, _ := stdos.LookupEnv("AUTH_AUDIT_LOG"); _ = v }`,
		"the path given to os": `package x
import "os"
func f(cfg struct{ AuditLog string }) { f, _ := os.OpenFile(cfg.AuditLog, os.O_APPEND|os.O_WRONLY, 0o600); _ = f }`,
		"the path through a variable": `package x
import "os"
func f(cfg struct{ AuditLog string }) { p := cfg.AuditLog; f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o600); _ = f }`,
		"the path through a wrapper": `package x
import "os"
func open(p string) { f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o600); _ = f }
func f(cfg struct{ AuditLog string }) { open(cfg.AuditLog) }`,
		"the variable's name in a constant": `package x
import "os"
const key = "AUTH_AUDIT_LOG"
func f() string { return os.Getenv(key) }`,
		"the environment read by syscall": `package x
import "syscall"
func f() string { v, _ := syscall.Getenv("AUTH_AUDIT_LOG"); return v }`,
		"os dot-imported": `package x
import . "os"
func f() string { return Getenv("AUTH_AUDIT_LOG") }`,
		"a file of one's own handed to NewAuditLogger": `package x
import (
	"os"
	"path/filepath"
	"unheaded/pkg/auth"
)
func f(cfg auth.ServiceAuthConfig) { d := filepath.Dir(cfg.AuditLog); f, _ := os.OpenFile(filepath.Join(d, "auth-audit.log"), os.O_APPEND|os.O_WRONLY, 0o600); _ = auth.NewAuditLogger(f, "x") }`,
		"io/ioutil in place of os": `package x
import "io/ioutil"
func f(cfg struct{ AuditLog string }) { _ = ioutil.WriteFile(cfg.AuditLog, nil, 0o600) }`,
		"os.OpenRoot of the path's directory": `package x
import (
	"os"
	"path/filepath"
)
func f(cfg struct{ AuditLog string }) { r, _ := os.OpenRoot(filepath.Dir(cfg.AuditLog)); _ = r }`,
		"the setting in an env list for a child": `package x
func f(path string) []string { return []string{"AUTH_AUDIT_LOG=" + path} }`,
		"the config built with the field set": `package x
import "unheaded/pkg/auth"
func f() auth.ServiceAuthConfig { return auth.ServiceAuthConfig{ServiceName: "x", AuditLog: "/var/log/x"} }`,
	}
	for how, src := range faulty {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "x.go", src, 0)
		if err != nil {
			t.Fatalf("%s: %v", how, err)
		}
		if got := auditTrailFaults(fset, f); len(got) == 0 {
			t.Errorf("not seen: %s\n%s", how, src)
		}
	}
	clean := `package x
import (
	"os"
	"unheaded/pkg/auth"
)
func f(cfg auth.ServiceAuthConfig) (func(auth.AuditEvent), error) {
	_ = os.Getenv("AUTH_ENABLED")
	_ = auth.NewAuditLogger(os.Stderr, cfg.ServiceName) // a logger of one's own on stderr is not the trail's file
	return auth.NewServiceAudit(cfg)
}`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "x.go", clean, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := auditTrailFaults(fset, f); len(got) != 0 {
		t.Errorf("a file that takes its trail from NewServiceAudit is faulted: %v", got)
	}
}
