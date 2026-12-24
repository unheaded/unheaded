// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package listen is the Zhen web app's only listener: one Unix socket,
// behind zhen-ui-front (ADR-138). The app binds no TCP port and holds no TLS
// code. cmd/zhen-ui-front terminates TLS and proxies to this socket, so a
// request that reaches the app arrived over that listener or came from an
// account that can open the socket: the app's own, and the front's through
// the group of a setgid directory. Nobody else can connect, which is why the
// app may believe two things it is told here:
//
//   - every request is https;
//   - the client's address is the front's X-Unheaded-Client-Addr, which the
//     front sets from the TCP peer after deleting any copy the client sent.
//
// A third thing, who is logged in, is believed only of a peer the kernel
// says is the front's account (SO_PEERCRED: the group of the socket's setgid
// directory, and not this app's own account). The app's account can open the
// socket too, and must not be able to name a person to itself. This package
// says which peer that is (Request.Front); it reads none of those headers.
//
// No other forwarding header is read, here or anywhere in the app.
package listen

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	// SocketEnv names the socket when the command line does not.
	SocketEnv = "ZHEN_UI_SOCKET"
	// DefaultSocket is the default of zhen-ui-front's --socket too. The host
	// makes the directory (deploy/systemd/README.md#zhen-ui-front), never the
	// app.
	DefaultSocket = "/run/unheaded-zhen-ui/app.sock"
	// ClientAddrHeader carries the TCP peer's address from the front.
	ClientAddrHeader = "X-Unheaded-Client-Addr"
	// LocalPeer is the client of a request that names none: a local account
	// that opened the socket itself. Never a loopback address, so nothing
	// that trusts loopback trusts it.
	LocalPeer = "<local>"

	// retiredBindEnv was the TCP address of the app before ADR-138.
	retiredBindEnv = "ZHEN_BIND_ADDR"
	// maxPath keeps the path inside sockaddr_un's 108 bytes with its NUL.
	maxPath      = 107
	probeTimeout = 2 * time.Second
	// lockSuffix names the lock file beside the socket.
	lockSuffix = ".lock"
	// maxFD bounds a descriptor before it is narrowed to the int getsockopt
	// takes.
	maxFD = 1<<31 - 1
)

// Path is the socket's path: ZHEN_UI_SOCKET, or DefaultSocket. The retired
// TCP setting is an error, and so is a value that is not a clean absolute
// path.
func Path(getenv func(string) string) (string, error) {
	if err := CheckRetired(getenv); err != nil {
		return "", err
	}
	path := getenv(SocketEnv)
	if path == "" {
		path = DefaultSocket
	}
	if err := CheckPath(path); err != nil {
		return "", fmt.Errorf("%s: %w", SocketEnv, err)
	}
	return path, nil
}

// CheckRetired refuses the TCP address setting of the time before ADR-138.
func CheckRetired(getenv func(string) string) error {
	if strings.TrimSpace(getenv(retiredBindEnv)) != "" {
		return errors.New(retiredBindEnv + " is retired (ADR-138): the app binds no TCP port. " +
			"Unset it; the listen address is zhen-ui-front's --listen")
	}
	return nil
}

// CheckPath refuses a socket path that is not absolute, that names somewhere
// other than it reads, or that does not fit in a socket address.
func CheckPath(path string) error {
	switch {
	case !filepath.IsAbs(path), filepath.Clean(path) != path:
		return fmt.Errorf("%q is not a clean absolute path to a Unix socket", path)
	case len(path) > maxPath:
		return fmt.Errorf("%q is longer than a socket path may be (%d bytes)", path, maxPath)
	}
	return nil
}

// group is the group whose members may be the front, if there is one.
type group struct {
	gid uint32
	set bool
}

// Listener is the bound socket. Closing it removes the socket's file, if the
// file is still the one it made, and lets the next copy start.
type Listener struct {
	*net.UnixListener
	path  string
	made  fs.FileInfo // the socket's file, as Bind left it
	lock  *os.File
	close sync.Once
	front group
	peer  func(net.Conn) *syscall.Ucred
}

// Close stops listening. The app never deletes what it did not make: another
// file that has come to the path stays.
func (l *Listener) Close() error {
	err := net.ErrClosed
	l.close.Do(func() {
		if now, statErr := os.Lstat(l.path); statErr == nil && os.SameFile(now, l.made) {
			_ = os.Remove(l.path)
		}
		err = l.UnixListener.Close()
		_ = l.lock.Close() // last: until here no other copy looks at the path
	})
	return err
}

// Bind binds and listens on the Unix socket at path.
//
// Mode 0600. In a setgid directory the socket takes the directory's group,
// and it is then 0660 so that group can connect: the host gives the
// directory the front's own group, of which the front is the only member,
// and neither account joins the other's group. Either mode comes from the
// umask at bind, so there is no moment the socket is wider. Never a bit for
// others.
//
// A lock file beside the socket is held from before the path is looked at
// until the socket is gone, so of two copies started at once one binds and
// the other is refused. The file is this account's alone (0600) and stays:
// removing it would let two copies lock two files of the same name.
//
// The umask is the process's: call Bind before anything else makes files.
func Bind(path string) (*Listener, error) {
	if err := CheckPath(path); err != nil {
		return nil, err
	}
	front, err := checkDirectory(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	lock, err := takeLock(path + lockSuffix)
	if err != nil {
		return nil, err
	}
	ln, made, err := bindLocked(path, front.set)
	if err != nil {
		_ = lock.Close()
		return nil, err
	}
	return &Listener{UnixListener: ln, path: path, made: made, lock: lock, front: front, peer: peerCred}, nil
}

// takeLock holds path exclusively until the file is closed, which the end of
// the process does too.
func takeLock(path string) (*os.File, error) {
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CREAT|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = syscall.Close(fd)
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("%s is locked by another copy; is the app running?", path)
		}
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	return os.NewFile(uintptr(fd), path), nil
}

// bindLocked is Bind with the lock held.
func bindLocked(path string, setgid bool) (*net.UnixListener, fs.FileInfo, error) {
	if err := clearStale(path); err != nil {
		return nil, nil, err
	}
	want, mask := fs.FileMode(0o600), 0o177
	if setgid {
		want, mask = 0o660, 0o117
	}
	old := syscall.Umask(mask)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	syscall.Umask(old)
	if err != nil {
		return nil, nil, fmt.Errorf("bind: %w", err)
	}
	fi, err := os.Lstat(path)
	if err == nil && fi.Mode().Perm() != want {
		// A default ACL on the directory can take the front's bits away.
		err = fmt.Errorf("mode is %04o, expected %04o", fi.Mode().Perm(), want)
	}
	if err != nil {
		_ = ln.Close()
		return nil, nil, fmt.Errorf("socket %s: %w", path, err)
	}
	ln.SetUnlinkOnClose(false) // Listener.Close looks first
	return ln, fi, nil
}

// checkDirectory judges the socket's directory as lstat sees it, and names
// the front's group: that of a setgid directory.
func checkDirectory(dir string) (group, error) {
	var st syscall.Stat_t
	if err := syscall.Lstat(dir, &st); err != nil {
		return group{}, fmt.Errorf("socket directory %s: %w (the host makes it: deploy/systemd/README.md#zhen-ui-front)", dir, err)
	}
	if err := judgeDirectory(dir, &st, os.Geteuid()); err != nil {
		return group{}, err
	}
	if st.Mode&syscall.S_ISGID == 0 {
		return group{}, nil
	}
	return group{gid: st.Gid, set: true}, nil
}

// judgeDirectory wants a real directory, this account's or root's, that no
// group and no other account can write: whoever can write it can put its own
// socket where the front looks.
func judgeDirectory(dir string, st *syscall.Stat_t, own int) error {
	switch {
	case st.Mode&syscall.S_IFMT != syscall.S_IFDIR:
		return fmt.Errorf("socket directory %s is not a directory", dir)
	case st.Uid != 0 && int64(st.Uid) != int64(own):
		return fmt.Errorf("socket directory %s belongs to uid %d, not to this account or root", dir, st.Uid)
	case st.Mode&0o022 != 0:
		return fmt.Errorf("socket directory %s is writable by its group or by others (mode %04o)", dir, st.Mode&0o7777)
	}
	return nil
}

// clearStale removes a socket nobody listens on. Anything else at the path,
// or a socket that answers, is an error: the app never deletes what it did
// not make.
func clearStale(path string) error {
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("socket: %w", err)
	}
	if fi.Mode()&fs.ModeSocket == 0 {
		return fmt.Errorf("%s exists and is not a socket; remove it by hand", path)
	}
	conn, err := net.DialTimeout("unix", path, probeTimeout)
	switch {
	case err == nil:
		_ = conn.Close()
		return fmt.Errorf("socket %s already has a listener; is the app running?", path)
	case errors.Is(err, syscall.ECONNREFUSED):
		return os.Remove(path)
	}
	return fmt.Errorf("socket %s exists and cannot be probed: %w", path, err)
}

// Request is what the listener knows of a request beyond its bytes.
type Request struct {
	// Scheme is "https" for a request off the socket.
	Scheme string
	// Client is the address the front recorded, one spelling per address, or
	// LocalPeer.
	Client string
	// Front reports that the kernel named the peer as the front's account.
	// Only then may a header say who is logged in.
	Front bool
}

type requestKey struct{}
type frontKey struct{}

// From is what the listener knows of the request with this context. For one
// that did not come off the socket it is nothing: LocalPeer, not the front.
func From(ctx context.Context) Request {
	if in, ok := ctx.Value(requestKey{}).(Request); ok {
		return in
	}
	return Request{Client: LocalPeer}
}

// NewContext is ctx with what a listener knows of a request. Serve calls it
// for every request; a test calls it in place of a socket.
func NewContext(ctx context.Context, in Request) context.Context {
	return context.WithValue(ctx, requestKey{}, in)
}

// Serve runs srv on the socket until srv is shut down. It is the one way to
// serve on it: it sets srv's ConnContext and wraps its Handler, so every
// request has its Request.
func (l *Listener) Serve(srv *http.Server) error {
	own := os.Geteuid()
	srv.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		return context.WithValue(ctx, frontKey{}, peerIsFront(l.peer(c), l.front, own))
	}
	next := srv.Handler
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		front, _ := r.Context().Value(frontKey{}).(bool)
		in := Request{Scheme: "https", Client: ClientAddr(r.Header.Values(ClientAddrHeader)), Front: front}
		next.ServeHTTP(w, r.WithContext(NewContext(r.Context(), in)))
	})
	return srv.Serve(l)
}

// ClientAddr is the front's client address as a plain IP, or LocalPeer when
// the header is absent, repeated, or not exactly one address. One spelling
// per address, as the front writes it: no zone, and an IPv4-mapped address
// as IPv4.
func ClientAddr(values []string) string {
	if len(values) != 1 {
		return LocalPeer
	}
	addr, err := netip.ParseAddr(values[0])
	if err != nil || addr.Zone() != "" {
		return LocalPeer
	}
	return addr.Unmap().String()
}

// peerCred is the process at the other end of a Unix socket, as the kernel
// recorded it at connect, or nil where that cannot be had.
func peerCred(c net.Conn) *syscall.Ucred {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return nil
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return nil
	}
	var cred *syscall.Ucred
	if raw.Control(func(fd uintptr) {
		if fd > maxFD {
			err = syscall.EBADF
			return
		}
		cred, err = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}) != nil || err != nil {
		return nil
	}
	return cred
}

// peerIsFront reports whether a peer is the front's account: its group is
// the group of the socket's setgid directory (the front's own, of which it
// is the only member) and it is not this app's own account. With no setgid
// directory only this account can open the socket, and nobody is the front.
func peerIsFront(cred *syscall.Ucred, front group, own int) bool {
	return cred != nil && front.set && cred.Gid == front.gid && int64(cred.Uid) != int64(own)
}
