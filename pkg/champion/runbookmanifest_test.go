// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2025-2026 Stevie Bellis. All rights reserved.

package champion

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/gungnir"
)

// rbRoot builds a project root with one runbook (runbooks/<name>.yaml), a
// manifest, and a fake scripts/run-runbook.py that prints the file it was
// handed and that file's content, so a test can see what actually ran.
func rbRoot(t *testing.T, name, body string, manifest func(sum string) string) (*Champion, *mockStore, string) {
	t.Helper()
	root := t.TempDir()
	p := filepath.Join(root, "runbooks", name+".yaml")
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(body))
	if manifest != nil {
		m := manifest(hex.EncodeToString(sum[:]))
		if err := os.WriteFile(filepath.Join(root, "runbooks", RunbookManifestFile), []byte(m), 0o600); err != nil {
			t.Fatal(err)
		}
		sealManifest(t, []byte(m), filepath.Join(root, "runbooks"))
	}
	if err := os.MkdirAll(filepath.Join(root, "scripts"), 0o750); err != nil {
		t.Fatal(err)
	}
	fake := "import sys\np = sys.argv[-1]\nprint('RAN', p)\nprint(open(p).read(), end='')\n"
	if err := os.WriteFile(filepath.Join(root, "scripts", "run-runbook.py"), []byte(fake), 0o600); err != nil {
		t.Fatal(err)
	}
	store := &mockStore{}
	c, err := New(Config{ProjectRoot: root}, store)
	if err != nil {
		t.Fatal(err)
	}
	return c, store, p
}

// sealManifest seals m with a fresh key and points the Champion at its public
// half, outside the root, in a directory only its owner writes, as a host's
// /etc/unheaded/zhen is.
func sealManifest(t *testing.T, m []byte, runbooksDir string) {
	t.Helper()
	key := gungnir.GenerateDevKey()
	seal, err := SealRunbookManifest(m, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runbooksDir, RunbookManifestFile+RunbookSealSuffix), seal, 0o600); err != nil {
		t.Fatal(err)
	}
	keyDir := t.TempDir()
	if err := os.Chmod(keyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	pubPath := filepath.Join(keyDir, "runbook-manifest.pub")
	if err := os.WriteFile(pubPath, key.Public().Bytes(), 0o444); err != nil {
		t.Fatal(err)
	}
	t.Setenv(RunbookManifestKeyEnv, pubPath)
}

func entry(name string) func(string) string {
	return func(sum string) string { return sum + "  " + name + ".yaml\n" }
}

// safeRunbook is approved: nothing else runs live (runbookapproval.go).
const safeRunbook = `apiVersion: runbook/v1
kind: Runbook
metadata:
  name: safe
  status: approved
  approved_by: stevie
  approved_at: "2026-11-18"
steps:
  - name: look
    action: shell
    command: echo hello
`

func needPython(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
}

func TestRunbookExecute_HashMismatchRefused(t *testing.T) {
	c, store, _ := rbRoot(t, "infra/safe", safeRunbook, func(string) string {
		other := sha256.Sum256([]byte("a different body"))
		return hex.EncodeToString(other[:]) + "  infra/safe.yaml\n"
	})
	_, err := c.RunbookExecute(context.Background(), "infra/safe", false)
	if !errors.Is(err, ErrRunbookUnapproved) {
		t.Fatalf("err = %v, want ErrRunbookUnapproved", err)
	}
	if got := store.actions[len(store.actions)-1].Status; got != "denied" {
		t.Errorf("action status = %q, want denied", got)
	}
}

func TestRunbookExecute_NotInManifestRefused(t *testing.T) {
	c, _, _ := rbRoot(t, "infra/safe", safeRunbook, func(sum string) string {
		return sum + "  infra/other.yaml\n"
	})
	if _, err := c.RunbookExecute(context.Background(), "infra/safe", false); !errors.Is(err, ErrRunbookUnapproved) {
		t.Fatalf("err = %v, want ErrRunbookUnapproved", err)
	}
}

func TestRunbookExecute_MissingManifestRefused(t *testing.T) {
	c, _, _ := rbRoot(t, "infra/safe", safeRunbook, nil)
	if _, err := c.RunbookExecute(context.Background(), "infra/safe", false); !errors.Is(err, ErrRunbookUnapproved) {
		t.Fatalf("err = %v, want ErrRunbookUnapproved", err)
	}
}

func TestRunbookExecute_DryRunIgnoresManifest(t *testing.T) {
	needPython(t)
	c, _, p := rbRoot(t, "infra/safe", safeRunbook, nil)
	res, err := c.RunbookExecute(context.Background(), "infra/safe", true)
	if err != nil {
		t.Fatalf("dry run refused: %v", err)
	}
	if !strings.Contains(res.Output, "RAN "+p) {
		t.Errorf("dry run should read the runbook in place; output %q", res.Output)
	}
}

// A runbook name that is a symlink out of runbooks/ is refused before
// anything runs, dry run included (found porting the MCP server's tests,
// S-CHAMPION-HARDENING Step 199; RunbookShow already refused it).
func TestRunbookExecute_SymlinkOutOfRunbooksRefused(t *testing.T) {
	needPython(t)
	c, store, p := rbRoot(t, "infra/safe", safeRunbook, nil)
	outside := filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(p))), "evil.yaml")
	if err := os.WriteFile(outside, []byte(safeRunbook), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(filepath.Dir(p), "linked.yaml")); err != nil {
		t.Fatal(err)
	}
	for _, dry := range []bool{true, false} {
		res, err := c.RunbookExecute(context.Background(), "infra/linked", dry)
		if err == nil || !strings.Contains(err.Error(), "outside runbooks/") {
			t.Fatalf("dry=%v: err = %v, res = %+v; want refused as outside runbooks/", dry, err, res)
		}
		if got := store.actions[len(store.actions)-1].Status; got != "denied" {
			t.Errorf("dry=%v: action status = %q, want denied", dry, got)
		}
	}
}

func TestRunbookExecute_ExecutesTheVerifiedCopy(t *testing.T) {
	needPython(t)
	c, _, p := rbRoot(t, "infra/safe", safeRunbook, entry("infra/safe"))
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	res, err := c.RunbookExecute(context.Background(), "infra/safe", false)
	if err != nil {
		t.Fatalf("verified runbook refused: %v", err)
	}
	if left, err := os.ReadDir(tmp); err != nil || len(left) != 0 {
		t.Errorf("the run left its copy behind: %v %v", left, err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("exit %d: %s", res.ExitCode, res.Output)
	}
	// The subprocess reads a private copy of the bytes that were hashed,
	// not the path a writer could swap after the check.
	if strings.Contains(res.Output, "RAN "+p) || !strings.Contains(res.Output, "RAN ") {
		t.Errorf("expected a private verified copy, output %q", res.Output)
	}
	if !strings.HasSuffix(res.Output, safeRunbook) {
		t.Errorf("executed content differs from the verified body: %q", res.Output)
	}
}

// run-runbook.py names its progress events (runbooks.progress, Kanban's
// step k/n) by RUNBOOK_REF: a live run executes a private copy whose path
// says nothing about which runbook it is (S-CHAMPION-HARDENING Step 224).
func TestRunbookExecute_PassesRunbookRef(t *testing.T) {
	needPython(t)
	for _, dry := range []bool{true, false} {
		c, _, p := rbRoot(t, "infra/safe", safeRunbook, entry("infra/safe"))
		fake := "import os\nprint('REF=' + os.environ.get('RUNBOOK_REF', '<unset>'))\n"
		script := filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(p))), "scripts", "run-runbook.py")
		if err := os.WriteFile(script, []byte(fake), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("RUNBOOK_REF", "stale/from-parent")
		res, err := c.RunbookExecute(context.Background(), "infra/safe", dry)
		if err != nil {
			t.Fatalf("dry=%v: %v", dry, err)
		}
		if !strings.Contains(res.Output, "REF=infra/safe\n") {
			t.Errorf("dry=%v: output %q, want REF=infra/safe", dry, res.Output)
		}
	}
}

const destructiveRunbook = `apiVersion: runbook/v1
kind: Runbook
metadata:
  name: wipe-scratch
%s
steps:
  - name: clear
    command: rm -rf /tmp/scratch
`

func TestRunbookExecute_DestructiveUnapprovedRefused(t *testing.T) {
	for _, status := range []string{"", "  status: draft\n  approved_by: \"\"", "  status: approved\n  approved_by: \"\""} {
		body := strings.Replace(destructiveRunbook, "%s\n", status+"\n", 1)
		c, store, _ := rbRoot(t, "data/wipe", body, entry("data/wipe"))
		_, err := c.RunbookExecute(context.Background(), "data/wipe", false)
		if !errors.Is(err, ErrRunbookDestructive) || !errors.Is(err, ErrRunbookStatusNotApproved) {
			t.Fatalf("status %q: err = %v, want ErrRunbookStatusNotApproved and ErrRunbookDestructive", status, err)
		}
		if !strings.Contains(err.Error(), `steps/clear: "rm -rf"`) {
			t.Errorf("status %q: %q does not name the destructive command", status, err)
		}
		if got := store.actions[len(store.actions)-1]; got.Status != "denied" {
			t.Errorf("status %q: action %+v, want denied", status, got)
		}
	}
}

func TestRunbookExecute_DestructiveApprovedRuns(t *testing.T) {
	needPython(t)
	body := strings.Replace(destructiveRunbook, "%s\n", "  status: approved\n  approved_by: stevie\n  approved_at: \"2026-11-18\"\n", 1)
	c, _, _ := rbRoot(t, "data/wipe", body, entry("data/wipe"))
	if _, err := c.RunbookExecute(context.Background(), "data/wipe", false); err != nil {
		t.Fatalf("approved runbook refused: %v", err)
	}
}

func TestScanRunbook_ExecutableFieldsOnly(t *testing.T) {
	t.Parallel()
	body := `metadata: {name: x}
notes: "never reboot west by hand"
steps:
  - name: manual-only
    action: manual
    command: sudo reboot
  - name: default-shell
    command: echo ok
    verify: "test -f /x"
  - name: verify-hit
    action: shell
    command: echo ok
    verify: "dd if=/dev/zero of=/dev/sda"
rollback:
  steps:
    - name: undo
      command: git reset --hard HEAD~1
verification:
  - name: check
    action: shell
    command: shred -u key
`
	hits, err := scanRunbook([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(hits, "|")
	for _, want := range []string{"verify-hit", "rollback/undo", "verification/check"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing hit %q in %q", want, got)
		}
	}
	for _, not := range []string{"manual-only", "default-shell", "notes"} {
		if strings.Contains(got, not) {
			t.Errorf("unexpected hit %q in %q", not, got)
		}
	}
}

func TestScanRunbook_RollbackList(t *testing.T) {
	t.Parallel()
	hits, err := scanRunbook([]byte("rollback:\n  - name: r\n    command: kill -9 1\n"))
	if err != nil || len(hits) != 1 || !strings.Contains(hits[0], "rollback/r") {
		t.Errorf("hits = %q, err = %v", hits, err)
	}
}

func TestScanRunbook_BadYAML(t *testing.T) {
	t.Parallel()
	if _, err := scanRunbook([]byte("steps: [unclosed")); err == nil {
		t.Error("malformed YAML scanned clean")
	}
}

func TestParseRunbookManifest(t *testing.T) {
	t.Parallel()
	sum := sha256.Sum256([]byte("x"))
	h := hex.EncodeToString(sum[:])
	m, err := parseRunbookManifest([]byte("# comment\n\n" + h + "  infra/a.yaml\n" + h + " *data/b.yaml\n"))
	if err != nil {
		t.Fatal(err)
	}
	if m["infra/a.yaml"] != h || m["data/b.yaml"] != h {
		t.Errorf("parsed %v", m)
	}
	for _, bad := range []string{
		"nothex  a.yaml\n",
		h[:10] + "  a.yaml\n",
		h + "\n",
		h + "  /abs/a.yaml\n",
		h + "  ../a.yaml\n",
		h + "  a.yaml\n" + h + "  a.yaml\n",
	} {
		if _, err := parseRunbookManifest([]byte(bad)); err == nil {
			t.Errorf("accepted bad manifest %q", bad)
		}
	}
}

// The committed manifest covers exactly the committed runbooks with their
// current bytes (the CI freshness check, scripts/runbook-manifest.sh
// --check, runs the same comparison in shell).
func TestCommittedManifest_IsFresh(t *testing.T) {
	t.Parallel()
	dir := filepath.Join("..", "..", "runbooks")
	raw, err := os.ReadFile(filepath.Join(dir, RunbookManifestFile))
	if err != nil {
		t.Fatalf("read manifest: %v (run scripts/runbook-manifest.sh --write)", err)
	}
	m, err := parseRunbookManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	err = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(p) != ".yaml" {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		if m[filepath.ToSlash(rel)] != hex.EncodeToString(sum[:]) {
			t.Errorf("%s: not in the manifest or stale", rel)
		}
		seen++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen != len(m) {
		t.Errorf("manifest has %d entries, runbooks/ has %d yaml files", len(m), seen)
	}
}

// L7: the scan reads every command run-runbook.py runs, the checks included.
func TestScanRunbook_ReadsPreconditionsAndChecks(t *testing.T) {
	for name, body := range map[string]string{
		"precondition": "preconditions:\n  - check: rm -rf /srv/x\n    description: d\nsteps: []\n",
		// The runner reads no action on a precondition: it runs the check.
		"manual precondition": "preconditions:\n  - check: rm -rf /srv/x\n    action: manual\nsteps: []\n",
		"verification":        "steps: []\nverification:\n  - name: v\n    check: rm -rf /srv/x\n",
	} {
		hits, err := scanRunbook([]byte(body))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(hits) != 1 {
			t.Errorf("%s: hits = %v", name, hits)
		}
	}
	// A manual verification is printed, never run.
	hits, err := scanRunbook([]byte("steps: []\nverification:\n  - name: v\n    action: manual\n    check: rm -rf /srv/x\n"))
	if err != nil || len(hits) != 0 {
		t.Errorf("manual check: %v %v", hits, err)
	}
}

// Every runbook on the committed manifest reads as runbook/v1 for the
// strict reader, so approving one cannot run into ErrRunbookMalformed; and
// every committed runbook that is approved passes all the checks a live run
// makes on its content, against the committed manifest.
func TestCommittedRunbooks_ReadAsRunbookV1AndTheApprovedOnesPass(t *testing.T) {
	root := filepath.Join("..", "..", "runbooks")
	raw, err := os.ReadFile(filepath.Join(root, RunbookManifestFile))
	if err != nil {
		t.Fatalf("no manifest: %v", err)
	}
	manifest, err := parseRunbookManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest) < 50 {
		t.Fatalf("%d runbooks on the manifest: wrong file?", len(manifest))
	}
	tree := os.DirFS(root)
	passed := 0
	for name := range manifest {
		body, err := fs.ReadFile(tree, name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := scanRunbook(body); err != nil {
			t.Errorf("%s does not read as runbook/v1: %v", name, err)
		}
		approved := RunbookApproval(name, body, time.Now()) == nil
		err = judgeRunbookBytes(name, body, manifest, time.Now())
		switch {
		case approved && err != nil:
			t.Errorf("%s is approved and listed, and a live run would refuse it: %v", name, err)
		case !approved && !errors.Is(err, ErrRunbookStatusNotApproved):
			t.Errorf("%s is not approved, and the refusal is %v", name, err)
		case approved:
			passed++
		}
	}
	if passed != len(committedApproved) {
		t.Errorf("%d committed runbooks pass a live run's content checks, want the %d of committedApproved", passed, len(committedApproved))
	}
}
