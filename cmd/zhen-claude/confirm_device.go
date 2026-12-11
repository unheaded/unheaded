// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"unheaded/pkg/zhenapproval"
)

// The second signature of a signed approval: OpenSSH asks the person's FIDO2
// security key for it, with PIN and touch (answers 2026-11-24c, 10).

// envDeviceKey names the key handle `ssh-keygen -t ed25519-sk` or `ecdsa-sk`
// wrote; its .pub is beside it. The handle is useless without the device.
const envDeviceKey = "ZHEN_APPROVER_DEVICE_KEY"

const (
	sshKeygen       = "/usr/bin/ssh-keygen"
	loginctl        = "/usr/bin/loginctl"
	deviceTimeout   = 2 * time.Minute // typing a PIN, finding the key, touching it
	maxKeygenOutput = 16 << 10
)

// deviceSign asks the device behind the handle at path to sign msg and
// returns ssh-keygen's armored signature. Tests replace it.
var deviceSign = func(ctx context.Context, path string, msg []byte, stderr io.Writer) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, deviceTimeout)
	defer cancel()
	c := exec.CommandContext(ctx, sshKeygen, "-Y", "sign", "-n", zhenapproval.Purpose, "-f", path) // #nosec G204 -- a fixed absolute program; path is absolute, checked by loadDevice
	// No agent and no askpass: the prompt is on this terminal or nowhere.
	c.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C", "SSH_ASKPASS_REQUIRE=never", "HOME=" + os.Getenv("HOME"), "TERM=" + os.Getenv("TERM")}
	c.Stdin = bytes.NewReader(msg)
	c.Stderr = stderr
	c.WaitDelay = 2 * time.Second
	out, err := c.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := c.Start(); err != nil {
		return nil, err
	}
	b, rerr := io.ReadAll(io.LimitReader(out, maxKeygenOutput+1))
	if len(b) > maxKeygenOutput {
		cancel()
	}
	if err := errors.Join(rerr, c.Wait()); err != nil {
		return nil, fmt.Errorf("ssh-keygen: %w", err)
	}
	return b, nil
}

// loadDevice checks the handle's path and reads its public key.
func loadDevice(path string) (zhenapproval.DeviceKeys, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, fmt.Errorf("%q is not a clean absolute path", path)
	}
	// Through the directory's root: the name cannot climb out of it.
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	base := filepath.Base(path)
	fi, err := root.Lstat(base)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s must be a regular file that only its owner can read", path)
	}
	b, err := root.ReadFile(base + ".pub")
	if err != nil {
		return nil, err
	}
	keys, err := zhenapproval.ParseDeviceKeys(b)
	if err != nil {
		return nil, err
	}
	if len(keys) != 1 {
		return nil, fmt.Errorf("%s.pub holds %d keys, want 1", path, len(keys))
	}
	return keys, nil
}

// signWithDevice returns the device's signature over a, checked here as the
// daemon will check it, so that a touch without the PIN is refused now.
func signWithDevice(ctx context.Context, path string, keys zhenapproval.DeviceKeys, a zhenapproval.Approval, stderr io.Writer) ([]byte, error) {
	msg, err := a.DeviceMessage()
	if err != nil {
		return nil, err
	}
	armored, err := deviceSign(ctx, path, msg, stderr)
	if err != nil {
		return nil, err
	}
	blob, err := zhenapproval.ParseArmored(armored)
	if err != nil {
		return nil, err
	}
	return blob, zhenapproval.VerifyDevice(keys, a, blob)
}

var digits = regexp.MustCompile(`^[0-9]{1,10}$`)

// sessionID is the audit session this process began in; tests replace it.
var sessionID = func() (string, error) {
	b, err := os.ReadFile("/proc/self/sessionid")
	id := strings.TrimSpace(string(b))
	if err == nil && (!digits.MatchString(id) || id == "4294967295") {
		err = errors.New("this process belongs to no login session")
	}
	return id, err
}

// sessionProps asks logind about a session; tests replace it.
var sessionProps = func(ctx context.Context, id string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, loginctl, "show-session", "--property=Remote", "--property=Seat", id).Output() // #nosec G204 -- a fixed absolute program; id is digits (sessionID)
	return string(b), err
}

// atConsole refuses a session that is not at this host's own seat. It keeps a
// person from approving over SSH by habit; it stops nobody who can run other
// code here. What limits them is the touch, and that udev opens the device's
// node only to the account that is active at the seat (70-uaccess.rules).
func atConsole(ctx context.Context) error {
	for _, k := range []string{"SSH_CONNECTION", "SSH_CLIENT", "SSH_TTY"} {
		if os.Getenv(k) != "" {
			return errors.New("this is an SSH session")
		}
	}
	id, err := sessionID()
	if err != nil {
		return err
	}
	out, err := sessionProps(ctx, id)
	if err != nil {
		return fmt.Errorf("loginctl, session %s: %w", id, err)
	}
	remote, seat := "", ""
	for _, l := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(l, "Remote="); ok {
			remote = v
		}
		if v, ok := strings.CutPrefix(l, "Seat="); ok {
			seat = v
		}
	}
	if remote != "no" || seat == "" {
		return fmt.Errorf("session %s is not at this host's console (a tmux begun over SSH stays an SSH session)", id)
	}
	return nil
}
