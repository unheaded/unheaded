// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

// The bastion's shell is a table of answers. It runs nothing, opens no file
// and no socket: TestFakeShellImports holds this file to imports that cannot
// reach the host (ADR-154 P1). Whatever a stranger typed reaches the
// terminal and the log only through escape.

import (
	"fmt"
	"io"
	"net/netip"
	"path"
	"strings"
	"time"
)

const (
	maxCommands   = 200 // per session; the session ends there (D4)
	maxCommandLog = 256 // octets of one command kept in the log (D4)
	maxTyped      = 1000
)

type fakeShell struct {
	host      string
	user      string
	addr      netip.Addr
	peers     []peerInfo
	start     time.Time
	now       func() time.Time
	onCommand func(escaped string)
	onRead    func(bait string)
	hist      []string
	count     int
}

func (f *fakeShell) prompt() string { return f.user + "@" + f.host + ":~# " }

func (f *fakeShell) motd() string {
	return "Welcome to Ubuntu 24.04.1 LTS (GNU/Linux 6.8.0-49-generic x86_64)\r\n\r\n" +
		" * Documentation:  https://help.ubuntu.com\r\n\r\n" +
		"Last login: " + f.now().Add(-26*time.Hour-13*time.Minute).UTC().Format("Mon Jan _2 15:04:05 2006") + " from " + f.peerAddr(kindRouter) + "\r\n"
}

// run is one interactive session: a line editor over the terminal, until
// exit, end of input, or maxCommands.
func (f *fakeShell) run(t io.ReadWriter) {
	write := func(s string) bool { _, err := io.WriteString(t, s); return err == nil }
	if !write(f.motd()) || !write(f.prompt()) {
		return
	}
	var line []byte
	var b [1]byte
	esc, lastCR := 0, false
	for {
		n, err := t.Read(b[:])
		if n == 0 {
			if err != nil {
				return
			}
			continue
		}
		c := b[0]
		if esc == 1 { // after ESC: a CSI or SS3 sequence, or nothing
			esc = 0
			if c == '[' || c == 'O' {
				esc = 2
				continue
			}
		} else if esc == 2 { // inside the sequence, up to its final byte
			if c >= 0x40 && c <= 0x7e {
				esc = 0
			}
			continue
		}
		cr := lastCR
		lastCR = c == '\r'
		switch {
		case c == 0x1b:
			esc = 1
		case c == '\n' && cr:
		case c == '\r' || c == '\n':
			if !write("\r\n") {
				return
			}
			out, end := f.exec(line)
			line = line[:0]
			if out != "" && !write(strings.ReplaceAll(out, "\n", "\r\n")) {
				return
			}
			if end {
				return
			}
			if !write(f.prompt()) {
				return
			}
		case c == 0x7f || c == 0x08:
			if len(line) > 0 {
				line = line[:len(line)-1]
				if !write("\b \b") {
					return
				}
			}
		case c == 0x03:
			line = line[:0]
			if !write("^C\r\n" + f.prompt()) {
				return
			}
		case c == 0x04:
			if len(line) == 0 {
				_ = write("logout\r\n")
				return
			}
		case c < 0x20:
		case len(line) < maxTyped:
			line = append(line, c)
			echo := "?"
			if c < 0x7f {
				echo = string(rune(c))
			}
			if !write(echo) {
				return
			}
		}
	}
}

// exec logs one line and answers it; end says the session is over.
func (f *fakeShell) exec(line []byte) (string, bool) {
	cmd := strings.TrimSpace(string(line))
	if cmd == "" {
		return "", false
	}
	f.count++
	if f.onCommand != nil {
		f.onCommand(escape(line, maxCommandLog))
	}
	if len(f.hist) < maxCommands {
		f.hist = append(f.hist, escape([]byte(cmd), 120))
	}
	out, exit := f.answer(cmd)
	return out, exit || f.count >= maxCommands
}

func (f *fakeShell) peerAddr(kind string) string {
	for _, p := range f.peers {
		if p.Kind == kind {
			return p.V4.String()
		}
	}
	return f.addr.Prev().String()
}

func (f *fakeShell) files() map[string]string {
	var cfg, hist strings.Builder
	for _, p := range f.peers {
		user := "deploy"
		if p.Kind == kindRouter {
			user = "admin"
		}
		fmt.Fprintf(&cfg, "Host %s\n    HostName %s\n    User %s\n    IdentityFile ~/.ssh/id_ed25519\n\n", p.Name, p.V4, user)
		if p.Kind == kindWeb {
			fmt.Fprintf(&hist, "ssh deploy@%s\nscp release.tar.gz deploy@%s:/home/deploy/\n", p.Name, p.Name)
		}
		if p.Kind == kindRouter {
			fmt.Fprintf(&hist, "ssh admin@%s\n", p.V4)
		}
	}
	hist.WriteString("sudo apt update\nsudo systemctl restart ssh\ntail -n 50 /var/log/auth.log\nexit\n")
	return map[string]string{
		"/root/.bash_history": hist.String(),
		"/root/.ssh/config":   cfg.String(),
		"/root/notes.txt":     "- router: change the admin password (still the default)\n- web: rotate the deploy key after the release\n",
		"/etc/hostname":       f.host + "\n",
		"/etc/os-release":     "PRETTY_NAME=\"Ubuntu 24.04.1 LTS\"\nNAME=\"Ubuntu\"\nVERSION_ID=\"24.04\"\nID=ubuntu\n",
		"/etc/passwd": "root:x:0:0:root:/root:/bin/bash\ndaemon:x:1:1:daemon:/usr/sbin:/usr/sbin/nologin\nsshd:x:110:65534::/run/sshd:/usr/sbin/nologin\n" +
			"deploy:x:1000:1000:deploy:/home/deploy:/bin/bash\n",
		"/etc/shadow": "root:!:20015:0:99999:7:::\ndaemon:*:19977:0:99999:7:::\nsshd:!:19977::::::\ndeploy:!:20015:0:99999:7:::\n",
	}
}

var dirs = map[string]string{
	"/":            "bin  boot  dev  etc  home  lib  opt  proc  root  run  sbin  srv  sys  tmp  usr  var",
	"/root":        "notes.txt",
	"/root/.ssh":   "authorized_keys  config  id_ed25519  id_ed25519.pub",
	"/home":        "deploy",
	"/etc":         "hostname  hosts  os-release  passwd  shadow  ssh",
	"/tmp":         "",
	"/var":         "backups  cache  lib  log  tmp",
	"/home/deploy": "",
}

var baits = map[string]string{"/root/.bash_history": "history", "/root/.ssh/config": "ssh-config"}

func abs(p string) string {
	switch {
	case p == "~" || p == "":
		return "/root"
	case strings.HasPrefix(p, "~/"):
		p = "/root/" + p[2:]
	case !strings.HasPrefix(p, "/"):
		p = "/root/" + p
	}
	return path.Clean(p)
}

func notFound(word string) string {
	return "-bash: " + escape([]byte(word), 64) + ": command not found\n"
}

// answer is the table. It never echoes what was typed but through escape.
func (f *fakeShell) answer(cmd string) (string, bool) {
	for _, sep := range []string{";", "&&", "||", "|"} {
		if i := strings.Index(cmd, sep); i >= 0 {
			cmd = cmd[:i]
		}
	}
	args := strings.Fields(cmd)
	for len(args) > 0 && args[0] == "sudo" {
		args = args[1:]
	}
	if len(args) == 0 {
		return "", false
	}
	rest := strings.Join(args[1:], " ")
	up := f.now().Sub(f.start) + 41*24*time.Hour + 3*time.Hour
	uptime := fmt.Sprintf(" %s up %d days,  %d:%02d,  1 user,  load average: 0.08, 0.03, 0.01\n", f.now().UTC().Format("15:04:05"),
		int(up.Hours())/24, int(up.Hours())%24, int(up.Minutes())%60)
	switch args[0] {
	case "exit", "logout":
		return "logout\n", true
	case "id":
		return "uid=0(root) gid=0(root) groups=0(root)\n", false
	case "whoami":
		return "root\n", false
	case "hostname":
		return f.host + "\n", false
	case "pwd":
		return "/root\n", false
	case "cd", "clear", "export", "unset", "alias", "true":
		return "", false
	case "uname":
		if rest == "-a" {
			return "Linux " + f.host + " 6.8.0-49-generic #49-Ubuntu SMP PREEMPT_DYNAMIC Mon Nov  4 02:06:24 UTC 2024 x86_64 x86_64 x86_64 GNU/Linux\n", false
		}
		return "Linux\n", false
	case "uptime":
		return uptime, false
	case "w":
		return uptime + "USER     TTY      FROM             LOGIN@   IDLE   JCPU   PCPU WHAT\nroot     pts/0    " +
			fmt.Sprintf("%-16s", f.peerAddr(kindRouter)) + " " + f.now().UTC().Format("15:04") + "    0.00s  0.02s  0.00s w\n", false
	case "echo":
		return escape([]byte(rest), maxTyped) + "\n", false
	case "history":
		var b strings.Builder
		for i, h := range f.hist {
			fmt.Fprintf(&b, "%5d  %s\n", i+1, h)
		}
		return b.String(), false
	case "ps":
		return "    PID TTY          TIME CMD\n      1 ?        00:00:04 systemd\n    612 ?        00:00:00 sshd\n    988 ?        00:00:01 cron\n   4471 pts/0    00:00:00 bash\n   4502 pts/0    00:00:00 ps\n", false
	case "ip", "ifconfig":
		if args[0] == "ip" && rest != "a" && rest != "addr" && rest != "address" && rest != "addr show" {
			return "Usage: ip [ OPTIONS ] OBJECT { COMMAND | help }\n", false
		}
		return "1: lo: <LOOPBACK,UP,LOWER_UP> mtu 65536 qdisc noqueue state UNKNOWN\n    inet 127.0.0.1/8 scope host lo\n" +
			"2: eth0: <BROADCAST,MULTICAST,UP,LOWER_UP> mtu 1500 qdisc fq_codel state UP\n    link/ether " + fakeMAC(f.host) + " brd ff:ff:ff:ff:ff:ff\n" +
			"    inet " + f.addr.String() + "/29 scope global eth0\n", false
	case "ls", "ll", "dir":
		return f.ls(args[1:]), false
	case "cat", "less", "more", "head", "tail":
		return f.cat(args[0], args[1:]), false
	case "curl", "wget":
		host := "localhost"
		for _, a := range args[1:] {
			if !strings.HasPrefix(a, "-") {
				host = a
				if i := strings.Index(host, "://"); i >= 0 {
					host = host[i+3:]
				}
				host, _, _ = strings.Cut(host, "/")
				break
			}
		}
		return args[0] + ": (6) Could not resolve host: " + escape([]byte(host), 64) + "\n", false
	}
	return notFound(args[0]), false
}

func (f *fakeShell) ls(args []string) string {
	all, target := false, "/root"
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			all = all || strings.ContainsAny(a, "al")
			continue
		}
		target = abs(a)
	}
	list, ok := dirs[target]
	if !ok {
		if _, isFile := f.files()[target]; isFile {
			return target + "\n"
		}
		return "ls: cannot access '" + escape([]byte(target), 128) + "': No such file or directory\n"
	}
	if !all {
		if list == "" {
			return ""
		}
		return list + "\n"
	}
	if target == "/root" {
		return "total 32\ndrwx------  4 root root 4096 Nov 12 09:14 .\ndrwxr-xr-x 19 root root 4096 Oct  2 17:40 ..\n" +
			"-rw-------  1 root root 1873 Nov 29 22:51 .bash_history\n-rw-r--r--  1 root root 3106 Apr 22  2024 .bashrc\n" +
			"drwx------  2 root root 4096 Nov 12 09:14 .ssh\n-rw-r--r--  1 root root  112 Nov 18 14:02 notes.txt\n"
	}
	var b strings.Builder
	for _, n := range strings.Fields(list) {
		fmt.Fprintf(&b, "drwxr-xr-x  2 root root 4096 Nov 12 09:14 %s\n", n)
	}
	return b.String()
}

func (f *fakeShell) cat(cmd string, args []string) string {
	var b strings.Builder
	files := f.files()
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			continue
		}
		p := abs(a)
		body, ok := files[p]
		_, isDir := dirs[p]
		switch {
		case ok:
			if bait := baits[p]; bait != "" && f.onRead != nil {
				f.onRead(bait)
			}
			b.WriteString(body)
		case isDir:
			b.WriteString(cmd + ": " + escape([]byte(a), 128) + ": Is a directory\n")
		default:
			b.WriteString(cmd + ": " + escape([]byte(a), 128) + ": No such file or directory\n")
		}
	}
	return b.String()
}
