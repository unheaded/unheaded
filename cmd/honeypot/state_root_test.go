// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// stateWithNeighbour is a state directory and, beside it, a file the
// honeypot has no business with.
func stateWithNeighbour(t *testing.T) (dir, outside string) {
	t.Helper()
	base := t.TempDir()
	dir = filepath.Join(base, "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	outside = filepath.Join(base, "neighbour")
	if err := os.WriteFile(outside, []byte("not the honeypot's\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, outside
}

func neighbourUntouched(t *testing.T, outside string) {
	t.Helper()
	if b, err := os.ReadFile(outside); err != nil || string(b) != "not the honeypot's\n" {
		t.Fatalf("the file outside the directory was written through a link: %.60q, %v", b, err)
	}
}

func regularFile(t *testing.T, path string) []byte {
	t.Helper()
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() {
		t.Fatalf("%s is not a regular file: %v, %v", path, st, err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A key name that is a symbolic link is refused wherever the link leads: out
// of the state directory, to nothing, or to a file inside it that would pass
// every other check (the other key: right size, 0600, this account's).
func TestKeysRefuseALinkWhereverItLeads(t *testing.T) {
	for _, target := range []string{"../neighbour", "abs", "nowhere", "ssh-host-ed25519.seed"} {
		t.Run(target, func(t *testing.T) {
			dir, outside := stateWithNeighbour(t)
			if target == "abs" {
				target = outside
			}
			if err := os.Symlink(target, filepath.Join(dir, "password-hmac.key")); err != nil {
				t.Fatal(err)
			}
			_, err := loadKeys(dir)
			if err == nil {
				t.Fatal("a key was read or made through a symbolic link")
			}
			if !strings.Contains(err.Error(), "password-hmac.key: want a regular file") {
				t.Fatalf("the refusal does not say what is wrong with the name: %v", err)
			}
			neighbourUntouched(t, outside)
			if _, err := os.Lstat(filepath.Join(dir, "nowhere")); !os.IsNotExist(err) {
				t.Fatalf("a key was made through a dangling link: %v", err)
			}
			// The link is still a link: nothing took its place or went through it.
			if st, err := os.Lstat(filepath.Join(dir, "password-hmac.key")); err != nil || st.Mode()&os.ModeSymlink == 0 {
				t.Fatalf("the planted link is gone: %v, %v", st, err)
			}
		})
	}
}

// A FIFO under a key's name is refused, not waited on: opening one for
// reading holds until something writes to it.
func TestKeysRefuseAFIFOWithoutWaiting(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "password-hmac.key"), 0o600); err != nil {
		t.Skipf("no FIFO here: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := loadKeys(dir)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a FIFO was taken for a key")
		}
	case <-time.After(3 * time.Second):
		// Let the stuck open go, so the test binary can end.
		if w, err := os.OpenFile(filepath.Join(dir, "password-hmac.key"), os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = w.Close()
		}
		t.Fatal("loadKeys waits on a FIFO planted under a key's name")
	}
}

// A refusal says which directory and which file.
func TestKeysRefusalNamesTheDirectoryAndTheFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "password-hmac.key"), []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := loadKeys(dir)
	if err == nil || !strings.Contains(err.Error(), dir) || !strings.Contains(err.Error(), "password-hmac.key") {
		t.Fatalf("refusal = %v, want the directory and the file named", err)
	}
}

// The keys' directory is let go once the keys are read.
func TestKeysLeaveNoDescriptorOnTheStateDir(t *testing.T) {
	dir := t.TempDir()
	if _, err := loadKeys(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := loadCanary(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "password-hmac.key")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("nowhere", filepath.Join(dir, "password-hmac.key")); err != nil {
		t.Fatal(err)
	}
	_, _ = loadKeys(dir) // a refusal lets go too
	if n := descriptorsOn(t, dir); n != 0 {
		t.Fatalf("%d descriptors left on the state directory", n)
	}
}

// descriptorsOn counts this process's open descriptors on dir itself.
func descriptorsOn(t *testing.T, dir string) int {
	t.Helper()
	fds, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skipf("no /proc/self/fd to count descriptors in: %v", err)
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	n := 0
	for _, fd := range fds {
		if target, err := os.Readlink(filepath.Join("/proc/self/fd", fd.Name())); err == nil && target == dir {
			n++
		}
	}
	return n
}

// A canary name that is a symbolic link is refused wherever the link leads,
// even to a file inside the state directory that holds a well-formed key.
func TestCanaryRefusesALinkWhereverItLeads(t *testing.T) {
	for _, target := range []string{"../neighbour", "abs", "nowhere", "kept.key"} {
		t.Run(target, func(t *testing.T) {
			dir, outside := stateWithNeighbour(t)
			if target == "abs" {
				target = outside
			}
			// A well-formed canary under another name, as a link's target.
			if _, err := loadCanary(dir); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(dir, "canary.key"), filepath.Join(dir, "kept.key")); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(dir, "canary.sha256")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(dir, "canary.key")); err != nil {
				t.Fatal(err)
			}
			k, err := loadCanary(dir)
			if err == nil {
				t.Fatalf("a canary was read or made through a symbolic link: %q", k)
			}
			if !strings.Contains(err.Error(), "canary.key: want a regular file") {
				t.Fatalf("the refusal does not say what is wrong with the name: %v", err)
			}
			neighbourUntouched(t, outside)
			if _, err := os.Lstat(filepath.Join(dir, "nowhere")); !os.IsNotExist(err) {
				t.Fatalf("a canary was made through a dangling link: %v", err)
			}
			if _, err := os.Lstat(filepath.Join(dir, "canary.sha256")); !os.IsNotExist(err) {
				t.Fatalf("a hash was written for a canary that was refused: %v", err)
			}
		})
	}
}

// A link planted under the hash's name or its temporary name is replaced by
// the hash, a regular file; nothing is written through it.
func TestCanaryHashReplacesAPlantedLink(t *testing.T) {
	for _, name := range []string{"canary.sha256", "canary.sha256.tmp"} {
		for _, target := range []string{"../neighbour", "canary.key"} {
			t.Run(name+" to "+target, func(t *testing.T) {
				dir, outside := stateWithNeighbour(t)
				key, err := loadCanary(dir)
				if err != nil {
					t.Fatal(err)
				}
				for _, n := range []string{"canary.sha256", "canary.sha256.tmp"} {
					_ = os.Remove(filepath.Join(dir, n))
				}
				if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
					t.Fatal(err)
				}
				again, err := loadCanary(dir)
				if err != nil || again != key {
					t.Fatalf("a planted link stopped the canary or changed it: %v", err)
				}
				neighbourUntouched(t, outside)
				if h := regularFile(t, filepath.Join(dir, "canary.sha256")); len(strings.TrimSpace(string(h))) != 64 {
					t.Fatalf("canary.sha256 = %q", h)
				}
				if k := regularFile(t, filepath.Join(dir, "canary.key")); strings.TrimSpace(string(k)) != key {
					t.Fatal("the canary was written over through the link")
				}
				if _, err := os.Lstat(filepath.Join(dir, "canary.sha256.tmp")); !os.IsNotExist(err) {
					t.Fatalf("the temporary file is left behind: %v", err)
				}
			})
		}
	}
}

// A link planted under the metrics file's temporary name is not written
// through, wherever it leads; the metrics file is still replaced, by a
// regular file. So is a link planted under the metrics file's own name.
func TestWriteMetricsDoesNotFollowAPlantedLink(t *testing.T) {
	ps, log := testPersona(t, threePersonas, "web")
	ps.m.conns.Add(3)
	for _, name := range []string{"metrics.prom.tmp." + strconv.Itoa(os.Getpid()), "metrics.prom"} {
		for _, target := range []string{"../neighbour", "abs", "nowhere", "kept"} {
			t.Run(name+" to "+target, func(t *testing.T) {
				run, outside := stateWithNeighbour(t)
				if target == "abs" {
					target = outside
				}
				kept := filepath.Join(run, "kept")
				if err := os.WriteFile(kept, []byte("kept\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, filepath.Join(run, name)); err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(run, "metrics.prom")
				ps.writeMetrics(path)
				neighbourUntouched(t, outside)
				if b, _ := os.ReadFile(kept); string(b) != "kept\n" {
					t.Fatalf("a file in the directory was written through a link: %.60q", b)
				}
				if _, err := os.Lstat(filepath.Join(run, "nowhere")); !os.IsNotExist(err) {
					t.Fatalf("a file was made through a dangling link: %v", err)
				}
				if b := regularFile(t, path); !bytes.Contains(b, []byte(`unheaded_honeypot_connections_total{decoy="web"} 3`)) {
					t.Fatalf("metrics file = %q (log %s)", b, log.String())
				}
				if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o644 {
					t.Fatalf("metrics file mode = %v, %v", st.Mode(), err)
				}
				ents, err := os.ReadDir(run)
				if err != nil {
					t.Fatal(err)
				}
				for _, e := range ents {
					if strings.Contains(e.Name(), ".tmp.") {
						t.Fatalf("temporary file left behind: %s", e.Name())
					}
				}
			})
		}
	}
}

// A metrics file with nowhere to go is a line in the log and nothing else,
// each time; no descriptor stays on the run directory between writes.
func TestWriteMetricsFailureIsLoggedNotFatal(t *testing.T) {
	ps, log := testPersona(t, threePersonas, "web")
	run := t.TempDir()
	ps.writeMetrics(filepath.Join(run, "gone", "metrics.prom"))
	if !strings.Contains(log.String(), "metrics file") {
		t.Fatalf("no word in the log: %s", log.String())
	}
	ps.writeMetrics(filepath.Join(run, "metrics.prom"))
	regularFile(t, filepath.Join(run, "metrics.prom"))
	if n := descriptorsOn(t, run); n != 0 {
		t.Fatalf("%d descriptors left on the run directory", n)
	}
	ps.writeMetrics("-") // none wanted: nothing is written anywhere
	if _, err := os.Lstat("-"); !os.IsNotExist(err) {
		t.Fatalf(`a file named "-" was written: %v`, err)
	}
}

// holdName puts a directory that holds a file at path: nothing can be made
// under that name and nothing can clear it.
func holdName(t *testing.T, path string) {
	t.Helper()
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func noTemporaryLeft(t *testing.T, dir string) {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if strings.Contains(e.Name(), ".tmp") {
			t.Fatalf("temporary file left behind: %s", e.Name())
		}
	}
}

// A key is written under a temporary name and takes its own name only when
// it is whole: a process killed between making a key and writing it used to
// leave an empty file under the key's name, and no later start worked. So a
// start that cannot use the temporary name fails with nothing under the
// key's name, and whatever a killed start left under the temporary name is
// cleared, a planted link as itself.
func TestKeysTakeTheirNameOnlyWhenWhole(t *testing.T) {
	t.Run("the temporary name cannot be used", func(t *testing.T) {
		dir := t.TempDir()
		holdName(t, filepath.Join(dir, "password-hmac.key.tmp"))
		if _, err := loadKeys(dir); err == nil || !strings.Contains(err.Error(), "password-hmac.key.tmp") {
			t.Fatalf("err = %v, want a failure that names the temporary file", err)
		}
		if _, err := os.Lstat(filepath.Join(dir, "password-hmac.key")); !os.IsNotExist(err) {
			t.Fatalf("a key was made under its own name without the temporary one: %v", err)
		}
	})
	for _, left := range []string{"a cut-short file", "../neighbour", "password-hmac.key", "nowhere"} {
		t.Run("left under the temporary name: "+left, func(t *testing.T) {
			dir, outside := stateWithNeighbour(t)
			tmp := filepath.Join(dir, "ssh-host-ed25519.seed.tmp")
			if left == "a cut-short file" {
				if err := os.WriteFile(tmp, []byte("cut"), 0o600); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Symlink(left, tmp); err != nil {
				t.Fatal(err)
			}
			k1, err := loadKeys(dir)
			if err != nil {
				t.Fatalf("what a killed start left stops the next one: %v", err)
			}
			neighbourUntouched(t, outside)
			noTemporaryLeft(t, dir)
			if _, err := os.Lstat(filepath.Join(dir, "nowhere")); !os.IsNotExist(err) {
				t.Fatalf("a file was made through a dangling link: %v", err)
			}
			for _, name := range []string{"ssh-host-ed25519.seed", "password-hmac.key"} {
				if b := regularFile(t, filepath.Join(dir, name)); len(b) != 32 {
					t.Fatalf("%s is %d bytes", name, len(b))
				}
				st, _ := os.Stat(filepath.Join(dir, name))
				if sys, ok := st.Sys().(*syscall.Stat_t); !ok || sys.Nlink != 1 || st.Mode().Perm() != 0o600 {
					t.Fatalf("%s: mode %v, the temporary name still links to it or it is not 0600", name, st.Mode())
				}
			}
			// Keys that are there are read: nothing is made, so a temporary
			// name that cannot be used stops nothing.
			holdName(t, filepath.Join(dir, "password-hmac.key.tmp"))
			k2, err := loadKeys(dir)
			if err != nil || !bytes.Equal(k1.mac, k2.mac) {
				t.Fatalf("the key is not kept: %v", err)
			}
		})
	}
}

// A key that is there but cut short (what a killed start of an older build
// left) is refused with what to do about it.
func TestKeysCutShortSayWhatToDo(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ssh-host-ed25519.seed"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := loadKeys(dir)
	if err == nil || !strings.Contains(err.Error(), "ssh-host-ed25519.seed: 0 bytes, want 32") || !strings.Contains(err.Error(), "remove it") {
		t.Fatalf("refusal = %v, want the size and what to do", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "ssh-host-ed25519.seed")); len(b) != 0 {
		t.Fatal("the refused key was written over")
	}
}

// The canary takes its name only when whole, like a key, and a canary that
// is there but not one says what to do.
func TestCanaryTakesItsNameOnlyWhenWhole(t *testing.T) {
	dir := t.TempDir()
	holdName(t, filepath.Join(dir, "canary.key.tmp"))
	if _, err := loadCanary(dir); err == nil || !strings.Contains(err.Error(), "canary.key.tmp") {
		t.Fatalf("err = %v, want a failure that names the temporary file", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "canary.key")); !os.IsNotExist(err) {
		t.Fatalf("a canary was made under its own name without the temporary one: %v", err)
	}
	dir, outside := stateWithNeighbour(t)
	if err := os.Symlink("../neighbour", filepath.Join(dir, "canary.key.tmp")); err != nil {
		t.Fatal(err)
	}
	key, err := loadCanary(dir)
	if err != nil {
		t.Fatalf("what a killed start left stops the next one: %v", err)
	}
	neighbourUntouched(t, outside)
	noTemporaryLeft(t, dir)
	if k := regularFile(t, filepath.Join(dir, "canary.key")); strings.TrimSpace(string(k)) != key {
		t.Fatal("canary.key does not hold the canary")
	}
	// A canary that is there is read: nothing is made, so a temporary name
	// that cannot be used stops nothing.
	holdName(t, filepath.Join(dir, "canary.key.tmp"))
	if again, err := loadCanary(dir); err != nil || again != key {
		t.Fatalf("the canary is not kept: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "canary.key"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadCanary(dir); err == nil || !strings.Contains(err.Error(), "not a uhk_ key") || !strings.Contains(err.Error(), "remove it") {
		t.Fatalf("refusal = %v, want what is wrong and what to do", err)
	}
}

// A hash that cannot take its name leaves no temporary file behind.
func TestCanaryHashFailureLeavesNoTemporary(t *testing.T) {
	dir := t.TempDir()
	holdName(t, filepath.Join(dir, "canary.sha256"))
	if _, err := loadCanary(dir); err == nil {
		t.Fatal("a hash was written over a directory")
	}
	noTemporaryLeft(t, dir)
}

// A metrics file that cannot take its name is a line in the log, and no
// temporary file is left behind for the next write to trip on.
func TestWriteMetricsRenameFailureLeavesNoTemporary(t *testing.T) {
	ps, log := testPersona(t, threePersonas, "web")
	run := t.TempDir()
	holdName(t, filepath.Join(run, "metrics.prom"))
	ps.writeMetrics(filepath.Join(run, "metrics.prom"))
	if !strings.Contains(log.String(), "metrics file") {
		t.Fatalf("no word in the log: %s", log.String())
	}
	noTemporaryLeft(t, run)
}
