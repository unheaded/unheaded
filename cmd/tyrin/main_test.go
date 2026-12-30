// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unheaded/cmd/tyrin/internal/advisory"
	"unheaded/cmd/tyrin/internal/signed"
	"unheaded/cmd/tyrin/internal/vex"
	"unheaded/pkg/crypto/mlsig"
	"unheaded/pkg/gungnir"
	"unheaded/pkg/logger"
	"unheaded/pkg/metrics"
	"unheaded/pkg/threatfeed/match"
	"unheaded/pkg/threatfeed/osv"
)

// Only the page shell is served before auth: exactly three paths, GET or
// HEAD, no escapes. Anything else, the API above all, goes through the chain.
func TestIsShell(t *testing.T) {
	for _, c := range []struct {
		method, target string
		want           bool
	}{
		{"GET", "/", true},
		{"HEAD", "/app.js", true},
		{"GET", "/app.css", true},
		{"POST", "/", false},
		{"GET", "/api/v1/state", false},
		{"GET", "/api/v1/export.md", false},
		{"GET", "/api/v1/export", false},
		{"GET", "/api/v1/audit", false},
		{"GET", "/metrics", false},
		{"GET", "/app.js/", false},
		{"GET", "/%61pp.js", false},
		{"GET", "/index.html", false},
	} {
		r := httptest.NewRequest(c.method, c.target, nil)
		if got := isShell(r); got != c.want {
			t.Errorf("%s %s: %v, want %v", c.method, c.target, got, c.want)
		}
	}
}

func TestLoadConfig(t *testing.T) {
	t.Setenv("TYRIN_LISTEN", "")
	t.Setenv("TYRIN_STORE", "")
	t.Setenv("TYRIN_READ_ONLY", "")
	t.Setenv("TYRIN_LOG_LEVEL", "")
	t.Setenv("LOG_LEVEL", "")
	t.Setenv("TYRIN_EXPORT_KEY_FILE", "")
	c, err := loadConfig()
	if err != nil || len(c.listen) != 1 || c.listen[0] != ":20003" || c.store != "well" || c.readOnly || c.level != logger.InfoLevel {
		t.Fatalf("defaults: %+v %v", c, err)
	}
	if c.exportKey != "/etc/unheaded/keys/tyrin-export.key" {
		t.Fatalf("default export key = %q", c.exportKey)
	}
	t.Run("export key", func(t *testing.T) {
		t.Setenv("TYRIN_EXPORT_KEY_FILE", "/srv/keys/x.key")
		if c, err := loadConfig(); err != nil || c.exportKey != "/srv/keys/x.key" {
			t.Fatalf("%+v %v", c, err)
		}
	})
	t.Run("list", func(t *testing.T) {
		t.Setenv("TYRIN_LISTEN", "127.0.0.1:20003, 172.17.0.1:20003")
		c, err := loadConfig()
		if err != nil || len(c.listen) != 2 || c.listen[1] != "172.17.0.1:20003" {
			t.Fatalf("%+v %v", c.listen, err)
		}
	})
	t.Run("empty list", func(t *testing.T) {
		t.Setenv("TYRIN_LISTEN", " , ")
		if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "no address") {
			t.Fatalf("%v", err)
		}
	})
	for k, v := range map[string]string{"TYRIN_LISTEN": "127.0.0.1", "TYRIN_STORE": "sqlite", "TYRIN_READ_ONLY": "yes", "TYRIN_LOG_LEVEL": "trace"} {
		t.Run(k, func(t *testing.T) {
			t.Setenv(k, v)
			if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), k) {
				t.Fatalf("%s=%s: %v", k, v, err)
			}
		})
	}
}

// serve has no open mode (ADR-113 requirement 4).
func TestServeRefusesWithoutAuth(t *testing.T) {
	t.Setenv("AUTH_ENABLED", "false")
	var out, errb bytes.Buffer
	if code := run([]string{"serve"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "AUTH_ENABLED") {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
}

func TestRunUsage(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run(nil, &out, &errb); code != 2 {
		t.Fatalf("no command: %d", code)
	}
	if code := run([]string{"nope"}, &out, &errb); code != 2 {
		t.Fatalf("unknown command: %d", code)
	}
	out.Reset()
	if code := run([]string{"export"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "Decided: 32 / 235") {
		t.Fatalf("export: %d %q", code, out.String()[:min(80, out.Len())])
	}
}

func TestAdvisoriesHandler(t *testing.T) {
	path := filepath.Join(t.TempDir(), "advisories.json")
	h := advisoriesHandler(path)
	get := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/advisories", nil))
		return w
	}
	if w := get(); w.Code != 404 || !strings.Contains(w.Body.String(), "tyrin enrich") {
		t.Fatalf("no report: %d %s", w.Code, w.Body.String())
	}
	r := advisory.Report{Commit: "c1", OSV: map[string]time.Time{"Go": time.Unix(1, 0)}, Findings: []advisory.Finding{{Item: "Go_x"}}}
	if err := advisory.Write(path, r); err != nil {
		t.Fatal(err)
	}
	if w := get(); w.Code != 200 || !strings.Contains(w.Body.String(), `"commit":"c1"`) || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("report: %d %s", w.Code, w.Body.String())
	}
	// A new report is read again (its mtime moves).
	r.Commit = "c2"
	if err := advisory.Write(path, r); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	if w := get(); !strings.Contains(w.Body.String(), `"commit":"c2"`) {
		t.Fatalf("new report not read: %s", w.Body.String())
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	evenLater := later.Add(time.Minute)
	_ = os.Chtimes(path, evenLater, evenLater)
	if w := get(); w.Code != 500 {
		t.Fatalf("bad report: %d", w.Code)
	}
}

func TestHeadCommit(t *testing.T) {
	root := t.TempDir()
	if got := headCommit(root); got != "" {
		t.Fatalf("no .git: %q", got)
	}
	_ = os.MkdirAll(filepath.Join(root, ".git"), 0o750)
	_ = os.WriteFile(filepath.Join(root, ".git", "HEAD"), []byte("ref: refs/heads/develop\n"), 0o600)
	if got := headCommit(root); got != "" {
		t.Fatalf("a branch with no ref anywhere: %q", got)
	}
	cd := strings.Repeat("cd", 20)
	_ = os.WriteFile(filepath.Join(root, ".git", "packed-refs"), []byte("# pack-refs with: peeled\n"+cd+" refs/heads/develop\n"), 0o600)
	if got := headCommit(root); got != cd {
		t.Fatalf("a packed branch: %q", got)
	}
	ef := strings.Repeat("ef", 20)
	_ = os.MkdirAll(filepath.Join(root, ".git", "refs", "heads"), 0o750)
	_ = os.WriteFile(filepath.Join(root, ".git", "refs", "heads", "develop"), []byte(ef+"\n"), 0o600)
	if got := headCommit(root); got != ef {
		t.Fatalf("a branch's ref file: %q", got)
	}
	_ = os.WriteFile(filepath.Join(root, ".git", "HEAD"), []byte("ref: refs/heads/../../config\n"), 0o600)
	if got := headCommit(root); got != "" {
		t.Fatalf("a ref that climbs out: %q", got)
	}
	h := strings.Repeat("ab", 20)
	_ = os.WriteFile(filepath.Join(root, ".git", "HEAD"), []byte(h+"\n"), 0o600)
	if got := headCommit(root); got != h {
		t.Fatalf("detached: %q", got)
	}
}

func advisoryReport() advisory.Report {
	return advisory.Report{
		ScannedAt: time.Date(2026, 12, 22, 7, 15, 0, 0, time.UTC), Commit: strings.Repeat("ab", 20),
		OSV: map[string]time.Time{osv.EcoGo: time.Unix(1, 0)}, Components: 3,
		Findings: []advisory.Finding{{Item: "Go_github.com-gorilla-websocket", Finding: match.Finding{KEV: true, ID: "GO-2026-6278",
			Aliases: []string{"CVE-2026-11111"}, Ecosystem: osv.EcoGo, Package: "github.com/gorilla/websocket", Version: "1.5.3", FixedIn: "1.5.4", Source: "go.mod"}}},
	}
}

// /etc/unheaded/keys is 0711 root: the service may open its own key there and
// may not list the directory. Asking for a key must work in such a directory,
// or the service does not start on a host (review 2026-12-24, H1).
func TestLoadExportSignerInAnUnlistableDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root lists every directory")
	}
	dir := t.TempDir()
	k, err := mlsig.GenerateKey(mlsig.MLDSA87)
	if err != nil {
		t.Fatal(err)
	}
	good := filepath.Join(dir, "tyrin-export.key")
	pem, err := mlsig.MarshalPrivateKeyPEM(k)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(good, pem, 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o100); err != nil { // search, no read
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if _, err := os.ReadDir(dir); err == nil {
		t.Fatal("the directory can be listed: the test proves nothing")
	}
	if s, err := loadExportSigner(filepath.Join(dir, "absent.key")); err != nil || s != nil {
		t.Fatalf("no key file: signer %v, err %v; want neither", s, err)
	}
	if s, err := loadExportSigner(good); err != nil || s == nil {
		t.Fatalf("a key that is there: signer %v, err %v", s, err)
	}
}

// The export key is read from a file on the host and nowhere else. No file:
// no signer, and the service still starts. A file others can read, or one
// that is not a key, stops the start.
func TestLoadExportSigner(t *testing.T) {
	dir := t.TempDir()
	if s, err := loadExportSigner(filepath.Join(dir, "absent.key")); err != nil || s != nil {
		t.Fatalf("no key file: signer %v, err %v; want neither", s, err)
	}
	priv, err := mlsig.GenerateKey(mlsig.MLDSA87)
	if err != nil {
		t.Fatal(err)
	}
	pem, err := mlsig.MarshalPrivateKeyPEM(priv)
	if err != nil {
		t.Fatal(err)
	}
	good := filepath.Join(dir, "tyrin-export.key")
	if err := os.WriteFile(good, pem, 0o400); err != nil {
		t.Fatal(err)
	}
	s, err := loadExportSigner(good)
	if err != nil || s == nil {
		t.Fatalf("a good key: %v %v", s, err)
	}
	if !bytes.Equal(s.PublicKey(), priv.Public().Bytes()) {
		t.Fatal("the signer is not the file's key")
	}
	// The key's age is published under the purpose its signatures are
	// counted under (evidence), so the crypto rules can pair the two.
	var m bytes.Buffer
	if err := metrics.DefaultRegistry.Gather(&m); err != nil {
		t.Fatal(err)
	}
	aged := false
	for _, l := range strings.Split(m.String(), "\n") {
		if strings.HasPrefix(l, "unheaded_key_created_seconds{") && strings.Contains(l, `purpose="evidence"`) && strings.Contains(l, `alg="ml-dsa-87"`) {
			aged = true
		}
	}
	if !aged {
		t.Fatal(`no unheaded_key_created_seconds{purpose="evidence",alg="ml-dsa-87"} after the export key was loaded`)
	}
	open := filepath.Join(dir, "open.key")
	if err := os.WriteFile(open, pem, 0o644); err != nil { // the test's point: a key file others can read
		t.Fatal(err)
	}
	if _, err := loadExportSigner(open); err == nil {
		t.Fatal("a key file group and others can read is accepted")
	}
	junk := filepath.Join(dir, "junk.key")
	_ = os.WriteFile(junk, []byte("not a key"), 0o400)
	if _, err := loadExportSigner(junk); err == nil {
		t.Fatal("a file that is no key is accepted")
	}
}

func TestVEXHandlers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "advisories.json")
	priv, err := mlsig.GenerateKey(mlsig.MLDSA87)
	if err != nil {
		t.Fatal(err)
	}
	sg, err := gungnir.NewSignerWithID(priv)
	if err != nil {
		t.Fatal(err)
	}
	v := newVEXServer(path, sg)
	get := func(v *vexServer, signedDoc bool) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		if signedDoc {
			v.signed(w, httptest.NewRequest("GET", "/api/v1/vex.signed", nil))
		} else {
			v.plain(w, httptest.NewRequest("GET", "/api/v1/vex", nil))
		}
		return w
	}
	for _, sd := range []bool{false, true} {
		if w := get(v, sd); w.Code != 404 || !strings.Contains(w.Body.String(), "tyrin enrich") {
			t.Fatalf("no report (signed=%v): %d %s", sd, w.Code, w.Body.String())
		}
	}
	if err := advisory.Write(path, advisoryReport()); err != nil {
		t.Fatal(err)
	}
	w := get(v, false)
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/vnd.cyclonedx+json") || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("vex: %d %q %q", w.Code, w.Header().Get("Content-Type"), w.Header().Get("Cache-Control"))
	}
	doc := w.Body.Bytes()
	if err := vex.Validate(doc); err != nil {
		t.Fatalf("the served VEX does not validate: %v", err)
	}
	if !bytes.Contains(doc, []byte("GO-2026-6278")) || !bytes.Contains(doc, []byte("pkg:golang/github.com/gorilla/websocket@v1.5.3")) {
		t.Fatalf("vex = %s", doc)
	}
	// The signed form carries exactly that document and verifies.
	ws := get(v, true)
	if ws.Code != 200 {
		t.Fatalf("vex.signed: %d %s", ws.Code, ws.Body.String())
	}
	payload, info, err := signed.Open(ws.Body.Bytes(), priv.Public(), signed.PurposeVEX)
	if err != nil || !bytes.Equal(payload, doc) || info.Algorithm != "ml-dsa-87" {
		t.Fatalf("signed VEX: %v, same document=%v, %+v", err, bytes.Equal(payload, doc), info)
	}
	if _, _, err := signed.Open(ws.Body.Bytes(), priv.Public(), signed.PurposeVerdicts); err == nil {
		t.Fatal("the signed VEX opens as a verdict set")
	}
	if bytes.Contains(ws.Body.Bytes(), []byte(base64.StdEncoding.EncodeToString(priv.Seed()))) {
		t.Fatal("the signed VEX holds the private seed")
	}
	// Asked again with the report unchanged: the same bytes, signed once.
	if again := get(v, true); !bytes.Equal(again.Body.Bytes(), ws.Body.Bytes()) {
		t.Fatal("the same report was signed twice")
	}
	// A new report is read again (its mtime moves).
	r := advisoryReport()
	r.Findings[0].ID = "GO-2026-9999"
	if err := advisory.Write(path, r); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Minute)
	_ = os.Chtimes(path, later, later)
	if w := get(v, false); !bytes.Contains(w.Body.Bytes(), []byte("GO-2026-9999")) {
		t.Fatalf("new report not read: %s", w.Body.String())
	}
	if w := get(v, true); w.Code != 200 || bytes.Equal(w.Body.Bytes(), ws.Body.Bytes()) {
		t.Fatal("the signed VEX did not follow the new report")
	}
	// A host with no export key serves the document and says why not the
	// signed one.
	bare := newVEXServer(path, nil)
	if w := get(bare, false); w.Code != 200 {
		t.Fatalf("vex without a key: %d", w.Code)
	}
	if w := get(bare, true); w.Code != 503 || !strings.Contains(w.Body.String(), "TYRIN_EXPORT_KEY_FILE") {
		t.Fatalf("vex.signed without a key: %d %s", w.Code, w.Body.String())
	}
	// A report that does not read is an error, not an empty VEX.
	_ = os.WriteFile(path, []byte("{"), 0o600)
	evenLater := later.Add(time.Minute)
	_ = os.Chtimes(path, evenLater, evenLater)
	if w := get(v, false); w.Code != 500 {
		t.Fatalf("bad report: %d", w.Code)
	}
}

func TestVEXCommand(t *testing.T) {
	dir := t.TempDir()
	report := filepath.Join(dir, "advisories.json")
	var out, errb bytes.Buffer
	if code := run([]string{"vex", "-advisories", report}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "tyrin:") {
		t.Fatalf("no report: code %d, stderr %q", code, errb.String())
	}
	if err := advisory.Write(report, advisoryReport()); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code := run([]string{"vex", "-advisories", report}, &out, &errb); code != 0 {
		t.Fatalf("vex: code %d, stderr %q", code, errb.String())
	}
	if err := vex.Validate(bytes.TrimSpace(out.Bytes())); err != nil || !bytes.Contains(out.Bytes(), []byte("GO-2026-6278")) {
		t.Fatalf("vex printed %q (%v)", out.String(), err)
	}
	file := filepath.Join(dir, "vex.cdx.json")
	out.Reset()
	if code := run([]string{"vex", "-advisories", report, "-out", file}, &out, &errb); code != 0 {
		t.Fatalf("vex -out: %d %q", code, errb.String())
	}
	b, err := os.ReadFile(file)
	if err != nil || vex.Validate(bytes.TrimSpace(b)) != nil || !strings.Contains(out.String(), "1 advisories") {
		t.Fatalf("vex -out wrote %q (%v), said %q", b, err, out.String())
	}
}

// The three routes fed by the enrichment report are mounted, GET only, and
// none of them is one of the page's open files.
func TestAdvisoryRoutesAreMounted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "advisories.json")
	if err := advisory.Write(path, advisoryReport()); err != nil {
		t.Fatal(err)
	}
	priv, err := mlsig.GenerateKey(mlsig.MLDSA87)
	if err != nil {
		t.Fatal(err)
	}
	sg, err := gungnir.NewSignerWithID(priv)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerAdvisories(mux, path, sg)
	for _, p := range []string{"/api/v1/advisories", "/api/v1/vex", "/api/v1/vex.signed"} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", p, nil))
		if w.Code != 200 {
			t.Errorf("GET %s: %d", p, w.Code)
		}
		w = httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", p, strings.NewReader("{}")))
		if w.Code != http.StatusMethodNotAllowed {
			t.Errorf("POST %s: %d, want 405", p, w.Code)
		}
		if isShell(httptest.NewRequest("GET", p, nil)) {
			t.Errorf("%s is served before auth", p)
		}
	}
}

// tyrin vex -out writes beside the file and renames: a second run replaces
// the first, and nothing else is left in the directory.
func TestWriteVEXToAFile(t *testing.T) {
	dir := t.TempDir()
	report := filepath.Join(dir, "in", "advisories.json")
	if err := os.Mkdir(filepath.Dir(report), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := advisory.Write(report, advisoryReport()); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(dir, "out")
	if err := os.Mkdir(outDir, 0o700); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(outDir, "vex.cdx.json")
	if err := os.WriteFile(out, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	var said bytes.Buffer
	if err := writeVEX(&said, report, out); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte(`"CycloneDX"`)) || !strings.Contains(said.String(), out) {
		t.Fatalf("wrote %.80q, said %q", b, said.String())
	}
	left, err := os.ReadDir(outDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 1 {
		t.Fatalf("%d files in the directory, want the document alone: %v", len(left), left)
	}
	if err := writeVEX(&said, report, filepath.Join(dir, "absent", "x.json")); err == nil {
		t.Fatal("a directory that is not there was accepted")
	}
}
