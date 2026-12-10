// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package zhenapproval is an approval a person signed (M-218.5). Every
// service of Zhen's logs in to the Well as app_zhen, and any of them can set
// a queued call to approved, so the row alone proves nothing about who
// approved it. Where a daemon runs approved calls by itself, the approval is
// an ML-DSA-65 signature under a key only the approver holds, over
// everything that decides what will happen: the row's id, its root, tool,
// hash, emitter, the approver's name and the time.
package zhenapproval

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"

	"unheaded/pkg/gungnir"
)

// Purpose separates these signatures from every other use of a key. v2: the
// deployment is signed too (review 2026-12-02, L2); a v1 signature never
// verifies as v2.
const Purpose = "zhen-approval-v2"

// DefaultDeployment names this Kingdom, root's: an approval signed for one
// deployment is refused by every other (review 2026-12-02, L2).
const DefaultDeployment = "/etc/unheaded/zhen/deployment"

// maxSkew is how far in the future a signature's time may lie: both clocks
// are one host's.
const maxSkew = 5 * time.Second

// Errors of Verify.
var (
	ErrSignature = errors.New("the approval's signature does not verify")
	ErrStale     = errors.New("the approval is too old, or from the future")
)

var (
	idRE         = regexp.MustCompile(`^[0-9a-f]{16}$`)
	deploymentRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{7,63}$`)
	sumRE        = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Tools are the calls a daemon may run on a signed approval: file writes
// inside its own root, and the revert of one, and nothing else.
var Tools = map[string]bool{"write_file": true, "patch_file": true, "revert_action": true}

// Approval is what a person approves.
type Approval struct {
	ID            string
	SourceService string
	EmittedBy     string
	ProjectRoot   string
	Tool          string
	CallSHA256    string
	ApprovedBy    string
	SignedAt      time.Time // whole microseconds, as the Well keeps them
	Deployment    string    // the Kingdom it is for (LoadDeployment)
}

func (a Approval) check() error {
	short := func(s string, n int) bool { return s != "" && len(s) <= n }
	switch {
	case !idRE.MatchString(a.ID):
		return errors.New("approval: bad id")
	case !deploymentRE.MatchString(a.Deployment):
		return errors.New("approval: bad or missing deployment")
	case !Tools[a.Tool]:
		return fmt.Errorf("approval: %q is not a call a daemon runs", a.Tool)
	case !sumRE.MatchString(a.CallSHA256):
		return errors.New("approval: bad hash")
	case !filepath.IsAbs(a.ProjectRoot) || filepath.Clean(a.ProjectRoot) != a.ProjectRoot || len(a.ProjectRoot) > 4096:
		return errors.New("approval: bad project root")
	case !short(a.SourceService, 64) || !short(a.EmittedBy, 256) || !short(a.ApprovedBy, 256):
		return errors.New("approval: a name is empty or too long")
	case a.SignedAt.IsZero() || a.SignedAt.UnixMicro() < 0 || !a.SignedAt.Equal(a.SignedAt.Truncate(time.Microsecond)):
		return errors.New("approval: the time is missing or not in whole microseconds")
	}
	return nil
}

// message is the signed bytes: each field after its length, so no two
// approvals encode alike.
func (a Approval) message() []byte {
	var b []byte
	for _, f := range []string{a.ID, a.SourceService, a.EmittedBy, a.ProjectRoot, a.Tool, a.CallSHA256, a.ApprovedBy, a.Deployment} {
		n := len(f)
		if n > math.MaxUint32 {
			panic("approval: a field over 4 GiB") // check bounds every field at 4096
		}
		b = binary.BigEndian.AppendUint32(b, uint32(n))
		b = append(b, f...)
	}
	us := a.SignedAt.UnixMicro()
	if us < 0 {
		panic("approval: a time before 1970") // check refuses one
	}
	return binary.BigEndian.AppendUint64(b, uint64(us))
}

// Sign signs a.
func Sign(s *gungnir.Signer, a Approval) ([]byte, error) {
	if s == nil {
		return nil, errors.New("approval: no signer")
	}
	if err := a.check(); err != nil {
		return nil, err
	}
	return s.SignEvidenceDetached(a.message(), Purpose)
}

// Verify checks that sig is the approver's over a, no older than maxAge.
func Verify(pub *mldsa65.PublicKey, a Approval, sig []byte, now time.Time, maxAge time.Duration) error {
	if pub == nil {
		return errors.New("approval: no approver key")
	}
	if err := a.check(); err != nil {
		return err
	}
	if len(sig) != mldsa65.SignatureSize {
		return ErrSignature
	}
	if err := gungnir.VerifyEvidenceDetached(a.message(), sig, pub, Purpose); err != nil {
		return fmt.Errorf("%w: %v", ErrSignature, err)
	}
	if age := now.Sub(a.SignedAt); maxAge <= 0 || age > maxAge || age < -maxSkew {
		return fmt.Errorf("%w (%v)", ErrStale, age.Round(time.Second))
	}
	return nil
}

// LoadApproverKey reads the approver's public key. The process must not be
// able to replace what it trusts: the file and its directory are root's,
// writable by nobody else, and the process is not root.
func LoadApproverKey(path string) (*mldsa65.PublicKey, error) {
	return loadApproverKey(path, 0, geteuid())
}

func geteuid() int { return os.Geteuid() }

// LoadDeployment reads this Kingdom's name under LoadApproverKey's rules:
// one line of 8 to 64 letters, digits, dots, dashes and underscores.
func LoadDeployment(path string) (string, error) {
	return loadDeployment(path, 0, geteuid())
}

func loadDeployment(path string, owner, self int) (string, error) {
	b, err := readTrusted(path, owner, self, 128)
	if err != nil {
		return "", err
	}
	d := strings.TrimSpace(string(b))
	if len(b) > 128 || !deploymentRE.MatchString(d) {
		return "", fmt.Errorf("deployment: %s is not one name of 8 to 64 [A-Za-z0-9._-]", path)
	}
	return d, nil
}

func loadApproverKey(path string, owner, self int) (*mldsa65.PublicKey, error) {
	b, err := readTrusted(path, owner, self, mldsa65.PublicKeySize)
	if err != nil {
		return nil, err
	}
	var pub mldsa65.PublicKey
	if err := pub.UnmarshalBinary(b); err != nil {
		return nil, fmt.Errorf("approver key: %s: %w", path, err)
	}
	return &pub, nil
}

// readTrusted reads a file of owner's, in a directory of owner's, that nobody
// else can write, for a process that is not owner. It returns at most one
// octet more than max, for the caller to refuse.
func readTrusted(path string, owner, self, max int) ([]byte, error) {
	if self == owner {
		return nil, errors.New("approver key: this process owns it and could replace it")
	}
	if err := trusted(filepath.Dir(path), owner, true); err != nil {
		return nil, err
	}
	if err := trustedAncestors(filepath.Dir(path), owner); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Clean(path), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("approver key: %w", err)
	}
	defer func() { _ = f.Close() }() // read-only
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if err := ownedBy(path, fi, owner); err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("approver key: %s is not a regular file", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	if err != nil {
		return nil, fmt.Errorf("approver key: %w", err)
	}
	return b, nil
}

func trusted(path string, owner int, dir bool) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("approver key: %w", err)
	}
	if fi.IsDir() != dir {
		return fmt.Errorf("approver key: %s is not a directory", path)
	}
	return ownedBy(path, fi, owner)
}

// trustedAncestors checks every directory above dir up to "/" (review
// 2026-12-02, L5): one that another account can write lets it rename the
// path away and put its own key in its place. Each must be root's or owner's
// and writable by nobody else, unless sticky (as /tmp is), where nobody can
// rename an entry they do not own.
func trustedAncestors(dir string, owner int) error {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	for d := filepath.Dir(abs); ; d = filepath.Dir(d) {
		fi, err := os.Lstat(d)
		if err != nil {
			return fmt.Errorf("approver key: %w", err)
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		switch {
		case !ok || !fi.IsDir():
			return fmt.Errorf("approver key: %s is not a directory", d)
		case int(st.Uid) != 0 && int(st.Uid) != owner:
			return fmt.Errorf("approver key: %s belongs to uid %d, not root or %d", d, st.Uid, owner)
		case fi.Mode().Perm()&0o022 != 0 && fi.Mode()&os.ModeSticky == 0:
			return fmt.Errorf("approver key: %s can be written by others", d)
		}
		if d == "/" || d == filepath.Dir(d) {
			return nil
		}
	}
}

func ownedBy(path string, fi os.FileInfo, owner int) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != owner || fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("approver key: %s must belong to uid %d and be writable by nobody else", path, owner)
	}
	return nil
}
