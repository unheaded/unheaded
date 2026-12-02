// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package zhenapproval

import (
	"bytes"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"gopkg.in/yaml.v3"
	"os"
	"strings"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	"golang.org/x/crypto/ssh"
)

// The second signature of an approval is made on a FIDO2 security key, by
// `ssh-keygen -Y sign`, with a touch and the PIN for each one. The ML-DSA key
// is a file: whoever is root on the approver's host can copy it. The device's
// key cannot be copied, so root there needs a touch for every call.

const (
	// DeviceApplication is the FIDO application the keys are made for
	// (ssh-keygen -O application=...): a login key is not an approver's.
	DeviceApplication = "ssh:zhen-approval"
	// MaxDeviceSignature bounds the stored signature (migration 062).
	MaxDeviceSignature = 1024
	// MaxDeviceKeys is a key, its spare, and room to change both.
	MaxDeviceKeys = 4

	sshsigMagic   = "SSHSIG"
	sshsigVersion = 1
	flagPIN       = 0x04 // FIDO2 "user verified"; x/crypto/ssh checks touch
	maxKeysFile   = 16 << 10
)

// DeviceKeys are the approver's security keys; any one of them signs.
type DeviceKeys []ssh.PublicKey

// DeviceMessage is what the security key signs: the bytes ML-DSA-65 signs.
func (a Approval) DeviceMessage() ([]byte, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	return a.message(), nil
}

// VerifyDevice checks that blob, an SSHSIG signature without its armor, is
// one of keys' over a, with touch and PIN.
func VerifyDevice(keys DeviceKeys, a Approval, blob []byte) error {
	msg, err := a.DeviceMessage()
	if err != nil {
		return err
	}
	bad := func(format string, v ...any) error {
		return fmt.Errorf("%w: the device's: %s", ErrSignature, fmt.Sprintf(format, v...))
	}
	if len(blob) == 0 || len(blob) > MaxDeviceSignature {
		return bad("%d octets", len(blob))
	}
	head := binary.BigEndian.AppendUint32([]byte(sshsigMagic), sshsigVersion)
	body, ok := bytes.CutPrefix(blob, head)
	if !ok {
		return bad("not an SSHSIG version %d", sshsigVersion)
	}
	var s struct {
		Key                       []byte
		Namespace, Reserved, Hash string
		Signature                 []byte
	}
	if err := ssh.Unmarshal(body, &s); err != nil {
		return bad("%v", err)
	}
	if s.Namespace != Purpose || s.Reserved != "" {
		return bad("another namespace")
	}
	var sum []byte
	switch s.Hash {
	case "sha256":
		h := sha256.Sum256(msg)
		sum = h[:]
	case "sha512":
		h := sha512.Sum512(msg)
		sum = h[:]
	default:
		return bad("hash %q", s.Hash)
	}
	var key ssh.PublicKey
	for _, k := range keys {
		if k != nil && bytes.Equal(k.Marshal(), s.Key) {
			key = k
		}
	}
	if key == nil {
		return bad("not the approver's key")
	}
	// A key without a device carries no flags to check.
	if !deviceType(key.Type()) {
		return bad("%s is not a security key's", key.Type())
	}
	var sig ssh.Signature
	if err := ssh.Unmarshal(s.Signature, &sig); err != nil {
		return bad("%v", err)
	}
	if sig.Format != key.Type() || len(sig.Rest) != 5 { // flags and the counter
		return bad("format")
	}
	if sig.Rest[0]&flagPIN == 0 {
		return bad("made without the PIN")
	}
	signed := append([]byte(sshsigMagic), ssh.Marshal(struct {
		Namespace, Reserved, Hash string
		Sum                       []byte
	}{s.Namespace, s.Reserved, s.Hash, sum})...)
	// Refuses a signature without the touch flag too.
	if err := key.Verify(signed, &sig); err != nil {
		return bad("%v", err)
	}
	return nil
}

func deviceType(t string) bool {
	return t == ssh.KeyAlgoSKED25519 || t == ssh.KeyAlgoSKECDSA256
}

// Approver is what an executor trusts: the approver's key, which always
// signs, and the security keys, which sign too unless DeviceOptional.
type Approver struct {
	Key     *mldsa65.PublicKey
	Devices DeviceKeys
	// DeviceOptional: no per-action device signature is needed (ADR-156 S1,
	// LoadDeviceRequired). One that is there must still hold.
	DeviceOptional bool
}

// Verify checks the signatures over a, and the ML-DSA one's age.
func (p *Approver) Verify(a Approval, sig, deviceSig []byte, now time.Time, maxAge time.Duration) error {
	if p == nil {
		return errors.New("approval: no approver")
	}
	if err := Verify(p.Key, a, sig, now, maxAge); err != nil {
		return err
	}
	if p.DeviceOptional && len(deviceSig) == 0 {
		return nil
	}
	return VerifyDevice(p.Devices, a, deviceSig)
}

// DefaultStartConfig holds ADR-156's settings, root's.
const DefaultStartConfig = "/etc/unheaded/zhen/start.yaml"

const maxStartConfig = 64 << 10

// LoadDeviceRequired says whether every approval needs a security key's
// signature too (ADR-156 S1: per_action_device_signature). The file is read
// under LoadApproverKey's rules. No file, no key, or anything but an explicit
// false is "required"; an error is "required" too, with the error.
func LoadDeviceRequired(path string) (bool, error) {
	return loadDeviceRequired(path, 0, geteuid())
}

func loadDeviceRequired(path string, owner, self int) (bool, error) {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	b, err := readTrusted(path, owner, self, maxStartConfig)
	if err != nil {
		return true, err
	}
	if len(b) > maxStartConfig {
		return true, fmt.Errorf("start settings: %s is too long", path)
	}
	var c struct {
		PerActionDeviceSignature *bool `yaml:"per_action_device_signature"`
	}
	if err := yaml.Unmarshal(b, &c); err != nil {
		return true, fmt.Errorf("start settings: %s: %w", path, err)
	}
	return c.PerActionDeviceSignature == nil || *c.PerActionDeviceSignature, nil
}

// ParseArmored takes the one "SSH SIGNATURE" block ssh-keygen prints.
func ParseArmored(b []byte) ([]byte, error) {
	block, rest := pem.Decode(b)
	if block == nil || block.Type != "SSH SIGNATURE" || len(block.Headers) != 0 || len(bytes.TrimSpace(rest)) != 0 {
		return nil, errors.New("approval: not one SSH SIGNATURE block")
	}
	if len(block.Bytes) == 0 || len(block.Bytes) > MaxDeviceSignature {
		return nil, fmt.Errorf("approval: a device signature of %d octets", len(block.Bytes))
	}
	return block.Bytes, nil
}

// ParseDeviceKeys reads public keys, one to a line as ssh-keygen writes them.
// Every line must be a security key made for DeviceApplication, without
// options.
func ParseDeviceKeys(b []byte) (DeviceKeys, error) {
	var keys DeviceKeys
	for i, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, _, opts, _, err := ssh.ParseAuthorizedKey([]byte(line))
		if err != nil {
			return nil, fmt.Errorf("approver's devices: line %d: %w", i+1, err)
		}
		if len(opts) != 0 {
			return nil, fmt.Errorf("approver's devices: line %d has options", i+1)
		}
		if !deviceType(k.Type()) {
			return nil, fmt.Errorf("approver's devices: line %d is a %s, not a security key's", i+1, k.Type())
		}
		if app := application(k); app != DeviceApplication {
			return nil, fmt.Errorf("approver's devices: line %d was made for %q, not %q", i+1, app, DeviceApplication)
		}
		for _, have := range keys {
			if bytes.Equal(have.Marshal(), k.Marshal()) {
				return nil, fmt.Errorf("approver's devices: line %d is there twice", i+1)
			}
		}
		keys = append(keys, k)
	}
	if len(keys) == 0 || len(keys) > MaxDeviceKeys {
		return nil, fmt.Errorf("approver's devices: %d keys, want 1 to %d", len(keys), MaxDeviceKeys)
	}
	return keys, nil
}

// application is the FIDO application in a security key's public key: its
// last string.
func application(k ssh.PublicKey) string {
	b := k.Marshal()
	last := ""
	for len(b) > 0 {
		var f struct {
			S    string
			Rest []byte `ssh:"rest"`
		}
		if ssh.Unmarshal(b, &f) != nil {
			return ""
		}
		last, b = f.S, f.Rest
	}
	return last
}

// LoadDeviceKeys reads the approver's devices under LoadApproverKey's rules.
func LoadDeviceKeys(path string) (DeviceKeys, error) {
	return loadDeviceKeys(path, 0, geteuid())
}

func loadDeviceKeys(path string, owner, self int) (DeviceKeys, error) {
	b, err := readTrusted(path, owner, self, maxKeysFile)
	if err != nil {
		return nil, err
	}
	if len(b) > maxKeysFile {
		return nil, fmt.Errorf("approver's devices: %s is too long", path)
	}
	return ParseDeviceKeys(b)
}

// DeviceKeyFingerprint is the SHA256 fingerprint of the public key an SSHSIG
// signature names, for the audit record; "" when blob names none. It verifies
// nothing: for a refused row it is the key claimed, not proven.
func DeviceKeyFingerprint(blob []byte) string {
	head := binary.BigEndian.AppendUint32([]byte(sshsigMagic), sshsigVersion)
	body, ok := bytes.CutPrefix(blob, head)
	if !ok || len(blob) > MaxDeviceSignature {
		return ""
	}
	var s struct {
		Key                       []byte
		Namespace, Reserved, Hash string
		Signature                 []byte
	}
	if err := ssh.Unmarshal(body, &s); err != nil {
		return ""
	}
	k, err := ssh.ParsePublicKey(s.Key)
	if err != nil {
		return ""
	}
	return ssh.FingerprintSHA256(k)
}
