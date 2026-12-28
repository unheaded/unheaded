// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package zhenapproval

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/crypto/mlsig"
	"unheaded/pkg/crypto/mlsig/mlsigtest"

	"unheaded/pkg/gungnir"
)

var now = time.Date(2026, 11, 24, 9, 0, 0, 0, time.UTC)

func keypair(t testing.TB, b byte) (*gungnir.Signer, *mlsig.PublicKey) {
	t.Helper()
	priv := mlsigtest.SeedKey(t, b)
	s, err := gungnir.NewSignerWithID(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s, priv.Public()
}

func mustSign(t testing.TB, s *gungnir.Signer, a Approval) []byte {
	t.Helper()
	sig, err := Sign(s, a)
	if err != nil {
		t.Fatal(err)
	}
	return sig
}

func sample() Approval {
	return Approval{ID: "0123456789abcdef", SourceService: "zhen-agentd", EmittedBy: "llama/m", ProjectRoot: "/var/zhen/projects/default",
		Tool: "write_file", CallSHA256: strings.Repeat("ab", 32), ApprovedBy: "stevie@west", SignedAt: now, Deployment: "kingdom-test-01"}
}

func TestSignVerify(t *testing.T) {
	s, pub := keypair(t, 1)
	a := sample()
	sig, err := Sign(s, a)
	if err != nil {
		t.Fatal(err)
	}
	if err := Verify(pub, a, sig, now.Add(time.Minute), 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	_, other := keypair(t, 2)
	if err := Verify(other, a, sig, now, 10*time.Minute); !errors.Is(err, ErrSignature) {
		t.Fatalf("another key: %v", err)
	}
}

// Every field is bound: changing any one of them breaks the signature.
func TestEveryFieldIsBound(t *testing.T) {
	s, pub := keypair(t, 1)
	sig, err := Sign(s, sample())
	if err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*Approval){
		"id":      func(a *Approval) { a.ID = "fedcba9876543210" },
		"source":  func(a *Approval) { a.SourceService = "zhen-claude" },
		"emitter": func(a *Approval) { a.EmittedBy = "llama/n" },
		"root":    func(a *Approval) { a.ProjectRoot = "/" },
		"tool":    func(a *Approval) { a.Tool = "patch_file" },
		"hash":    func(a *Approval) { a.CallSHA256 = strings.Repeat("ac", 32) },
		"by":      func(a *Approval) { a.ApprovedBy = "mallory@west" },
		"time":    func(a *Approval) { a.SignedAt = a.SignedAt.Add(time.Microsecond) },
	} {
		a := sample()
		edit(&a)
		if err := Verify(pub, a, sig, now.Add(time.Minute), 10*time.Minute); !errors.Is(err, ErrSignature) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Moving a byte from one field to its neighbour is not the same message.
	a, b := sample(), sample()
	a.EmittedBy, a.ProjectRoot = "x/", "y"
	b.EmittedBy, b.ProjectRoot = "x", "/y"
	if bytes.Equal(a.message(), b.message()) {
		t.Fatal("two approvals encode alike")
	}
}

func TestFreshness(t *testing.T) {
	s, pub := keypair(t, 1)
	a := sample()
	sig := mustSign(t, s, a)
	for name, c := range map[string]struct {
		at time.Time
		ok bool
	}{
		"at once":    {now, true},
		"last":       {now.Add(10 * time.Minute), true},
		"late":       {now.Add(10*time.Minute + time.Microsecond), false},
		"skew":       {now.Add(-maxSkew), true},
		"the future": {now.Add(-maxSkew - time.Microsecond), false},
	} {
		if err := Verify(pub, a, sig, c.at, 10*time.Minute); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		} else if !c.ok && !errors.Is(err, ErrStale) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := Verify(pub, a, sig, now, 0); err == nil {
		t.Error("a zero maximum age accepts nothing")
	}
}

func TestRefuses(t *testing.T) {
	s, pub := keypair(t, 1)
	if _, err := Sign(nil, sample()); err == nil {
		t.Error("no signer")
	}
	a := sample()
	sig := mustSign(t, s, a)
	for name, f := range map[string]func() error{
		"no key":       func() error { return Verify(nil, a, sig, now, time.Minute) },
		"no signature": func() error { return Verify(pub, a, nil, now, time.Minute) },
		"short":        func() error { return Verify(pub, a, sig[:10], now, time.Minute) },
		"long":         func() error { return Verify(pub, a, append(bytes.Clone(sig), 0), now, time.Minute) },
		"flipped":      func() error { x := bytes.Clone(sig); x[7] ^= 1; return Verify(pub, a, x, now, time.Minute) },
	} {
		if f() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for name, edit := range map[string]func(*Approval){
		"id":        func(a *Approval) { a.ID = "x" },
		"tool":      func(a *Approval) { a.Tool = "runbook_execute" },
		"kanban":    func(a *Approval) { a.Tool = "kanban_create" },
		"teach":     func(a *Approval) { a.Tool = "teach_write" },
		"hash":      func(a *Approval) { a.CallSHA256 = "zz" },
		"upper":     func(a *Approval) { a.CallSHA256 = strings.Repeat("AB", 32) },
		"root":      func(a *Approval) { a.ProjectRoot = "relative" },
		"unclean":   func(a *Approval) { a.ProjectRoot = "/var/zhen/../../etc" },
		"source":    func(a *Approval) { a.SourceService = "" },
		"by":        func(a *Approval) { a.ApprovedBy = "" },
		"zero time": func(a *Approval) { a.SignedAt = time.Time{} },
		"nanos":     func(a *Approval) { a.SignedAt = a.SignedAt.Add(time.Nanosecond) },
		"long":      func(a *Approval) { a.EmittedBy = strings.Repeat("x", 300) },
	} {
		a := sample()
		edit(&a)
		if _, err := Sign(s, a); err == nil {
			t.Errorf("%s: signed", name)
		}
	}
}

func TestLoadApproverKey(t *testing.T) {
	_, pub := keypair(t, 1)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "approver.pub")
	if err := os.WriteFile(p, pub.Bytes(), 0o444); err != nil {
		t.Fatal(err)
	}
	uid := os.Getuid()
	if _, err := loadApproverKey(p, uid, uid+1); err != nil {
		t.Fatalf("owned by the trusted uid, read by another: %v", err)
	}
	if _, err := loadApproverKey(p, uid+1, uid+2); err == nil {
		t.Error("owned by someone else")
	}
	// The process must not be able to replace the key it trusts.
	if _, err := loadApproverKey(p, uid, uid); err == nil {
		t.Error("owned by the process itself")
	}
	for name, mode := range map[string]os.FileMode{"group": 0o464, "others": 0o446} {
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := loadApproverKey(p, uid, uid+1); err == nil {
			t.Errorf("writable by %s", name)
		}
	}
	_ = os.Chmod(p, 0o444)
	if err := os.Symlink(p, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := loadApproverKey(filepath.Join(dir, "link"), uid, uid+1); err == nil {
		t.Error("a symlink")
	}
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := loadApproverKey(p, uid, uid+1); err == nil {
		t.Error("in a directory others can write")
	}
	_ = os.Chmod(dir, 0o755)
	if err := os.WriteFile(filepath.Join(dir, "short"), []byte("x"), 0o444); err != nil {
		t.Fatal(err)
	}
	if _, err := loadApproverKey(filepath.Join(dir, "short"), uid, uid+1); err == nil {
		t.Error("not a key")
	}
	if _, err := LoadApproverKey(filepath.Join(dir, "absent")); err == nil {
		t.Error("absent")
	}
}

func FuzzVerify(f *testing.F) {
	s, pub := keypair(f, 1)
	a := sample()
	sig := mustSign(f, s, a)
	f.Add(a.ID, a.EmittedBy, a.ProjectRoot, a.Tool, a.CallSHA256, sig)
	f.Fuzz(func(t *testing.T, id, em, root, tool, sum string, g []byte) {
		b := a
		b.ID, b.EmittedBy, b.ProjectRoot, b.Tool, b.CallSHA256 = id, em, root, tool, sum
		if Verify(pub, b, g, now, time.Minute) == nil && (b != a) {
			t.Fatalf("accepted %+v", b)
		}
	})
}

// Review 2026-12-02, L2: an approval names its deployment, and one signed
// for another deployment does not verify here.
func TestApprovalBindsTheDeployment(t *testing.T) {
	s, pub := keypair(t, 1)
	a := sample()
	sig := mustSign(t, s, a)
	b := a
	b.Deployment = "kingdom-other-02"
	if err := Verify(pub, b, sig, now, time.Minute); err == nil {
		t.Fatal("verified for another deployment")
	}
	for _, bad := range []string{"", "short", "has space here", "../../etc", strings.Repeat("a", 65)} {
		c := a
		c.Deployment = bad
		if _, err := Sign(s, c); err == nil {
			t.Errorf("%q signed", bad)
		}
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "deployment")
	if err := os.WriteFile(p, []byte("kingdom-west-01\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	uid := os.Getuid()
	if d, err := loadDeployment(p, uid, uid+1); err != nil || d != "kingdom-west-01" {
		t.Fatalf("%q %v", d, err)
	}
	if _, err := loadDeployment(p, uid, uid); err == nil {
		t.Fatal("the process's own file")
	}
	if _, err := loadDeployment(filepath.Join(dir, "absent"), uid, uid+1); err == nil {
		t.Fatal("a missing file")
	}
}

// Review 2026-12-02, L5: a directory above the key that someone else can
// write lets them rename it away and put their own key in its place.
func TestTrustedAncestors(t *testing.T) {
	_, pub := keypair(t, 1)
	base := t.TempDir() // under /tmp: sticky, so others cannot rename it
	if err := os.Chmod(base, 0o755); err != nil {
		t.Fatal(err)
	}
	mid := filepath.Join(base, "mid")
	dir := filepath.Join(mid, "zhen")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(mid, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "approver.pub")
	if err := os.WriteFile(p, pub.Bytes(), 0o444); err != nil {
		t.Fatal(err)
	}
	uid := os.Getuid()
	if _, err := loadApproverKey(p, uid, uid+1); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(mid, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := loadApproverKey(p, uid, uid+1); err == nil {
		t.Fatal("an ancestor anyone can write is trusted")
	}
	// Sticky, as /tmp is: an entry cannot be renamed by another account.
	if err := os.Chmod(mid, 0o777|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	if _, err := loadApproverKey(p, uid, uid+1); err != nil {
		t.Fatalf("a sticky ancestor: %v", err)
	}
	// Not only the nearest one is looked at.
	if err := os.Chmod(mid, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(base, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := loadApproverKey(p, uid, uid+1); err == nil {
		t.Fatal("an ancestor further up that anyone can write is trusted")
	}
}

// Verify holds the rules of an approval itself: a true signature over a call
// that no daemon runs approves nothing.
func TestVerifyRefusesASignedBadApproval(t *testing.T) {
	s, pub := keypair(t, 1)
	for name, edit := range map[string]func(*Approval){
		"tool":       func(a *Approval) { a.Tool = "runbook_execute" },
		"root":       func(a *Approval) { a.ProjectRoot = "/var/zhen/../../etc" },
		"deployment": func(a *Approval) { a.Deployment = "" },
		"by":         func(a *Approval) { a.ApprovedBy = "" },
	} {
		a := sample()
		edit(&a)
		sig, err := s.SignEvidenceDetached(a.message(), Purpose)
		if err != nil {
			t.Fatal(err)
		}
		if err := Verify(pub, a, sig, now, time.Minute); err == nil {
			t.Errorf("%s: verified", name)
		}
		if _, err := a.DeviceMessage(); err == nil {
			t.Errorf("%s: given to a security key to sign", name)
		}
	}
}

func TestLoadDeploymentRefusesABadName(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	uid := os.Getuid()
	for name, text := range map[string]string{"empty": "", "short": "short", "two": "kingdom-west-01\nkingdom-east-01\n",
		"path": "../../etc/kingdom", "long": "kingdom-west-01" + strings.Repeat("\n", 128)} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0o444); err != nil {
			t.Fatal(err)
		}
		if d, err := loadDeployment(p, uid, uid+1); err == nil {
			t.Errorf("%s: %q", name, d)
		}
	}
}
