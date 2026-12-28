// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package zhenapproval

import (
	"bytes"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"unheaded/pkg/zhenapproval/approvaltest"
)

const (
	ed = ssh.KeyAlgoSKED25519
	ec = ssh.KeyAlgoSKECDSA256
)

func deviceMessage(t testing.TB, a Approval) []byte {
	t.Helper()
	m, err := a.DeviceMessage()
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestVerifyDevice(t *testing.T) {
	a := sample()
	msg := deviceMessage(t, a)
	for _, typ := range []string{ed, ec} {
		t.Run(typ, func(t *testing.T) {
			d, other, spare := approvaltest.New(t, typ, DeviceApplication), approvaltest.New(t, typ, DeviceApplication), approvaltest.New(t, ed, DeviceApplication)
			keys := DeviceKeys{spare.Public, d.Public}
			both := byte(approvaltest.Touch | approvaltest.PIN)
			for _, hash := range []string{"sha256", "sha512"} {
				if err := VerifyDevice(keys, a, d.SignWith(msg, approvaltest.Opts{Namespace: Purpose, Hash: hash, Flags: both})); err != nil {
					t.Errorf("%s: %v", hash, err)
				}
			}
			if err := VerifyDevice(keys, a, spare.Sign(msg, Purpose, both)); err != nil {
				t.Errorf("the spare: %v", err)
			}
			good := d.Sign(msg, Purpose, both)
			b := a
			b.CallSHA256 = strings.Repeat("cd", 32)
			for name, err := range map[string]error{
				"touch without PIN": VerifyDevice(keys, a, d.Sign(msg, Purpose, approvaltest.Touch)),
				"PIN without touch": VerifyDevice(keys, a, d.Sign(msg, Purpose, approvaltest.PIN)),
				"neither":           VerifyDevice(keys, a, d.Sign(msg, Purpose, 0)),
				"another key":       VerifyDevice(keys, a, other.Sign(msg, Purpose, both)),
				"its name on another's signature": VerifyDevice(keys, a, other.SignWith(msg, approvaltest.Opts{
					Namespace: Purpose, Flags: both, Key: d.Public})),
				"another row":       VerifyDevice(keys, b, good),
				"another namespace": VerifyDevice(keys, a, d.Sign(msg, "file", both)),
				"reserved set":      VerifyDevice(keys, a, d.SignWith(msg, approvaltest.Opts{Namespace: Purpose, Reserved: "x", Flags: both})),
				"another hash":      VerifyDevice(keys, a, d.SignWith(msg, approvaltest.Opts{Namespace: Purpose, Hash: "md5", Flags: both})),
				"version 2":         VerifyDevice(keys, a, d.SignWith(msg, approvaltest.Opts{Namespace: Purpose, Version: 2, Flags: both})),
				"trailing bytes":    VerifyDevice(keys, a, d.SignWith(msg, approvaltest.Opts{Namespace: Purpose, Flags: both, Trailing: []byte{0}})),
				"empty":             VerifyDevice(keys, a, nil),
				"too long":          VerifyDevice(keys, a, append(bytes.Clone(good), make([]byte, MaxDeviceSignature)...)),
				"no keys":           VerifyDevice(nil, a, good),
				"nil key":           VerifyDevice(DeviceKeys{nil}, a, good),
			} {
				if err == nil {
					t.Errorf("%s: accepted", name)
				}
			}
			for i := range good {
				x := bytes.Clone(good)
				x[i] ^= 1
				// The counter is signed, so every octet is bound.
				if VerifyDevice(keys, a, x) == nil {
					t.Fatalf("octet %d of %d is not bound", i, len(good))
				}
				if VerifyDevice(keys, a, good[:i]) == nil {
					t.Fatalf("cut at %d: accepted", i)
				}
			}
		})
	}
}

// TestApproverNeedsBoth: neither signature is enough.
func TestApproverNeedsBoth(t *testing.T) {
	s, pub := keypair(t, 1)
	a := sample()
	d := approvaltest.New(t, ed, DeviceApplication)
	sig, dev := mustSign(t, s, a), d.Sign(deviceMessage(t, a), Purpose, approvaltest.Touch|approvaltest.PIN)
	ap := &Approver{Key: pub, Devices: DeviceKeys{d.Public}}
	if err := ap.Verify(a, sig, dev, now, time.Minute); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"no device signature":  ap.Verify(a, sig, nil, now, time.Minute),
		"no ML-DSA signature":  ap.Verify(a, nil, dev, now, time.Minute),
		"stale":                ap.Verify(a, sig, dev, now.Add(time.Hour), time.Minute),
		"nil approver":         (*Approver)(nil).Verify(a, sig, dev, now, time.Minute),
		"approver, no devices": (&Approver{Key: pub}).Verify(a, sig, dev, now, time.Minute),
		"approver, no key":     (&Approver{Devices: DeviceKeys{d.Public}}).Verify(a, sig, dev, now, time.Minute),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := ap.Verify(a, sig, nil, now, time.Minute); !errors.Is(err, ErrSignature) {
		t.Errorf("no device signature: %v", err)
	}
}

func authorized(d *approvaltest.Device) string {
	return string(ssh.MarshalAuthorizedKey(d.Public))
}

func TestLoadDeviceKeys(t *testing.T) {
	dir, uid := t.TempDir(), os.Getuid()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	one, two := approvaltest.New(t, ed, DeviceApplication), approvaltest.New(t, ec, DeviceApplication)
	load := func(content string) (DeviceKeys, error) {
		p := filepath.Join(dir, "devices.pub")
		_ = os.Remove(p)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return loadDeviceKeys(p, uid, uid+1)
	}
	if ks, err := load("# the approver's keys\n\n" + authorized(one) + authorized(two)); err != nil || len(ks) != 2 {
		t.Fatalf("%d %v", len(ks), err)
	}
	plain := approvaltest.New(t, ed, "ssh:")
	five := ""
	for range 5 {
		five += authorized(approvaltest.New(t, ed, DeviceApplication))
	}
	for name, c := range map[string]string{
		"empty":                "",
		"comment only":         "# nothing\n",
		"a login key":          authorized(plain),
		"an option":            "no-touch-required " + authorized(one),
		"twice":                authorized(one) + authorized(one),
		"five":                 five,
		"not a key":            "hello\n",
		"a good one, then not": authorized(one) + "hello\n",
		"an ordinary key":      "ssh-ed25519 " + base64.StdEncoding.EncodeToString(ssh.Marshal(struct{ T, K string }{"ssh-ed25519", strings.Repeat("k", 32)})) + "\n",
		"too long":             authorized(one) + strings.Repeat("# x\n", 8<<10),
	} {
		if ks, err := load(c); err == nil {
			t.Errorf("%s: %d keys accepted", name, len(ks))
		}
	}
	p := filepath.Join(dir, "devices.pub")
	if _, err := load(authorized(one)); err != nil {
		t.Fatal(err)
	}
	if _, err := loadDeviceKeys(p, uid, uid); err == nil {
		t.Error("a file this process owns was trusted")
	}
	if err := os.Chmod(p, 0o620); err != nil {
		t.Fatal(err)
	}
	if _, err := loadDeviceKeys(p, uid, uid+1); err == nil {
		t.Error("a file its group can write was trusted")
	}
	if _, err := LoadDeviceKeys(filepath.Join(dir, "absent")); err == nil {
		t.Error("an absent file")
	}
}

func TestParseArmored(t *testing.T) {
	blob := []byte("SSHSIG and more")
	good := pem.EncodeToMemory(&pem.Block{Type: "SSH SIGNATURE", Bytes: blob})
	if got, err := ParseArmored(good); err != nil || !bytes.Equal(got, blob) {
		t.Fatalf("%q %v", got, err)
	}
	for name, b := range map[string][]byte{
		"empty":      nil,
		"other type": pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: blob}),
		"headers":    pem.EncodeToMemory(&pem.Block{Type: "SSH SIGNATURE", Headers: map[string]string{"a": "b"}, Bytes: blob}),
		"two":        append(bytes.Clone(good), good...),
		"long":       pem.EncodeToMemory(&pem.Block{Type: "SSH SIGNATURE", Bytes: make([]byte, MaxDeviceSignature+1)}),
	} {
		if _, err := ParseArmored(b); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// TestAgainstOpenSSH: the test device's signature is one OpenSSH verifies, so
// this package and OpenSSH agree about what is signed; and what ssh-keygen
// writes is what ParseArmored reads.
func TestAgainstOpenSSH(t *testing.T) {
	bin, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Skip("ssh-keygen not installed")
	}
	dir := t.TempDir()
	a := sample()
	msg := deviceMessage(t, a)
	for _, typ := range []string{ed, ec} {
		d := approvaltest.New(t, typ, DeviceApplication)
		blob := d.Sign(msg, Purpose, approvaltest.Touch|approvaltest.PIN)
		if err := os.WriteFile(filepath.Join(dir, "sig"), pem.EncodeToMemory(&pem.Block{Type: "SSH SIGNATURE", Bytes: blob}), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "allowed"), []byte("me "+authorized(d)), 0o600); err != nil {
			t.Fatal(err)
		}
		for m, want := range map[string]bool{string(msg): true, string(msg) + "x": false} {
			c := exec.Command(bin, "-Y", "verify", "-f", filepath.Join(dir, "allowed"), "-I", "me", "-n", Purpose, "-s", filepath.Join(dir, "sig"))
			c.Stdin = strings.NewReader(m)
			out, err := c.CombinedOutput()
			if (err == nil) != want {
				t.Errorf("%s: OpenSSH says %v, want %v: %s", typ, err, want, out)
			}
		}
	}
	// A key without a device: the armor parses, the signature is refused.
	key := filepath.Join(dir, "plain")
	if out, err := exec.Command(bin, "-q", "-t", "ed25519", "-N", "", "-f", key).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	c := exec.Command(bin, "-q", "-Y", "sign", "-n", Purpose, "-f", key)
	c.Stdin = bytes.NewReader(msg)
	out, err := c.Output()
	if err != nil {
		t.Fatal(err)
	}
	blob, err := ParseArmored(out)
	if err != nil {
		t.Fatal(err)
	}
	pb, err := os.ReadFile(key + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey(pb)
	if err != nil {
		t.Fatal(err)
	}
	if VerifyDevice(DeviceKeys{pub}, a, blob) == nil {
		t.Error("a key without a device was accepted")
	}
}

func FuzzVerifyDevice(f *testing.F) {
	a := sample()
	d := approvaltest.New(f, ed, DeviceApplication)
	good := d.Sign(deviceMessage(f, a), Purpose, approvaltest.Touch|approvaltest.PIN)
	f.Add(good)
	f.Add([]byte("SSHSIG"))
	f.Fuzz(func(t *testing.T, b []byte) {
		if VerifyDevice(DeviceKeys{d.Public}, a, b) == nil && !bytes.Equal(b, good) {
			t.Fatalf("accepted %x", b)
		}
	})
}

// ADR-156 S1 (Stevie 2026-11-27): the per-action device signature is a
// setting. Off, the ML-DSA signature is still needed, and a device signature
// that is there must still hold (review 2026-12-02, L4).
func TestApproverDeviceOptional(t *testing.T) {
	s, pub := keypair(t, 1)
	a := sample()
	d := approvaltest.New(t, ed, DeviceApplication)
	sig, dev := mustSign(t, s, a), d.Sign(deviceMessage(t, a), Purpose, approvaltest.Touch|approvaltest.PIN)
	off := &Approver{Key: pub, Devices: DeviceKeys{d.Public}, DeviceOptional: true}
	if err := off.Verify(a, sig, nil, now, time.Minute); err != nil {
		t.Fatalf("off, ML-DSA only: %v", err)
	}
	if err := off.Verify(a, sig, dev, now, time.Minute); err != nil {
		t.Fatalf("off, both: %v", err)
	}
	other := approvaltest.New(t, ed, DeviceApplication)
	for name, err := range map[string]error{
		"off, no ML-DSA":            off.Verify(a, nil, dev, now, time.Minute),
		"off, a broken device sig":  off.Verify(a, sig, []byte("junk"), now, time.Minute),
		"off, another device's sig": off.Verify(a, sig, other.Sign(deviceMessage(t, a), Purpose, approvaltest.Touch|approvaltest.PIN), now, time.Minute),
		"off, no devices, a sig":    (&Approver{Key: pub, DeviceOptional: true}).Verify(a, sig, dev, now, time.Minute),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The setting is read from a root-owned file under the key files' rules;
// missing, missing the key, or anything but an explicit false means required.
func TestLoadDeviceRequired(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	uid := os.Getuid()
	p := filepath.Join(dir, "start.yaml")
	if req, err := loadDeviceRequired(p, uid, uid+1); err != nil || !req {
		t.Fatalf("missing file: %v %v", req, err)
	}
	for src, want := range map[string]bool{
		"min_keys: 2\n":                                     true,
		"per_action_device_signature: true\n":               true,
		"per_action_device_signature: false\nmin_keys: 2\n": false,
	} {
		_ = os.Remove(p)
		if err := os.WriteFile(p, []byte(src), 0o444); err != nil {
			t.Fatal(err)
		}
		if req, err := loadDeviceRequired(p, uid, uid+1); err != nil || req != want {
			t.Errorf("%q: %v %v", src, req, err)
		}
	}
	for _, bad := range []string{"per_action_device_signature: maybe\n", "per_action_device_signature: [\n",
		"per_action_device_signature: false\n" + strings.Repeat("# x\n", maxStartConfig/4)} {
		_ = os.Remove(p)
		if err := os.WriteFile(p, []byte(bad), 0o444); err != nil {
			t.Fatal(err)
		}
		if req, err := loadDeviceRequired(p, uid, uid+1); err == nil || !req {
			t.Errorf("%.60q: %v %v", bad, req, err)
		}
	}
	// Someone else's file, or the daemon's own: refused, and required.
	if req, err := loadDeviceRequired(p, uid+1, uid+2); err == nil || !req {
		t.Errorf("another owner: %v %v", req, err)
	}
	if req, err := loadDeviceRequired(p, uid, uid); err == nil || !req {
		t.Errorf("the daemon's own file: %v %v", req, err)
	}
}
