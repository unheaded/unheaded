// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package boundedfile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestRead(t *testing.T) {
	dir := t.TempDir()
	at := func(n string) string { return filepath.Join(dir, n) }
	if err := os.WriteFile(at("a"), []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a", at("link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/hostname", at("out")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(at("pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(at("dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	me, other := uint32(os.Getuid()), uint32(os.Getuid())+1
	for _, tc := range []struct {
		name, file string
		o          Options
		want       error // nil: read whole
	}{
		{"exactly the cap", "a", Options{Max: 10}, nil},
		{"one byte over", "a", Options{Max: 9}, ErrTooLarge},
		{"its writer's", "a", Options{Max: 10, Owner: &me}, nil},
		{"another account's", "a", Options{Max: 10, Owner: &other}, ErrOwner},
		{"a link", "link", Options{Max: 10}, ErrNotRegular},
		{"a link, followed", "link", Options{Max: 10, Follow: true}, nil},
		{"a pipe", "pipe", Options{Max: 10}, ErrNotRegular},
		{"a pipe, followed", "pipe", Options{Max: 10, Follow: true}, ErrNotRegular},
		{"a directory", "dir", Options{Max: 10}, ErrNotRegular},
		{"nothing", "none", Options{Max: 10}, fs.ErrNotExist},
	} {
		done := make(chan struct{})
		go func() {
			defer close(done)
			raw, info, err := Read(at(tc.file), tc.o)
			if !errors.Is(err, tc.want) || (tc.want == nil) != (string(raw) == "0123456789" && info != nil) {
				t.Errorf("%s: %q %v, want error %v", tc.name, raw, err, tc.want)
			}
		}()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: the read hangs", tc.name)
		}
	}
	for _, name := range []string{"out", "../x"} {
		if raw, _, err := ReadIn(dir, name, Options{Max: 1 << 10, Follow: true}); err == nil {
			t.Errorf("%s led out of the directory: %q", name, raw)
		}
	}
}

// A file its writer replaces all the time is read each time: a rename between
// the two looks is not a link.
func TestReadWhileReplaced(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a")
	put := func() {
		if err := os.WriteFile(path+".tmp", []byte("x"), 0o600); err != nil {
			t.Error(err)
		}
		if err := os.Rename(path+".tmp", path); err != nil {
			t.Error(err)
		}
	}
	put()
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				put()
				time.Sleep(200 * time.Microsecond)
			}
		}
	}()
	for range 3000 {
		if raw, _, err := Read(path, Options{Max: 10}); err != nil || string(raw) != "x" {
			t.Errorf("%q %v", raw, err)
			break
		}
	}
	close(stop)
	<-done
}
