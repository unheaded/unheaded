// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"unheaded/pkg/upc"
)

// TestBootImage builds every program of the image and the image itself, in a
// directory of its own, and reads both back with pkg/upc, the package whose
// formats the build tools copy.
func TestBootImage(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	programs := []struct{ dir, file, inImage, text string }{
		{"arch/mbc/boot/init", "init.upcf", "/init", "MBC Linux init starting"},
		{"demos/mbc/shell", "shell.upcf", "/bin/sh", "mbc-linux> "},
		{"demos/mbc/shell", "shell.upcf", "/bin/sh", "Commands: echo cat ls ps uname uptime exit help"},
		{"arch/mbc/userspace/echo", "echo.upcf", "/bin/echo", ""},
		{"arch/mbc/userspace/cat", "cat.upcf", "/bin/cat", ""},
		{"arch/mbc/userspace/ls", "ls.upcf", "/bin/ls", ""},
		{"arch/mbc/userspace/ps", "ps.upcf", "/bin/ps", ""},
		{"arch/mbc/userspace/uname", "uname.upcf", "/bin/uname", "MBC Linux 0.1 UPC"},
		{"arch/mbc/userspace/uptime", "uptime.upcf", "/bin/uptime", ""},
	}
	want := map[string][]byte{"/dev/console": {}, "/etc/hostname": []byte("mbc-linux\n")}
	for _, p := range programs {
		if want[p.inImage] == nil {
			dir := filepath.Join(work, p.dir)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("go", "run", filepath.Join(root, p.dir, "build.go"))
			cmd.Dir = dir
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("build %s: %v\n%s", p.dir, err, out)
			}
			bin, err := os.ReadFile(filepath.Join(dir, p.file))
			if err != nil {
				t.Fatal(err)
			}
			_, text, data, err := upc.ParseUPCFlat(bin)
			if err != nil || len(text) == 0 || len(bin) != 32+4*(len(text)+len(data)) {
				t.Errorf("%s: %d bytes, %d text and %d data words, %v", p.file, len(bin), len(text), len(data), err)
			}
			want[p.inImage] = bin
		}
		if !bytes.Contains(want[p.inImage], []byte(p.text)) {
			t.Errorf("%s does not hold %q", p.file, p.text)
		}
	}

	if err := os.MkdirAll(filepath.Join(work, "arch/mbc/boot"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(work)
	main()
	img, err := os.ReadFile("arch/mbc/boot/rootfs.img")
	if err != nil {
		t.Fatal(err)
	}
	if len(img) != upc.UNFSTotalBlocks*upc.UNFSBlockSize {
		t.Fatalf("the image is %d bytes", len(img))
	}
	fs := make([]uint32, len(img)/4)
	for i := range fs {
		fs[i] = binary.LittleEndian.Uint32(img[4*i:])
	}
	if names := upc.ListFiles(fs); len(names) != len(want) {
		t.Errorf("the image holds %v", names)
	}
	free := uint32(unfsTotalBlocks - unfsFirstDataBlock)
	for name, data := range want {
		got, err := upc.ReadFile(fs, name)
		if err != nil || !bytes.Equal(got, data) {
			t.Errorf("%s: %d bytes in the image, want %d (%v)", name, len(got), len(data), err)
			continue
		}
		mode, kind := uint32(0o755), uint32(upc.UNFSTypeFile)
		switch name {
		case "/dev/console":
			mode, kind = 0o666, upc.UNFSTypeDevice
		case "/etc/hostname":
			mode = 0o644
		}
		ino := upc.LookupInode(fs, name)
		if ino.Mode != mode || ino.FileType != kind {
			t.Errorf("%s: mode %o, type %d", name, ino.Mode, ino.FileType)
		}
		free -= ino.BlockCount
	}
	// pkg/upc can go on where the tool stopped: the superblock is right.
	if sb := readSuperblock(fs); sb.Magic != upc.UNFSMagic || sb.FreeBlks != free {
		t.Errorf("superblock %+v, want %d free blocks", sb, free)
	}
	if _, err := upc.AddFile(fs, "/more", []byte("more"), 0o644); err != nil {
		t.Error(err)
	}
}

// What does not fit is refused and changes nothing.
func TestAddFileRefuses(t *testing.T) {
	fs := formatFilesystem()
	if _, err := addFile(fs, "/a", make([]byte, 3*unfsBlockSize+1), 0, unfsTypeFile); err != nil {
		t.Fatal(err)
	}
	before := slices.Clone(fs)
	if _, err := addFile(fs, "/a-name-of-twenty-eight-byte", nil, 0, unfsTypeFile); err == nil {
		t.Error("a name with no room for its end was taken")
	}
	if _, err := addFile(fs, "/big", make([]byte, (unfsTotalBlocks-unfsFirstDataBlock-3)*unfsBlockSize), 0, unfsTypeFile); err == nil {
		t.Error("a file larger than the free space was taken")
	}
	if !slices.Equal(fs, before) {
		t.Error("a refused file changed the image")
	}
	if _, err := addFile(fs, "/b", []byte("b"), 0, unfsTypeFile); err != nil {
		t.Fatal(err)
	}
	if a, b := readInode(fs, 0), readInode(fs, 1); a.BlockCount != 4 || b.BlockStart != a.BlockStart+4 {
		t.Errorf("blocks %d+%d, then %d", a.BlockStart, a.BlockCount, b.BlockStart)
	}
	for i := 2; i < unfsMaxInodes; i++ {
		if _, err := addFile(fs, "/f", nil, 0, unfsTypeFile); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := addFile(fs, "/f", nil, 0, unfsTypeFile); err == nil {
		t.Error("a file without a free inode was taken")
	}
}
