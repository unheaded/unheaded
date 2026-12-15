// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	sshdPath = "/usr/sbin/sshd"
	wgPath   = "/usr/bin/wg"

	commandTimeout = 10 * time.Second
	maxOutput      = 64 << 10
	maxAlgorithms  = 32 // reported per list
	maxPeers       = 1024
	maxInterfaces  = 16
)

var (
	labelRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	ifaceRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,14}$`)
	algRE   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9@._-]{0,79}$`)
	peerRE  = regexp.MustCompile(`^[A-Za-z0-9+/]{43}=$`)
)

// runner runs one of this program's fixed commands.
type runner func(path string, args ...string) ([]byte, error)

// run executes path with an empty environment and a deadline.
func run(path string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...) // #nosec G204 -- sshd and wg by absolute path, fixed arguments and an interface name checked by ifaceRE
	cmd.Env = []string{"LC_ALL=C", "PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	if out.Len() > maxOutput {
		return nil, fmt.Errorf("%s: more than %d bytes", filepath.Base(path), maxOutput)
	}
	return out.Bytes(), nil
}

// sshdLists are the lists `sshd -T` prints that matter here, and the name
// each is reported under.
var sshdLists = map[string]string{
	"kexalgorithms": "kex", "ciphers": "cipher", "macs": "mac", "hostkeyalgorithms": "hostkey",
}

// parseSSHD reads the effective algorithm lists out of `sshd -T`. All four
// must be there: half an answer is an error, not a fact.
func parseSSHD(out []byte) (map[string][]string, error) {
	lists := map[string][]string{}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		name, ok := sshdLists[f[0]]
		if !ok {
			continue
		}
		for _, alg := range strings.Split(f[1], ",") {
			if !algRE.MatchString(alg) {
				return nil, fmt.Errorf("sshd: %s holds %q", f[0], alg)
			}
			lists[name] = append(lists[name], alg)
		}
	}
	if len(lists) != len(sshdLists) {
		return nil, fmt.Errorf("sshd: %d of %d algorithm lists", len(lists), len(sshdLists))
	}
	return lists, nil
}

// hybridKex reports an SSH key exchange with a post-quantum part.
func hybridKex(alg string) bool {
	return strings.HasPrefix(alg, "mlkem") || strings.HasPrefix(alg, "sntrup761x25519-")
}

// wireguardInterfaces are the interfaces this host has. One without
// WireGuard's tools has none, which is no fault.
func wireguardInterfaces(do runner) ([]string, error) {
	out, err := do(wgPath, "show", "interfaces")
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	list := strings.Fields(string(out))
	for _, i := range list {
		if !ifaceRE.MatchString(i) {
			return nil, fmt.Errorf("wg: %q is not an interface name", i)
		}
	}
	return list[:min(len(list), maxInterfaces)], nil
}

// parseHandshakes returns, from `wg show IF latest-handshakes`, the number of
// peers and the oldest of their latest handshakes: one silent peer shows.
// A peer that never shook hands counts as 0. No key leaves this function.
func parseHandshakes(out []byte) (peers int, oldest int64, err error) {
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 2 || !peerRE.MatchString(f[0]) {
			return 0, 0, errors.New("wg: a line is not a peer and a time")
		}
		at, err := strconv.ParseInt(f[1], 10, 64)
		if err != nil || at < 0 {
			return 0, 0, errors.New("wg: a handshake time is not a number")
		}
		if peers == 0 || at < oldest {
			oldest = at
		}
		if peers++; peers > maxPeers {
			return 0, 0, errors.New("wg: too many peers")
		}
	}
	return peers, oldest, nil
}

// pskWritten is when the interface's pre-shared key file was written. It is
// stat'ed, never opened.
func pskWritten(dir, iface string) (time.Time, error) {
	info, err := os.Lstat(filepath.Join(dir, iface+".psk"))
	if err != nil {
		return time.Time{}, err
	}
	if !info.Mode().IsRegular() {
		return time.Time{}, errors.New("not a regular file")
	}
	return info.ModTime(), nil
}
