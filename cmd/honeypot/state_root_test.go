// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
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

// watchLinks puts a check in front of every link that gives a key its name:
// at that moment the name is not there yet, and what is about to take it is
// a regular 0600 file that holds the whole key. It returns the names linked.
func watchLinks(t *testing.T, dir string, size map[string]int) *[]string {
	t.Helper()
	var linked []string
	saved := linkOwnFile
	t.Cleanup(func() { linkOwnFile = saved })
	linkOwnFile = func(root *os.Root, tmp, name string) error {
		if _, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("%s is under its name before it is whole: %v", name, err)
		}
		st, err := os.Lstat(filepath.Join(dir, tmp))
		if err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0o600 || int(st.Size()) != size[name] {
			t.Errorf("what takes the name %s is %v, %d bytes (%v), want a regular 0600 file of %d", name, st.Mode(), st.Size(), err, size[name])
		}
		if !strings.HasPrefix(tmp, name+".tmp.") {
			t.Errorf("the temporary name of %s is %s", name, tmp)
		}
		linked = append(linked, name)
		return saved(root, tmp, name)
	}
	return &linked
}

// A key is written under a temporary name of the start's own and takes its
// name only when it is whole: a process killed between making a key and
// writing it used to leave an empty file under the key's name, and no later
// start worked. What a killed start left under a temporary name stops
// nothing, is never written through, and is cleared once the key is read.
func TestKeysTakeTheirNameOnlyWhenWhole(t *testing.T) {
	t.Run("whole before it is named", func(t *testing.T) {
		dir := t.TempDir()
		linked := watchLinks(t, dir, map[string]int{"ssh-host-ed25519.seed": 32, "password-hmac.key": 32})
		if _, err := loadKeys(dir); err != nil {
			t.Fatal(err)
		}
		if len(*linked) != 2 {
			t.Fatalf("keys named by a link: %v, want both", *linked)
		}
		noTemporaryLeft(t, dir)
		if _, err := loadKeys(dir); err != nil || len(*linked) != 2 {
			t.Fatalf("keys that are there were made again (%v): %v", *linked, err)
		}
	})
	for _, left := range []string{"a cut-short file", "../neighbour", "password-hmac.key", "nowhere"} {
		for _, tmpName := range []string{"ssh-host-ed25519.seed.tmp", "ssh-host-ed25519.seed.tmp.4242.00c0ffee"} {
			t.Run("left as "+tmpName+": "+left, func(t *testing.T) {
				dir, outside := stateWithNeighbour(t)
				tmp := filepath.Join(dir, tmpName)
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
				if _, err := os.Lstat(filepath.Join(dir, "nowhere")); !os.IsNotExist(err) {
					t.Fatalf("a file was made through a dangling link: %v", err)
				}
				for _, name := range []string{"ssh-host-ed25519.seed", "password-hmac.key"} {
					if b := regularFile(t, filepath.Join(dir, name)); len(b) != 32 {
						t.Fatalf("%s is %d bytes", name, len(b))
					}
					st, _ := os.Stat(filepath.Join(dir, name))
					if sys, ok := st.Sys().(*syscall.Stat_t); !ok || sys.Nlink != 1 || st.Mode().Perm() != 0o600 {
						t.Fatalf("%s: mode %v, a temporary name still links to it or it is not 0600", name, st.Mode())
					}
				}
				// The next start reads the keys, and clears what was left.
				k2, err := loadKeys(dir)
				if err != nil || !bytes.Equal(k1.mac, k2.mac) {
					t.Fatalf("the key is not kept: %v", err)
				}
				noTemporaryLeft(t, dir)
				neighbourUntouched(t, outside)
			})
		}
	}
}

// A start killed after its key has its name and before the temporary name is
// gone leaves a second name of the key; the next start, which reads the key,
// removes it, and nothing else that happens to end in .tmp.
func TestKeysSecondNameOfAKeyIsCleared(t *testing.T) {
	dir := t.TempDir()
	k1, err := loadKeys(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, second := range []string{"password-hmac.key.tmp", "password-hmac.key.tmp.77.0123abcd"} {
		if err := os.Link(filepath.Join(dir, "password-hmac.key"), filepath.Join(dir, second)); err != nil {
			t.Skipf("no hard links here: %v", err)
		}
	}
	holdName(t, filepath.Join(dir, "ssh-host-ed25519.seed.tmp.1.dir")) // cannot be cleared: stops nothing
	for _, other := range []string{"notes.tmp", "password-hmac.keys.tmp", "password-hmac.key.tmpl"} {
		if err := os.WriteFile(filepath.Join(dir, other), []byte("someone's"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	k2, err := loadKeys(dir)
	if err != nil || !bytes.Equal(k1.mac, k2.mac) {
		t.Fatalf("the key is not kept: %v", err)
	}
	for _, second := range []string{"password-hmac.key.tmp", "password-hmac.key.tmp.77.0123abcd"} {
		if _, err := os.Lstat(filepath.Join(dir, second)); !os.IsNotExist(err) {
			t.Errorf("%s, a second name of the key, is still there: %v", second, err)
		}
	}
	for _, other := range []string{"notes.tmp", "password-hmac.keys.tmp", "password-hmac.key.tmpl"} {
		if b, _ := os.ReadFile(filepath.Join(dir, other)); string(b) != "someone's" {
			t.Errorf("%s is not a temporary name of a key and was removed", other)
		}
	}
	if st, _ := os.Stat(filepath.Join(dir, "password-hmac.key")); st.Sys().(*syscall.Stat_t).Nlink != 1 {
		t.Error("the key still has a second name")
	}
}

// Many first starts at once on one empty state directory: every one of them
// goes on with the keys the directory keeps. None goes on with a key of its
// own that lost, and none leaves a temporary name.
func TestKeysStartsAtOnce(t *testing.T) {
	const starts, rounds = 12, 40
	for round := 0; round < rounds; round++ {
		dir := t.TempDir()
		got := make([]keys, starts)
		errs := make([]error, starts)
		gate := make(chan struct{})
		var wg sync.WaitGroup
		for i := 0; i < starts; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-gate
				got[i], errs[i] = loadKeys(dir)
			}()
		}
		close(gate)
		wg.Wait()
		kept, err := loadKeys(dir)
		if err != nil {
			t.Fatalf("round %d: the directory holds no usable keys after the starts: %v", round, err)
		}
		for i := range got {
			if errs[i] != nil {
				t.Fatalf("round %d: start %d refused where it could have read the key another start made: %v", round, i, errs[i])
			}
			if !bytes.Equal(got[i].mac, kept.mac) || !bytes.Equal(got[i].host.PublicKey().Marshal(), kept.host.PublicKey().Marshal()) {
				t.Fatalf("round %d: start %d went on with a key that is not the one kept", round, i)
			}
		}
		noTemporaryLeft(t, dir)
	}
}

// The same for the canary: a start goes on with the canary the directory
// keeps, whose hash is the one beside it, or it refuses (a start that has
// written the hash clears what it takes for leftovers, and may take the
// temporary file of one still on its way); it never plants a canary of its
// own, and the first to write the hash always goes on.
func TestCanaryStartsAtOnce(t *testing.T) {
	const starts, rounds = 12, 40
	for round := 0; round < rounds; round++ {
		dir := t.TempDir()
		got := make([]string, starts)
		errs := make([]error, starts)
		gate := make(chan struct{})
		var wg sync.WaitGroup
		for i := 0; i < starts; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-gate
				got[i], errs[i] = loadCanary(dir)
			}()
		}
		close(gate)
		wg.Wait()
		kept, err := loadCanary(dir)
		if err != nil {
			t.Fatalf("round %d: no usable canary after the starts: %v", round, err)
		}
		went := 0
		for i := range got {
			if errs[i] != nil {
				continue
			}
			went++
			if got[i] != kept {
				t.Fatalf("round %d: start %d went on with a canary that is not the one kept", round, i)
			}
		}
		if went == 0 {
			t.Fatalf("round %d: every start refused: %v", round, errs[0])
		}
		sum := sha256.Sum256([]byte(kept))
		if h, _ := os.ReadFile(filepath.Join(dir, "canary.sha256")); strings.TrimSpace(string(h)) != hex.EncodeToString(sum[:]) {
			t.Fatalf("round %d: canary.sha256 is not the kept canary's hash", round)
		}
	}
}

// Where the filesystem has no hard links a key is made under its own name,
// as before there was a temporary one: the start works, the key is 0600 and
// kept, and nothing is left behind.
func TestKeysOnAFilesystemWithoutHardLinks(t *testing.T) {
	saved := linkOwnFile
	t.Cleanup(func() { linkOwnFile = saved })
	links := 0
	linkOwnFile = func(*os.Root, string, string) error {
		links++
		return &os.LinkError{Op: "link", Old: "tmp", New: "name", Err: syscall.EPERM}
	}
	dir := t.TempDir()
	k1, err := loadKeys(dir)
	if err != nil {
		t.Fatalf("no key can be made without hard links: %v", err)
	}
	canary, err := loadCanary(dir)
	if err != nil {
		t.Fatalf("no canary can be made without hard links: %v", err)
	}
	if links != 3 {
		t.Fatalf("%d links tried, want one for each of the two keys and the canary", links)
	}
	noTemporaryLeft(t, dir)
	for name, size := range map[string]int{"ssh-host-ed25519.seed": 32, "password-hmac.key": 32, "canary.key": len(canary) + 1} {
		st, err := os.Lstat(filepath.Join(dir, name))
		if err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0o600 || int(st.Size()) != size {
			t.Fatalf("%s: %v, %v", name, st, err)
		}
	}
	k2, err := loadKeys(dir)
	if err != nil || !bytes.Equal(k1.mac, k2.mac) {
		t.Fatalf("the key is not kept: %v", err)
	}
	if again, err := loadCanary(dir); err != nil || again != canary {
		t.Fatalf("the canary is not kept: %v", err)
	}
	// A key another start made meanwhile is read, not written over.
	dir = t.TempDir()
	linkOwnFile = func(root *os.Root, tmp, name string) error {
		if err := os.WriteFile(filepath.Join(dir, name), bytes.Repeat([]byte{7}, 32), 0o600); err != nil {
			t.Fatal(err)
		}
		return &os.LinkError{Op: "link", Old: tmp, New: name, Err: syscall.EPERM}
	}
	k3, err := loadKeys(dir)
	if err != nil || !bytes.Equal(k3.mac, bytes.Repeat([]byte{7}, 32)) {
		t.Fatalf("a key that appeared meanwhile was not the one used: %v", err)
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

// canaryKeyBytes is canary.key's size: the key and its newline.
const canaryKeyBytes = len(canaryPrefix) + canaryBodyLen + 1

// The canary takes its name only when whole, like a key, and a canary that
// is there but not one says what to do.
func TestCanaryTakesItsNameOnlyWhenWhole(t *testing.T) {
	dir, outside := stateWithNeighbour(t)
	if err := os.Symlink("../neighbour", filepath.Join(dir, "canary.key.tmp")); err != nil {
		t.Fatal(err)
	}
	linked := watchLinks(t, dir, map[string]int{"canary.key": canaryKeyBytes})
	key, err := loadCanary(dir)
	if err != nil {
		t.Fatalf("what a killed start left stops the next one: %v", err)
	}
	if len(*linked) != 1 {
		t.Fatalf("the canary was named by %d links, want 1", len(*linked))
	}
	neighbourUntouched(t, outside)
	if k := regularFile(t, filepath.Join(dir, "canary.key")); strings.TrimSpace(string(k)) != key {
		t.Fatal("canary.key does not hold the canary")
	}
	// A canary that is there is read: nothing is made, and what was left
	// under a temporary name is cleared.
	if again, err := loadCanary(dir); err != nil || again != key || len(*linked) != 1 {
		t.Fatalf("the canary is not kept, or was made again: %v", err)
	}
	noTemporaryLeft(t, dir)
	neighbourUntouched(t, outside)
	if err := os.WriteFile(filepath.Join(dir, "canary.key"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadCanary(dir); err == nil || !strings.Contains(err.Error(), "not a uhk_ key") || !strings.Contains(err.Error(), "remove it") {
		t.Fatalf("refusal = %v, want what is wrong and what to do", err)
	}
}

// The hash's temporary name is the start's own too: what holds the one name
// an earlier build used, even something that cannot be cleared, stops no
// start, and two starts never meet on a name (twelve at once could all
// refuse when they did).
func TestCanaryHashTemporaryNameIsTheStartsOwn(t *testing.T) {
	dir := t.TempDir()
	holdName(t, filepath.Join(dir, "canary.sha256.tmp"))
	key, err := loadCanary(dir)
	if err != nil {
		t.Fatalf("something under the old temporary name of the hash stops the start: %v", err)
	}
	sum := sha256.Sum256([]byte(key))
	if h := regularFile(t, filepath.Join(dir, "canary.sha256")); strings.TrimSpace(string(h)) != hex.EncodeToString(sum[:]) {
		t.Fatalf("canary.sha256 = %q", h)
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), "canary.sha256.tmp.") {
			t.Fatalf("the hash's own temporary file is left behind: %s", e.Name())
		}
	}
	// What a killed start left under a temporary name of the new form goes
	// with the next start.
	if err := os.WriteFile(filepath.Join(dir, "canary.sha256.tmp.99.0badcafe"), []byte("cut"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadCanary(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "canary.sha256.tmp.99.0badcafe")); !os.IsNotExist(err) {
		t.Fatalf("a killed start's temporary file of the hash is still there: %v", err)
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

// What a start meets when another start is ahead of it, made to happen:
// the name taken just before its link, and its temporary file cleared by a
// start that has already read the key. Either way it goes on with the key
// that is there, not with its own.
func TestKeysAnotherStartIsAhead(t *testing.T) {
	theirs := bytes.Repeat([]byte{9}, 32)
	saved := linkOwnFile
	t.Cleanup(func() { linkOwnFile = saved })
	for how, ahead := range map[string]func(dir, tmp, name string){
		"the name is taken": func(dir, tmp, name string) {
			if err := os.WriteFile(filepath.Join(dir, name), theirs, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"the name is taken and the temporary file cleared": func(dir, tmp, name string) {
			if err := os.WriteFile(filepath.Join(dir, name), theirs, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(dir, tmp)); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(how, func(t *testing.T) {
			dir := t.TempDir()
			linkOwnFile = func(root *os.Root, tmp, name string) error {
				ahead(dir, tmp, name)
				return saved(root, tmp, name)
			}
			k, err := loadKeys(dir)
			if err != nil {
				t.Fatalf("the start refused where it could read the other start's key: %v", err)
			}
			if !bytes.Equal(k.mac, theirs) {
				t.Fatal("the start went on with its own key, not the one kept")
			}
			if b := regularFile(t, filepath.Join(dir, "password-hmac.key")); !bytes.Equal(b, theirs) {
				t.Fatal("the key that was there was written over")
			}
			noTemporaryLeft(t, dir)
		})
	}
	// Its temporary file gone and no key there: it refuses, it does not
	// go on with a key the directory does not hold.
	dir := t.TempDir()
	linkOwnFile = func(root *os.Root, tmp, name string) error {
		if err := os.Remove(filepath.Join(dir, tmp)); err != nil {
			t.Fatal(err)
		}
		return saved(root, tmp, name)
	}
	if _, err := loadKeys(dir); err == nil {
		t.Fatal("a start whose key never took its name went on")
	}
}
