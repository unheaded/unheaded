// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package listen

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The cases of raft/tests/test_zhen_socket.py under their own names. None
// runs in parallel: Bind sets the process's umask for a moment.

// repoFile reads a file of the repository, by its path from the top.
func repoFile(t *testing.T, parts ...string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(append([]string{"..", "..", "..", ".."}, parts...)...))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// rundir is a short private directory: a socket path has 107 bytes to fit in.
func rundir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "zs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// A test may have left it one this account cannot write.
		if err := errors.Join(syscall.Chmod(d, 0o700), os.RemoveAll(d)); err != nil {
			t.Error(err)
		}
	})
	if err := syscall.Chmod(d, 0o700); err != nil {
		t.Fatal(err)
	}
	return d
}

func mode(t *testing.T, path string) uint32 {
	t.Helper()
	var st syscall.Stat_t
	if err := syscall.Lstat(path, &st); err != nil {
		t.Fatal(err)
	}
	return st.Mode & 0o7777
}

func inode(t *testing.T, path string) uint64 {
	t.Helper()
	var st syscall.Stat_t
	if err := syscall.Lstat(path, &st); err != nil {
		t.Fatal(err)
	}
	return st.Ino
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return !errors.Is(err, fs.ErrNotExist)
}

func mustBind(t *testing.T, path string) *Listener {
	t.Helper()
	ln, err := Bind(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return ln
}

func env(kv ...string) func(string) string {
	m := map[string]string{}
	for i := 0; i < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return func(k string) string { return m[k] }
}

// answer is what the echo handler says of the request it was given.
type answer struct {
	Addr, Scheme, Host string
	Front              bool
}

// serve runs the echo handler on ln through the wrapper the app gets.
func serve(t *testing.T, ln *Listener) {
	t.Helper()
	srv := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			in := From(r.Context())
			body, _ := json.Marshal(answer{Addr: in.Client, Scheme: in.Scheme, Host: r.Host, Front: in.Front})
			_, _ = w.Write(body)
		}),
	}
	done := make(chan error, 1)
	go func() { done <- ln.Serve(srv) }()
	t.Cleanup(func() {
		_ = srv.Close()
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("serve: %v", err)
		}
	})
}

func served(t *testing.T) string {
	t.Helper()
	path := filepath.Join(rundir(t), "app.sock")
	serve(t, mustBind(t, path))
	return path
}

// raw sends the bytes of one request and reads the answer.
func raw(t *testing.T, path, request string) answer {
	t.Helper()
	c, err := net.DialTimeout("unix", path, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(c, request); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	var a answer
	if err := json.NewDecoder(resp.Body).Decode(&a); err != nil {
		t.Fatal(err)
	}
	return a
}

// who asks with the header lines given, byte for byte.
func who(t *testing.T, path string, lines ...string) answer {
	t.Helper()
	head := "GET /who HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n"
	for _, l := range lines {
		head += l + "\r\n"
	}
	return raw(t, path, head+"\r\n")
}

// ── where the socket is ─────────────────────────────────────────────────

func TestTheDefaultSocketIsTheOneTheFrontDials(t *testing.T) {
	got, err := Path(env())
	if err != nil || got != "/run/unheaded-zhen-ui/app.sock" {
		t.Fatalf("Path = %q, %v", got, err)
	}
	front := regexp.MustCompile(`[ \t]+`).ReplaceAllString(repoFile(t, "cmd", "zhen-ui-front", "main.go"), " ")
	for _, want := range []string{
		`defaultSocket = "` + DefaultSocket + `"`,
		`clientAddrHeader = "` + ClientAddrHeader + `"`,
	} {
		if !strings.Contains(front, want) {
			t.Errorf("cmd/zhen-ui-front/main.go does not hold %s", want)
		}
	}
}

func TestTheEnvironmentNamesTheSocket(t *testing.T) {
	for _, c := range []struct{ value, want string }{
		{"/run/user/1000/unheaded-zhen-ui/app.sock", "/run/user/1000/unheaded-zhen-ui/app.sock"},
		{"", DefaultSocket},
	} {
		if got, err := Path(env(SocketEnv, c.value)); err != nil || got != c.want {
			t.Errorf("%q: Path = %q, %v, want %q", c.value, got, err, c.want)
		}
	}
}

func TestAnythingButACleanAbsolutePathRefuses(t *testing.T) {
	for _, bad := range []string{
		"127.0.0.1:20103", "0.0.0.0:20103", "localhost", "unix:///run/x/app.sock",
		"tcp://127.0.0.1:20103", "app.sock", "./app.sock", "/run/x/../app.sock",
		"/run/x//app.sock", "/run/x/", "@abstract", "/" + strings.Repeat("a", 107),
	} {
		if got, err := Path(env(SocketEnv, bad)); err == nil {
			t.Errorf("%q was taken as %q", bad, got)
		} else if !strings.Contains(err.Error(), SocketEnv) {
			t.Errorf("%q: the error does not name %s: %v", bad, SocketEnv, err)
		}
		if CheckPath(bad) == nil {
			t.Errorf("CheckPath took %q", bad)
		}
	}
	if err := CheckPath("/" + strings.Repeat("a", 106)); err != nil {
		t.Errorf("a path of 107 bytes fits: %v", err)
	}
}

func TestTheRetiredTCPSettingStopsTheApp(t *testing.T) {
	// An app that ignored it would come up loopback-only behind the front
	// while its operator believed the old address was served.
	for _, addr := range []string{"127.0.0.1", "10.10.20.1", "0.0.0.0", "::"} {
		_, err := Path(env("ZHEN_BIND_ADDR", addr))
		if err == nil || !strings.Contains(err.Error(), "ZHEN_BIND_ADDR is retired") {
			t.Errorf("ZHEN_BIND_ADDR=%s: %v", addr, err)
		}
	}
	if _, err := Path(env("ZHEN_BIND_ADDR", "  ")); err != nil {
		t.Errorf("a blank value is not set: %v", err)
	}
}

func TestTheAppHasNoTCPListenerAndNoTLSOfItsOwn(t *testing.T) {
	forbidden := []string{`"tcp`, "crypto/tls", "ListenTCP", "ListenAndServe", "ServeTLS", "ListenAll", "ListenAvailable", "X-Forwarded"}
	files, listens := 0, 0
	err := filepath.WalkDir(filepath.Join("..", ".."), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		files++
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, bad := range forbidden {
			if strings.Contains(string(b), bad) {
				t.Errorf("%s holds %s", path, bad)
			}
		}
		listens += strings.Count(string(b), "net.Listen")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// One place makes a listener, and only for a Unix socket.
	src, err := os.ReadFile("listen.go")
	if err != nil {
		t.Fatal(err)
	}
	if files < 1 || listens != 1 || strings.Count(string(src), `net.ListenUnix("unix",`) != 1 {
		t.Errorf("%d files, %d calls of net.Listen*; want one, net.ListenUnix in listen.go", files, listens)
	}
}

// ── who can open it ─────────────────────────────────────────────────────

func TestTheSocketIsOwnerOnly(t *testing.T) {
	path := filepath.Join(rundir(t), "app.sock")
	mustBind(t, path)
	fi, err := os.Lstat(path)
	if err != nil || fi.Mode()&os.ModeSocket == 0 {
		t.Fatalf("not a socket: %v, %v", fi, err)
	}
	if got := mode(t, path); got != 0o600 {
		t.Errorf("mode %04o, want 0600", got)
	}
}

func TestASetgidDirectoryLetsItsGroupConnectAndNobodyElse(t *testing.T) {
	// The host's layout: the directory carries the front's group and the
	// setgid bit, so the socket is born in that group.
	d := rundir(t)
	if err := syscall.Chmod(d, 0o2750); err != nil {
		t.Fatal(err)
	}
	if mode(t, d)&syscall.S_ISGID == 0 {
		t.Skip("this filesystem drops the setgid bit")
	}
	path := filepath.Join(d, "app.sock")
	mustBind(t, path)
	if got := mode(t, path); got != 0o660 {
		t.Errorf("mode %04o, want 0660", got)
	}
	var dir, sock syscall.Stat_t
	if err := errors.Join(syscall.Lstat(d, &dir), syscall.Lstat(path, &sock)); err != nil {
		t.Fatal(err)
	}
	if dir.Gid != sock.Gid {
		t.Errorf("the socket's group is %d, its directory's %d", sock.Gid, dir.Gid)
	}
}

func TestTheUmaskIsPutBack(t *testing.T) {
	before := syscall.Umask(0o022)
	defer syscall.Umask(before)
	d := rundir(t)
	mustBind(t, filepath.Join(d, "app.sock"))
	if after := syscall.Umask(0o022); after != 0o022 {
		t.Errorf("umask %04o after a bind, want 0022", after)
	}
	// And after a bind that fails: the directory cannot be written.
	if os.Geteuid() == 0 {
		return
	}
	if err := syscall.Chmod(d, 0o500); err != nil {
		t.Fatal(err)
	}
	if _, err := Bind(filepath.Join(d, "other.sock")); err == nil {
		t.Error("bound in a directory this account cannot write")
	}
	if after := syscall.Umask(0o022); after != 0o022 {
		t.Errorf("umask %04o after a failed bind, want 0022", after)
	}
}

func TestADirectoryOthersCanWriteRefuses(t *testing.T) {
	for _, m := range []uint32{0o777, 0o770, 0o757, 0o1777, 0o2770} {
		d := rundir(t)
		if err := syscall.Chmod(d, m); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(d, "app.sock")
		_, err := Bind(path)
		if err == nil || !strings.Contains(err.Error(), "writable") {
			t.Errorf("%04o: %v", m, err)
		}
		if exists(path) {
			t.Errorf("%04o: a socket was made", m)
		}
	}
}

func TestADirectoryOfAnotherAccountRefuses(t *testing.T) {
	const own = 16764
	for uid, ok := range map[uint32]bool{own: true, 0: true, 16755: false, 1000: false} {
		err := judgeDirectory("/run/x", &syscall.Stat_t{Mode: syscall.S_IFDIR | 0o750, Uid: uid}, own)
		if (err == nil) != ok {
			t.Errorf("a directory of uid %d: %v", uid, err)
		}
	}
}

func TestAMissingDirectoryRefusesAndIsNotMade(t *testing.T) {
	d := filepath.Join(rundir(t), "absent")
	if _, err := Bind(filepath.Join(d, "app.sock")); err == nil {
		t.Error("bound in a directory that is not there")
	}
	if exists(d) {
		t.Error("the directory was made")
	}
}

func TestASymlinkedDirectoryRefuses(t *testing.T) {
	d := rundir(t)
	target := filepath.Join(d, "real")
	if err := errors.Join(os.Mkdir(target, 0o700), os.Symlink(target, filepath.Join(d, "link"))); err != nil {
		t.Fatal(err)
	}
	if _, err := Bind(filepath.Join(d, "link", "app.sock")); err == nil {
		t.Error("bound through a symlinked directory")
	}
	if exists(filepath.Join(target, "app.sock")) {
		t.Error("a socket was made behind the link")
	}
}

func TestAFileAtThePathIsLeftAlone(t *testing.T) {
	path := filepath.Join(rundir(t), "app.sock")
	if err := os.WriteFile(path, []byte("not a socket"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Bind(path); err == nil {
		t.Error("bound over a file")
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "not a socket" {
		t.Errorf("the file reads %q, %v", b, err)
	}
}

func TestASymlinkAtThePathIsLeftAlone(t *testing.T) {
	d := rundir(t)
	path, target := filepath.Join(d, "app.sock"), filepath.Join(d, "elsewhere.sock")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if _, err := Bind(path); err == nil {
		t.Error("bound over a symlink")
	}
	if got, err := os.Readlink(path); err != nil || got != target {
		t.Errorf("the link reads %q, %v", got, err)
	}
	if exists(target) {
		t.Error("the link was followed")
	}
	// Nor is a link to a dead socket a dead socket.
	dead(t, target)
	if _, err := Bind(path); err == nil {
		t.Error("bound over a symlink to a dead socket")
	}
	if got, err := os.Readlink(path); err != nil || got != target {
		t.Errorf("the link reads %q, %v", got, err)
	}
}

// dead leaves a socket at path that nobody listens on: a crash.
func dead(t *testing.T, path string) {
	t.Helper()
	mask := syscall.Umask(0)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	syscall.Umask(mask)
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestADeadSocketIsReplaced(t *testing.T) {
	path := filepath.Join(rundir(t), "app.sock")
	dead(t, path)
	if got := mode(t, path); got != 0o777 {
		t.Fatalf("the dead socket is %04o", got)
	}
	mustBind(t, path)
	if got := mode(t, path); got != 0o600 {
		t.Errorf("mode %04o, want 0600", got)
	}
}

func TestARunningAppIsNotDisplaced(t *testing.T) {
	path := filepath.Join(rundir(t), "app.sock")
	mustBind(t, path)
	before := inode(t, path)
	_, err := Bind(path)
	if err == nil || !strings.Contains(err.Error(), "locked by another copy") {
		t.Errorf("a second bind: %v", err)
	}
	if after := inode(t, path); after != before {
		t.Error("the running app's socket was replaced")
	}
}

// The Python app takes no lock: what it listens on is found by asking.
func TestAListenerWithoutTheLockIsNotDisplaced(t *testing.T) {
	path := filepath.Join(rundir(t), "app.sock")
	other, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	before := inode(t, path)
	if _, err := Bind(path); err == nil || !strings.Contains(err.Error(), "already has a listener") {
		t.Errorf("a bind over it: %v", err)
	}
	if after := inode(t, path); after != before {
		t.Error("its socket was replaced")
	}
	// The refusal let go of the lock.
	_ = other.Close()
	mustBind(t, path)
}

// A listener whose queue is full answers neither yes nor "connection
// refused". Only the second makes a socket dead.
func TestASocketThatCannotBeAskedIsLeftAlone(t *testing.T) {
	path := filepath.Join(rundir(t), "app.sock")
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Close(fd) }()
	if err := errors.Join(syscall.Bind(fd, &syscall.SockaddrUnix{Name: path}), syscall.Listen(fd, 0)); err != nil {
		t.Fatal(err)
	}
	for full := false; !full; {
		c, err := net.DialTimeout("unix", path, 100*time.Millisecond)
		if err == nil {
			defer func() { _ = c.Close() }()
		}
		full = err != nil
	}
	before := inode(t, path)
	if _, err := Bind(path); err == nil || !strings.Contains(err.Error(), "cannot be probed") {
		t.Errorf("a bind over it: %v", err)
	}
	if !exists(path) || inode(t, path) != before {
		t.Error("the busy listener's socket was removed")
	}
}

func TestOfManyCopiesStartedAtOnceOneBinds(t *testing.T) {
	d := rundir(t)
	path := filepath.Join(d, "app.sock")
	for round := range 50 {
		dead(t, path)
		const copies = 4
		got, gate := make(chan *Listener, copies), make(chan struct{})
		for range copies {
			go func() {
				<-gate
				ln, _ := Bind(path)
				got <- ln
			}()
		}
		close(gate)
		var bound []*Listener
		for range copies {
			if ln := <-got; ln != nil {
				bound = append(bound, ln)
			}
		}
		if len(bound) != 1 {
			t.Errorf("round %d: %d copies bound", round, len(bound))
		} else if c, err := net.Dial("unix", path); err != nil {
			t.Errorf("round %d: the one that bound cannot be reached: %v", round, err)
		} else {
			_ = c.Close()
		}
		for _, ln := range bound {
			_ = ln.Close()
		}
		_ = os.Remove(path)
	}
}

func TestTheLockFileIsThisAccountsAlone(t *testing.T) {
	d := rundir(t)
	if err := syscall.Chmod(d, 0o2750); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(d, "app.sock")
	ln := mustBind(t, path)
	if got := mode(t, path+lockSuffix); got != 0o600 {
		t.Errorf("mode %04o, want 0600", got)
	}
	// It stays: a copy that waits on the file would hold the lock of one that
	// is gone, beside a third that made a new one.
	if err := ln.Close(); err != nil || !exists(path+lockSuffix) {
		t.Errorf("the lock file is gone with its copy (%v)", err)
	}
	// A link in its place is not followed.
	d = rundir(t)
	path = filepath.Join(d, "app.sock")
	if err := os.Symlink(filepath.Join(d, "elsewhere"), path+lockSuffix); err != nil {
		t.Fatal(err)
	}
	if _, err := Bind(path); err == nil || exists(filepath.Join(d, "elsewhere")) {
		t.Errorf("a lock through a symlink: %v", err)
	}
}

// aclDefault is a default ACL that gives the group nothing: a socket made in
// the directory is then 0600, and the front could not open it.
var aclDefault = []byte{
	2, 0, 0, 0, // version
	0x01, 0, 7, 0, 0xff, 0xff, 0xff, 0xff, // the owner
	0x04, 0, 0, 0, 0xff, 0xff, 0xff, 0xff, // the group
	0x20, 0, 0, 0, 0xff, 0xff, 0xff, 0xff, // others
}

func TestASocketWithAnotherModeIsNotServed(t *testing.T) {
	d := rundir(t)
	if err := syscall.Chmod(d, 0o2750); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Setxattr(d, "system.posix_acl_default", aclDefault, 0); err != nil {
		t.Skipf("this filesystem takes no ACL: %v", err)
	}
	path := filepath.Join(d, "app.sock")
	if _, err := Bind(path); err == nil || !strings.Contains(err.Error(), "mode is 0600, expected 0660") {
		t.Errorf("a socket the front cannot open: %v", err)
	}
	if exists(path) {
		t.Error("the socket was left behind")
	}
}

// The same for a stopped process, by SIGTERM: cmd/zhen-app's main_test.go.
func TestAStoppedAppTakesItsSocketWithIt(t *testing.T) {
	path := filepath.Join(rundir(t), "app.sock")
	ln := mustBind(t, path)
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	if exists(path) {
		t.Error("the socket is still there")
	}
	mustBind(t, path) // and the next copy may start
}

func TestAStoppingAppLeavesAnothersSocket(t *testing.T) {
	d := rundir(t)
	path := filepath.Join(d, "app.sock")
	ln := mustBind(t, path)
	if err := os.Rename(path, filepath.Join(d, "moved")); err != nil {
		t.Fatal(err)
	}
	other, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	if !exists(path) {
		t.Error("another's socket was removed")
	}
	if err := ln.Close(); !errors.Is(err, net.ErrClosed) {
		t.Errorf("a second Close: %v", err)
	}
}

// ── what the app believes of a request on the socket ────────────────────

func TestARequestOnTheSocketIsHTTPS(t *testing.T) {
	if got := who(t, served(t)); got.Scheme != "https" {
		t.Errorf("scheme %q", got.Scheme)
	}
}

func TestTheClientAddressIsTheOneTheFrontRecorded(t *testing.T) {
	path := served(t)
	for _, addr := range []string{"203.0.113.7", "2001:db8::7"} {
		if got := who(t, path, ClientAddrHeader+": "+addr); got.Addr != addr {
			t.Errorf("client %q, want %q", got.Addr, addr)
		}
	}
}

func TestAnAddressHasOneSpelling(t *testing.T) {
	for in, want := range map[string]string{
		"::ffff:203.0.113.7":   "203.0.113.7",
		"2001:0db8:0000::0007": "2001:db8::7",
		"203.0.113.7":          "203.0.113.7",
	} {
		if got := ClientAddr([]string{in}); got != want {
			t.Errorf("ClientAddr(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAnAddressThatIsNotOneAddressIsNobody(t *testing.T) {
	// Never loopback by default: a request that names no client gets no
	// loopback allowance.
	if _, err := netip.ParseAddr(LocalPeer); err == nil {
		t.Errorf("%q is an address", LocalPeer)
	}
	path := served(t)
	for _, value := range []string{
		"", "localhost", "203.0.113.7, 127.0.0.1", "203.0.113.7:4444", "127.0.0.1 ",
		"203.0.113.7/32", "fe80::1%eth0x", "::ffff:127.0.0.1%lo", "999.1.1.1",
	} {
		if got := ClientAddr([]string{value}); got != LocalPeer {
			t.Errorf("ClientAddr(%q) = %q", value, got)
		}
		if value != strings.TrimSpace(value) {
			continue // white space around a value is not part of it on the wire (RFC 9110, 5.5)
		}
		if got := who(t, path, ClientAddrHeader+": "+value); got.Addr != LocalPeer {
			t.Errorf("%q on the wire: client %q", value, got.Addr)
		}
	}
	if got := who(t, path); got.Addr != LocalPeer {
		t.Errorf("no header: client %q", got.Addr)
	}
}

func TestTwoCopiesOfTheHeaderAreNobody(t *testing.T) {
	line := ClientAddrHeader + ": 127.0.0.1"
	if got := who(t, served(t), line, line); got.Addr != LocalPeer {
		t.Errorf("client %q", got.Addr)
	}
}

func TestNoOtherHeaderNamesTheClient(t *testing.T) {
	path := served(t)
	for _, h := range []string{
		"X-Forwarded-For: 127.0.0.1", "X-Real-IP: 127.0.0.1", "Forwarded: for=127.0.0.1",
		"X-Client-IP: 127.0.0.1", "True-Client-IP: 127.0.0.1", "X_Unheaded_Client_Addr: 127.0.0.1",
	} {
		if got := who(t, path, h); got.Addr != LocalPeer {
			t.Errorf("%s: client %q", h, got.Addr)
		}
	}
}

func TestNoHeaderChangesTheSchemeOrTheHost(t *testing.T) {
	path := served(t)
	for _, h := range []string{"X-Forwarded-Proto: http", "X-Forwarded-Host: evil.example", "X-Forwarded-Port: 80", "X-Scheme: http"} {
		if got := who(t, path, h); got.Scheme != "https" || got.Host != "localhost" {
			t.Errorf("%s: %+v", h, got)
		}
	}
}

func TestARequestWithoutAHostHasNoNameTheAppServes(t *testing.T) {
	// The gate refuses the empty name (internal/gate).
	got := raw(t, served(t), "GET /who HTTP/1.0\r\n\r\n")
	if got.Host != "" || got.Addr != LocalPeer {
		t.Errorf("%+v", got)
	}
}

func TestARequestThatDidNotComeOffTheSocketIsBelievedNothing(t *testing.T) {
	if got := From(t.Context()); got != (Request{Client: LocalPeer}) {
		t.Errorf("%+v", got)
	}
}

// ── who is at the other end of the socket ───────────────────────────────

func TestTheFrontIsTheSetgidDirectorysGroupAndNotThisAccount(t *testing.T) {
	const own, frontGID = 16764, 16755
	setgid := group{gid: frontGID, set: true}
	for _, c := range []struct {
		name  string
		cred  *syscall.Ucred
		front group
		want  bool
	}{
		{"the front", &syscall.Ucred{Pid: 4242, Uid: 16755, Gid: 16755}, setgid, true},
		{"this app's own account", &syscall.Ucred{Pid: 4242, Uid: own, Gid: frontGID}, setgid, false},
		{"this app's own account, its own group", &syscall.Ucred{Pid: 4242, Uid: own, Gid: own}, setgid, false},
		{"another account", &syscall.Ucred{Pid: 4242, Uid: 1000, Gid: 1000}, setgid, false},
		{"root", &syscall.Ucred{Pid: 1}, setgid, false},
		{"a peer the kernel does not name", nil, setgid, false},
		{"no setgid directory: only this account can connect", &syscall.Ucred{Pid: 4242, Uid: 16755, Gid: 16755}, group{}, false},
		{"no setgid directory, a peer in group 0", &syscall.Ucred{Pid: 4242, Uid: 16755}, group{}, false},
	} {
		if got := peerIsFront(c.cred, c.front, own); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

func TestTheKernelNamesThePeerOfARealSocket(t *testing.T) {
	path := filepath.Join(rundir(t), "app.sock")
	ln := mustBind(t, path)
	client, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	conn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	got := peerCred(conn)
	if got == nil || int(got.Pid) != os.Getpid() || int(got.Uid) != os.Geteuid() || int(got.Gid) != os.Getegid() {
		t.Errorf("peer %+v", got)
	}
	_ = conn.Close()
	if got := peerCred(conn); got != nil {
		t.Errorf("a closed connection names %+v", got)
	}
	a, b := net.Pipe()
	defer func() { _, _ = a.Close(), b.Close() }()
	if peerCred(nil) != nil || peerCred(a) != nil {
		t.Error("something that is no socket has a peer")
	}
}

func TestAPeerThatIsNotTheFrontIsMarkedSoOnTheSocket(t *testing.T) {
	// This test's own process is the app's account: it can open the socket
	// and is not the front. Nothing it sends changes that.
	path := served(t)
	for _, h := range [][]string{nil, {
		"X-Unheaded-User: root", "X-Unheaded-Roles: admin", "X-Unheaded-Amr: pwd,hwk", "X-Unheaded-Act-Token: a.b.c",
		ClientAddrHeader + ": 203.0.113.7", "X-Unheaded-Front: true", "Front: true",
	}} {
		if who(t, path, h...).Front {
			t.Errorf("%v: believed as the front", h)
		}
	}
	// The same socket in a setgid directory, with a peer the kernel puts in
	// that directory's group: the front under another uid, this account not.
	for uid, want := range map[int]bool{os.Geteuid() + 1: true, os.Geteuid(): false} {
		path := filepath.Join(rundir(t), "app.sock")
		ln := mustBind(t, path)
		if ln.front.set {
			t.Fatal("a private directory names a front")
		}
		ln.front = group{gid: 16755, set: true}
		ln.peer = func(net.Conn) *syscall.Ucred { return &syscall.Ucred{Pid: 4242, Uid: uint32(uid), Gid: 16755} }
		serve(t, ln)
		if got := who(t, path).Front; got != want {
			t.Errorf("uid %d: front %v, want %v", uid, got, want)
		}
	}
}

func TestASetgidDirectoryTellsTheServerWhoTheFrontIs(t *testing.T) {
	// The host makes the directory setgid with the front's group; here the
	// group is this account's own, which is all a test can give it.
	d := rundir(t)
	if err := syscall.Chmod(d, 0o2750); err != nil {
		t.Fatal(err)
	}
	var st syscall.Stat_t
	if err := syscall.Lstat(d, &st); err != nil {
		t.Fatal(err)
	}
	if st.Mode&syscall.S_ISGID == 0 {
		t.Skip("this filesystem drops the setgid bit")
	}
	if ln := mustBind(t, filepath.Join(d, "app.sock")); ln.front != (group{gid: st.Gid, set: true}) {
		t.Errorf("front %+v, want group %d", ln.front, st.Gid)
	}
}
