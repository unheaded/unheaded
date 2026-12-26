// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tap

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"

	"unheaded/pkg/zhencapture"
)

// What is blanked, for every source alike:
//
//	Text      a text that is no command line: assignments, headers, JSON and
//	          options whose name says secret, logins in URLs, tokens by shape
//	Args      a command line, word by word, by what is known of its program
//	Line      a command line as one text (sudo's COMMAND=, cron's CMD)
//
// A command line is kept where its program is known (specs, plain) or every word
// of it is an option, a path or a number. Of any other the program stays, with
// how many words came after it and a keyed hash of them. A shell's script is
// read as the commands it is made of (shell.go).

const blanked = "[REDACTED:argument]"

var hashKey atomic.Pointer[[]byte]

func init() {
	k := make([]byte, 32)
	_, _ = rand.Read(k)
	UseKey(k)
}

// UseKey sets the key of the hashes that stand for what was not understood. It
// stays with the sender: with a bare hash, whoever has the receiver could try
// every word of a dictionary against a password.
func UseKey(k []byte) { k = slices.Clone(k); hashKey.Store(&k) }

func hashOf(parts ...string) string {
	h := hmac.New(sha512.New384, *hashKey.Load())
	for _, p := range parts {
		_, _ = fmt.Fprintf(h, "%d:%s", len(p), p)
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// unread stands for words whose meaning is not known.
func unread(words ...string) string {
	return fmt.Sprintf("[%d arguments, not read: %s]", len(words), hashOf(words...))
}

// unreadText stands for a text of its own: a script, a document, a query.
func unreadText(what, s string) string {
	return fmt.Sprintf("[%s of %d bytes, not read: %s]", what, len(s), hashOf(s))
}

// secretWords make a name one of a secret, wherever in it they stand.
var secretWords = []string{"pass", "pwd", "secret", "token", "key", "cred", "cookie", "bearer", "authorization", "otp", "dsn", "connectionstring", "private", "jwt", "x-auth", "signature"}

// innocent are names with such a word in them that say something else.
var innocent = regexp.MustCompile(`(?i)^(?:no|without)[-_]|(?:keyboard|keyword|keymap|keyring|keyserver|passive|compass|bypass|passthrough|monkey|turkey|hotkey|compat)|(?:file|tokens|path|dir|fd|type|name|size|len|length|count|algo|alg|format|usage|id|ids)$`)

var patRE = regexp.MustCompile(`(?:^|[_-])pat$`) // a personal access token

// secretName reports whether a value under name is a secret.
func secretName(name string) bool {
	l := strings.ToLower(strings.Trim(name, `-"' `))
	if l == "" || innocent.MatchString(l) || name == "PWD" || name == "OLDPWD" {
		return false
	}
	if patRE.MatchString(l) {
		return true
	}
	return slices.ContainsFunc(secretWords, func(w string) bool { return strings.Contains(l, w) })
}

var (
	// nameRE is the name in name=value or name: value, quoted or not, as in an
	// assignment, an URL's query, a header, JSON or a list of options.
	nameRE = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_.-]*)\\?["']?\s*([=:])(\s*)`)
	// valueRE is what stands behind it.
	valueRE = regexp.MustCompile(`^(?:\\?"(?:[^"\\]|\\.)*"?|'[^']*'?|[^\s"',;&(){}\[\]<>|]+)`)
	lineRE  = regexp.MustCompile(`^[^"'\n\[]+`)
	// optRE is an option inside a text, up to the word after it.
	optRE = regexp.MustCompile(`(?:^|[\s"'(=;|&])--?([A-Za-z][A-Za-z0-9_-]*)["']?\s+`)
	// wordRE is that word.
	wordRE = regexp.MustCompile(`^(?:"[^"]*"?|'[^']*'?|[^\s"']+)`)
	// hereRE is where a program ran: no password, whatever a rule says of "pwd".
	hereRE = regexp.MustCompile(`\b(?:OLD)?PWD=/[^\s;]*`)
	// urlRE is a login in an URL.
	urlRE = regexp.MustCompile(`\b([A-Za-z][A-Za-z0-9+.-]*)://([^/\s@"'?#]+)@`)
	// farRE is a login before a host with no scheme: bob:word@host.
	farRE = regexp.MustCompile(`(^|[\s"'=])([a-z_][a-z0-9_-]*):([^\s@/:"']+)@`)
	// shapeRE are tokens known by how they begin, beside zhencapture's.
	shapeRE  = regexp.MustCompile(`\b(?:glpat-|gldt-|hf_|npm_|pypi-|dop_v1_|shpat_|AIza|ya29\.|hvs\.|SG\.|rk_live_|sk_live_|dckr_pat_|tskey-|xapp-)[A-Za-z0-9_.-]{8,}`)
	mixRE    = regexp.MustCompile(`(SHA256:)?[A-Za-z0-9+_-]{24,}`)
	goTestRE = regexp.MustCompile(`^Test[A-Z][A-Za-z_]*[0-9]{6,}$`) // where a Go test keeps its files
	upperRE  = regexp.MustCompile(`[A-Z]`)
	lowerRE  = regexp.MustCompile(`[a-z]`)
	digitRE  = regexp.MustCompile(`[0-9]`)
	loneRE   = regexp.MustCompile(`^[a-z_][a-z0-9_-]*$`)
	refRE    = regexp.MustCompile(`^\$(?:[A-Za-z_][A-Za-z0-9_]*|\{[A-Za-z_][A-Za-z0-9_]*\}|[0-9@*#?])$`)
)

// maxRead is the longest text that is read: some rules take time by its square.
const maxRead = 16 << 10

// harmless reports whether a value under a secret's name shows nothing: a
// variable, a tag of ours, nothing at all.
func harmless(v string) bool {
	v = strings.Trim(v, `"'\`)
	return v == "" || v == "true" || v == "false" || refRE.MatchString(v) || strings.HasPrefix(v, "[REDACTED") || strings.HasPrefix(v, "$(")
}

// submatches replaces every match of re by what f makes of its groups.
func submatches(re *regexp.Regexp, s string, f func(m []string) string) string {
	var b strings.Builder
	at := 0
	for _, x := range re.FindAllStringSubmatchIndex(s, -1) {
		m := make([]string, len(x)/2)
		for i := range m {
			if x[2*i] >= 0 {
				m[i] = s[x[2*i]:x[2*i+1]]
			}
		}
		b.WriteString(s[at:x[0]])
		b.WriteString(f(m))
		at = x[1]
	}
	b.WriteString(s[at:])
	return b.String()
}

// Text is s with the secrets taken out that a name before them or their shape
// gives away. A secret of neither kind stays: nothing in a sentence says that a
// word is a password.
func Text(s string) string {
	if len(s) > maxRead {
		return unreadText("text", s)
	}
	// A NUL inside a secret would hide it.
	s = strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "\uFFFD")
	s = submatches(urlRE, s, func(m []string) string {
		user, _, both := strings.Cut(m[2], ":")
		switch {
		case both && (user == "" || loneRE.MatchString(user)):
			return m[1] + "://" + user + ":" + blanked + "@"
		case both || strings.HasPrefix(m[1], "http") || !loneRE.MatchString(user):
			return m[1] + "://" + blanked + "@"
		}
		return m[0]
	})
	s = farRE.ReplaceAllString(s, "${1}${2}:"+blanked+"@")
	s = pairs(s)
	s = options(s)
	s = shapeRE.ReplaceAllString(s, blanked)
	s = mixRE.ReplaceAllStringFunc(s, func(w string) string {
		if goTestRE.MatchString(w) || strings.HasPrefix(w, "SHA256:") { // the fingerprint of the key somebody came in with
			return w
		}
		if upperRE.MatchString(w) && lowerRE.MatchString(w) && digitRE.MatchString(w) {
			return blanked
		}
		return w
	})
	var b strings.Builder
	at := 0
	for _, x := range hereRE.FindAllStringIndex(s, -1) {
		part, _ := zhencapture.Redact(s[at:x[0]])
		b.WriteString(part + s[x[0]:x[1]])
		at = x[1]
	}
	part, _ := zhencapture.Redact(s[at:])
	b.WriteString(part)
	return b.String()
}

// pairs blanks the value behind each name in a text that says secret.
func pairs(s string) string {
	var b strings.Builder
	for {
		x := nameRE.FindStringSubmatchIndex(s)
		if x == nil {
			b.WriteString(s)
			return b.String()
		}
		if !secretName(s[x[2]:x[3]]) {
			// The value may be such a pair itself: -o username=a,password=b.
			b.WriteString(s[:x[5]])
			s = s[x[5]:]
			continue
		}
		b.WriteString(s[:x[1]])
		header := s[x[4]:x[5]] == ":" && x[7] > x[6]
		s = s[x[1]:]
		v := valueRE.FindString(s)
		if header && !strings.HasPrefix(v, `"`) && !strings.HasPrefix(v, "'") && !strings.HasPrefix(v, `\`) {
			v = lineRE.FindString(s) // a header's value has blanks in it
		}
		if v == "" || harmless(v) {
			b.WriteString(v)
		} else {
			b.WriteString(blanked)
		}
		s = s[len(v):]
	}
}

// options blanks the word after each option of a text whose name says secret.
func options(s string) string {
	var b strings.Builder
	for {
		x := optRE.FindStringSubmatchIndex(s)
		if x == nil {
			b.WriteString(s)
			return b.String()
		}
		if !secretName(s[x[2]:x[3]]) {
			b.WriteString(s[:x[3]])
			s = s[x[3]:]
			continue
		}
		b.WriteString(s[:x[1]])
		s = s[x[1]:]
		w := wordRE.FindString(s)
		if harmless(w) || w == "" {
			b.WriteString(w)
		} else {
			b.WriteString(blanked)
		}
		s = s[len(w):]
	}
}

// spec is what is known of a program's options.
type spec struct {
	secret string   // letters of options whose value is one
	value  string   // letters of the others that take a value: -xVALUE, -x VALUE
	joined string   // letters whose secret can only stand right behind them; alone they ask
	long   []string // long options whose value is a secret though their name does not say so
	last   bool     // the last word is one (htpasswd)
	after  int      // every word that is no option, from this one on (1 is the first)
	names  bool     // a word that names a secret is followed by it: nmcli ... password X
	text   string   // letters of options whose value is a text of its own: a query, a program
	header string   // letters of options whose value is an HTTP header
	pairs  bool     // every NAME=VALUE is one, whatever its name
	login  string   // letters of options whose value is user:password, user%password or user,password
}

var curl = spec{secret: "bE", login: "uU", value: "ACcDeFhIiKmoPQrTtwXxYyz", text: "dG", header: "H",
	long: []string{"--user", "--proxy-user", "--data", "--data-raw", "--data-binary", "--data-urlencode", "--form", "--form-string", "--json", "--oauth2-bearer", "--cert"}}

var (
	mysql = spec{joined: "p", value: "uhPDS", text: "e"}
	ldap  = spec{secret: "wy", value: "DHhpbsQUXY"}
	pg    = spec{value: "hpUdFRvoLfnjPT", text: "c"}
	mongo = spec{secret: "p", value: "uh", text: ""}
	zip   = spec{secret: "P", value: "bnxitd"}
	mqtt  = spec{secret: "P", value: "uhptmiq"}
	snmp  = spec{secret: "cAX", value: "vulaxnO"}
	crypt = spec{secret: "p", value: "ugGdsceful"}
)

// specs are the programs that take a secret in a way its name does not show.
var specs = map[string]spec{
	"curl": curl, "wget": {long: []string{"--header", "--post-data", "--body-data"}, value: "OoPUt"},
	"mysql": mysql, "mysqldump": mysql, "mysqladmin": mysql, "mariadb": mysql, "mariadb-dump": mysql, "mycli": mysql,
	"psql": pg, "pg_dump": pg, "pg_restore": pg, "pg_dumpall": pg, "createdb": pg, "pg_isready": pg,
	"mongo": mongo, "mongosh": mongo, "mongodump": mongo, "mongorestore": mongo,
	"redis-cli": {secret: "a", value: "hpn", long: []string{"-u"}, names: true}, "wg": {names: true},
	"ldapsearch": ldap, "ldapmodify": ldap, "ldapadd": ldap, "ldapdelete": ldap, "ldapwhoami": ldap,
	"ldappasswd": {secret: "wsa", value: "DHhp"},
	"ssh-keygen": {secret: "NP", value: "bCftDEFIiJjKlmMnOQRrsTVwYyZz"},
	"sshpass":    {secret: "p", value: "fdP"}, "smbclient": {after: 2, login: "U", value: "LMIpWcD", secret: "A"},
	"htpasswd": {last: true}, "openssl": {long: []string{"-pass", "-passin", "-passout", "-k", "-K", "-iv", "-hmac"}},
	"zip": zip, "unzip": zip, "zipcloak": zip, "7z": {joined: "p"}, "7za": {joined: "p"}, "7zz": {joined: "p"}, "rar": {joined: "p"}, "unrar": {joined: "p"},
	"wpa_passphrase": {after: 2}, "wpa_cli": {after: 1}, "usermod": crypt, "useradd": crypt, "groupadd": crypt, "groupmod": crypt,
	"mosquitto_pub": mqtt, "mosquitto_sub": mqtt, "ipmitool": {secret: "P", value: "HUILpC"},
	"snmpwalk": snmp, "snmpget": snmp, "snmpset": snmp, "snmpbulkwalk": snmp,
	"vault": {after: 2, pairs: true}, "aws": {names: true}, "nmcli": {names: true}, "gcloud": {names: true}, "az": {names: true, secret: "p", value: "ugnol"},
	"npm": {names: true}, "yarn": {names: true}, "pip": {names: true}, "gh": {names: true, text: ""}, "consul": {names: true, after: 3}, "etcdctl": {after: 2},
	"lftp": {login: "u", text: "ce", value: "p"}, "ncftpput": {secret: "p", value: "uP"}, "ncftpget": {secret: "p", value: "uP"},
	"twine": {secret: "p", value: "ur"}, "helm": {names: true, value: "nf"}, "sqlcmd": {secret: "P", value: "SUdi", text: "Qq"}, "sqlplus": {after: 1},
	"xfreerdp": {after: 1}, "rclone": {names: true}, "s3cmd": {names: true}, "cryptsetup": {value: "chsd"},
	"skopeo": {long: []string{"--creds", "--src-creds", "--dest-creds"}}, "ctr": {login: "u", value: "na"},
	"oc": {secret: "p", value: "un", names: true}, "expect": {text: "c"}, "chpasswd": {after: 1}, "passwd": {}, "secret-tool": {after: 1}, "pass": {after: 2},
	"python": {text: "c"}, "python3": {text: "c", value: "mWX"}, "perl": {text: "eE"}, "ruby": {text: "e"}, "node": {text: "ep", long: []string{"--eval"}}, "php": {text: "r"}, "lua": {text: "e"},
	"kubectl": {names: true, value: "nflocp"}, "mount": {value: "tLU"}, "git": {}, "docker-login": {secret: "p", value: "u"},
}

// scripts are programs that run a file: what comes after it is another
// program's.
var scripts = map[string]bool{"python": true, "python3": true, "perl": true, "ruby": true, "node": true, "php": true, "lua": true}

// plain are programs whose words are no secrets unless their names or shapes say
// so: what a day on a host like west is made of.
var plain = func() map[string]bool {
	m := map[string]bool{}
	for p := range strings.FieldsSeq(`
		: . [ [[ aa-status alias ar arch asm awk base32 base64 basename bg bfs break buildid bunzip2 bzip2 cal case cat cc cc1 cd cgo chage check chgrp chmod chown chronyc cksum clear cmp col
		collect2 column comm command compile continue covdata cover cp cpio cut date dd declare df diff dig dir dircolors dirname dmesg do docker docker-buildx docker-compose docker-init docker-proxy
		dpkg dpkg-deb dpkg-query du egrep exec exit expand expr factor false fc-list fgrep file find findmnt fmt fold for free function fuser g++ gawk gcc getconf getent git gitleaks go gofmt
		golangci-lint gosec govulncheck grep groff groups grotty gunzip gzip hash head hostid hostname hostnamectl id ifconfig import install ip ip6tables iptables join journalctl jq kill killall
		ld less let link ln local locale locale-check localectl locate loginctl logname look ls lsattr lsblk lscpu lsmod lsof lspci lsusb lxc make man mapfile md5sum mkdir mkfifo mknod mktemp
		modinfo modprobe more mv netstat networkctl nft nl nm nproc numfmt objdump od pack paste patch pathchk pgrep ping pkill podman popd pr preconv printenv ps pstree ptx pushd pwd read
		readarray readelf readlink readonly realpath resolvectl return rev rg rm rmdir route rsync ruff run-parts runc sadc scp sed select seq set setfacl getfacl sftp sha1sum sha224sum sha256sum
		sha384sum sha512sum shellcheck shift shopt shred shuf size sleep sort source split ss ssh-keyscan sshd stat strings strip stty sum sync sysctl systemctl systemd-analyze
		systemd-detect-virt systemd-executor systemd-run systemd-stdio-bridge systemd-sysctl systemd-timedated systemd-tmpfiles systemd-sysusers tac tail tar tbl tcpdump tee telnet test timedatectl top touch tr trace
		traceroute trap troff true truncate tsort tty type typeset udevadm ugrep ulimit umask umount unalias uname unexpand uniq unlink unset unshare unxz updatedb uptime users vdir vet vmstat vtysh wait
		wc whereis which who whoami w xz yes zcat zfs zgrep zpool zstd apt apt-get apt-cache apt-mark snap cargo rustc rustfmt rustup x86_64-linux-gnu-as containerd-shim-runc-v2 unix_chkpwd pg_dumpall
		snapd-env-generator systemd-environment-d-generator systemd-user-runtime-dir libnetwork-setkey newuidmap newgidmap augenrules auditctl ausearch aureport visudo crontab at in
	`) {
		m[p] = true
	}
	return m
}()

var extra atomic.Pointer[map[string]bool]

// UseKnown adds programs to those whose words are kept.
func UseKnown(names []string) {
	m := map[string]bool{}
	for _, n := range names {
		m[n] = true
	}
	extra.Store(&m)
}

func isPlain(prog string) bool {
	if m := extra.Load(); m != nil && (*m)[prog] {
		return true
	}
	return plain[prog] || strings.HasSuffix(prog, ".test")
}

// wrap is a program that runs another: which of its options take a value, and
// how many words stand before the other's name.
type wrap struct {
	value string
	words int
}

var wraps = map[string]wrap{
	"sudo": {"ughpCrtTUDR", 0}, "doas": {"uC", 0}, "env": {"uCS", 0}, "nohup": {}, "nice": {"n", 0}, "ionice": {"cnpPu", 0}, "setsid": {}, "stdbuf": {"ioe", 0}, "time": {"fo", 0},
	"timeout": {"sk", 1}, "chroot": {"", 1}, "gosu": {"", 1}, "xargs": {"adEILnPs", 0}, "setpriv": {}, "exec": {"a", 0}, "command": {}, "builtin": {}, "strace": {"eopsuEP", 0}, "catchsegv": {},
	"systemd-run": {"pEuMHt", 0}, "systemd-inhibit": {}, "flock": {"wE", 1}, "unshare": {"SGRw", 0}, "nsenter": {"tSG", 0}, "busybox": {}, "chrt": {"TPD", 1}, "taskset": {"", 1}, "caffeinate": {},
}

// carriers run a command somewhere among their words.
var carriers = map[string]bool{"docker": true, "podman": true, "kubectl": true, "lxc": true, "incus": true, "find": true, "ip": true, "parallel": true, "docker-compose": true, "nerdctl": true, "oc": true, "machinectl": true, "runuser": true, "su": true}

var shells = map[string]bool{"sh": true, "bash": true, "dash": true, "zsh": true, "ksh": true, "ash": true, "fish": true, "-bash": true, "-sh": true}

var assignRE = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)(\+?=)`)

// Args is a command line as a program was given it, blanked. Where its words are
// not understood, fewer come back.
func Args(args []string) []string { return newBudget(args...).commandLine(args, false, false) }

// Line is Args of a command line that is one text, its words with a space
// between them and no quotes: what sudo and cron write.
func Line(s string) string {
	if len(s) > 4*maxRead {
		prog, rest, _ := strings.Cut(strings.TrimLeft(s, " "), " ")
		return Text(prog) + " " + unreadText("command line", rest)
	}
	return strings.Join(newBudget(s).commandLine(headers(spaced(s)), true, false), " ")
}

// budget bounds the work on one command line. A script inside a script is read
// again at each level, and somebody may nest them for that reason.
type budget struct{ left int }

func newBudget(parts ...string) *budget {
	n := 0
	for _, p := range parts {
		n += len(p)
	}
	return &budget{1<<13 + 8*n}
}

// spaced splits at blanks and leaves the ends of lines in the words: a script
// needs them.
func spaced(s string) []string {
	return strings.FieldsFunc(s, func(c rune) bool { return c == ' ' || c == '\t' })
}

var headerNameRE = regexp.MustCompile(`(?:^|=)[A-Za-z][A-Za-z0-9-]*:$`)

// headers puts a header and its value, which may be several words, together
// again: up to an option or an address.
func headers(w []string) []string {
	var out []string
	for i := 0; i < len(w); i++ {
		if !headerNameRE.MatchString(w[i]) {
			out = append(out, w[i])
			continue
		}
		from := i
		for i+1 < len(w) && !strings.HasPrefix(w[i+1], "-") && !strings.Contains(w[i+1], "://") {
			i++
		}
		out = append(out, strings.Join(w[from:i+1], " "))
	}
	return out
}

// commandLine blanks a command. joined says that spaces inside its words are lost;
// piped that what it prints goes into another command.
func (b *budget) commandLine(args []string, joined, piped bool) []string {
	out := make([]string, 0, len(args))
	i := 0
	for i < len(args) {
		if m := assignRE.FindStringSubmatch(args[i]); m != nil {
			out = append(out, assigned(args[i], m[0]))
			i++
			continue
		}
		prog := path.Base(args[i])
		w, ok := wraps[prog]
		if !ok {
			break
		}
		out = append(out, Text(args[i]))
		i++
		if prog == "env" || prog == "sudo" || prog == "command" {
			if i == len(args) {
				return out
			}
		}
		for i < len(args) && strings.HasPrefix(args[i], "-") && args[i] != "-" {
			a := args[i]
			i++
			if a == "--" {
				out = append(out, a)
				break
			}
			if secretOption(a) && i < len(args) {
				out = append(out, a, blanked)
				i++
				continue
			}
			out = append(out, pair(a))
			if len(a) == 2 && strings.Contains(w.value, a[1:]) && i < len(args) {
				out = append(out, pair(args[i]))
				i++
			}
		}
		for n := 0; n < w.words && i < len(args); n++ {
			out = append(out, Text(args[i]))
			i++
		}
	}
	if i == len(args) {
		return out
	}
	prog := path.Base(args[i])
	out = append(out, Text(args[i]))
	return append(out, b.words(prog, args[i+1:], joined, piped)...)
}

var refsRE = regexp.MustCompile(`\$(?:[A-Za-z_][A-Za-z0-9_]*|\{[A-Za-z_][A-Za-z0-9_]*\}|[0-9@*#?])`)

// assigned is NAME=VALUE before a command, name its part up to the value. Any
// name may be a password's (P=, PW=), so a value stays only where it is no word.
func assigned(a, name string) string {
	val := a[len(name):]
	if harmless(val) {
		return a
	}
	if secretName(strings.TrimRight(name, "+=")) {
		return name + blanked
	}
	if v := refsRE.ReplaceAllString(val, "0"); fine(v) || strings.HasPrefix(val, "-") && Text(a) == a {
		return a
	}
	return name + unread(val)
}

func secretOption(a string) bool {
	return strings.HasPrefix(a, "-") && !strings.ContainsAny(a, "= \n:") && len(a) > 2 && secretName(a)
}

// pair is a word with its value blanked if it is NAME=VALUE or --name=VALUE and
// the name says secret; any other word is Text.
func pair(a string) string {
	name, val, ok := strings.Cut(a, "=")
	if ok && !strings.ContainsAny(name, " \n:/?&,{") && secretName(name) && !harmless(val) {
		return name + "=" + blanked
	}
	return Text(a)
}

// words blanks what stands behind the name of a program.
func (b *budget) words(prog string, args []string, joined, piped bool) []string {
	if len(args) == 0 {
		return nil
	}
	switch {
	case shells[prog]:
		return b.shell(args, joined)
	case prog == "ssh":
		return b.remote(args)
	case prog == "eval" || prog == "watch":
		return []string{b.script(strings.Join(args, " "))}
	case prog == "echo" || prog == "printf":
		if piped {
			return []string{unread(args...)}
		}
		return kept(args)
	}
	if carriers[prog] {
		if k := carried(prog, args); k >= 0 {
			if prog == "su" || prog == "runuser" {
				if joined {
					return append(kept(args[:k]), b.script(strings.Join(args[k:], " ")))
				}
				return append(append(kept(args[:k]), b.script(args[k])), kept(args[k+1:])...)
			}
			return append(kept(args[:k]), b.commandLine(args[k:], joined, false)...)
		}
	}
	if (prog == "docker" || prog == "podman" || prog == "nerdctl") && slices.Contains(args, "login") {
		return known(specs["docker-login"], prog, args, joined)
	}
	if prog == "jq" {
		args = slices.Clone(args)
		for i := range args {
			if (args[i] == "--arg" || args[i] == "--argjson") && i+2 < len(args) {
				args[i+2] = unread(args[i+2])
			}
		}
	}
	if prog == "kubectl" && slices.Contains(args, "secret") {
		args = slices.Clone(args)
		for i, a := range args {
			if name, val, ok := strings.Cut(a, "="); ok && name == "--from-literal" {
				key, _, _ := strings.Cut(val, "=")
				args[i] = name + "=" + key + "=" + blanked
			}
		}
	}
	if sp, ok := specs[prog]; ok {
		return known(sp, prog, args, joined)
	}
	if isPlain(prog) || prog == "su" || prog == "runuser" || carriers[prog] {
		return kept(args)
	}
	return unknown(args)
}

// carried is where among a carrier's words another command begins; -1 for
// nowhere it can be seen.
func carried(prog string, args []string) int {
	if prog == "su" || prog == "runuser" {
		for i, a := range args[:len(args)-1] {
			if a == "-c" || a == "--command" || strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.HasSuffix(a, "c") {
				return i + 1
			}
		}
	}
	for i, a := range args {
		b := path.Base(a)
		_, sp := specs[b]
		_, wr := wraps[b]
		if i > 0 && (shells[b] || sp || wr) && !strings.HasPrefix(args[i-1], "--name") && b != "pass" && b != "git" {
			return i
		}
	}
	return -1
}

// kept is every word, with what its name or shape gives away blanked.
func kept(args []string) []string {
	out := make([]string, 0, len(args))
	next := false
	for _, a := range args {
		switch {
		case next:
			if harmless(a) || isPath(a) && !strings.HasSuffix(a, "=") {
				out = append(out, Text(a))
			} else {
				out = append(out, blanked)
			}
			next = false
		default:
			out = append(out, pair(a))
			next = secretOption(a)
		}
	}
	return out
}

var (
	pathRE   = regexp.MustCompile(`^(?:~|\.{1,2}|[A-Za-z0-9_@.+-]+)?(?:/[A-Za-z0-9_@.+:=-]*)+$`)
	fileRE   = regexp.MustCompile(`^[a-z][A-Za-z0-9_-]*(?:\.[a-z][a-z0-9]{0,8})+$`)
	optionRE = regexp.MustCompile(`^(?:-[A-Za-z0-9]{1,2}|--[A-Za-z][A-Za-z0-9-]*|--?)$`)
	countRE  = regexp.MustCompile(`^[0-9][0-9.,:]*(?:[smhdkKMGT]|ms|[KMG]i?B)?$`)
	hostRE   = regexp.MustCompile(`^(?:localhost|[0-9a-f:.\[\]]+)(?::[0-9]{1,5})?(?:/[0-9]{1,3})?$`)
)

// isPath reports whether a is the name of a file with its directory.
func isPath(a string) bool {
	return len(a) < 4096 && pathRE.MatchString(a) && Text(a) == a
}

// known goes through the words of a program whose options are known.
func known(sp spec, prog string, args []string, joined bool) []string {
	out := make([]string, 0, len(args))
	const (
		nothing = iota
		aSecret
		aLogin
		aText
		aHeader
		aValue
		aNamed // by the name of its option: a file is none
	)
	value := func(kind int, v string) string {
		switch kind {
		case aSecret:
			if harmless(v) {
				return v
			}
			return blanked
		case aLogin:
			if k := strings.IndexAny(v, ":%,"); k >= 0 {
				return v[:k+1] + blanked
			}
			return Text(v)
		case aText:
			return query(v)
		case aHeader:
			return header(v)
		case aNamed:
			if harmless(v) || isPath(v) {
				return v
			}
			return blanked
		}
		return pair(v)
	}
	want := nothing
	seen := 0 // words that are no options
	for i, a := range args {
		if want != nothing {
			if joined && want == aText { // where it ends is not known
				return append(out, unreadText("text", strings.Join(args[i:], " ")))
			}
			out = append(out, value(want, a))
			want = nothing
			continue
		}
		name, val, both := strings.Cut(a, "=")
		if strings.HasPrefix(a, "-") && slices.Contains(sp.long, name) {
			kind := aSecret
			switch name {
			case "--user", "--proxy-user", "--creds", "--src-creds", "--dest-creds":
				kind = aLogin
			case "--data", "--data-raw", "--data-binary", "--data-urlencode", "--form", "--form-string", "--json", "--post-data", "--body-data", "--eval":
				kind = aText
			case "--header":
				kind = aHeader
			}
			if both {
				out = append(out, name+"="+value(kind, val))
			} else {
				out, want = append(out, a), kind
			}
			continue
		}
		if name == "--header" {
			if both {
				out = append(out, name+"="+header(val))
			} else {
				out, want = append(out, a), aHeader
			}
			continue
		}
		if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && len(a) > 1 {
			// Letters in one word: -su user:x is -s and -u.
			done := false
			for k := 1; k < len(a) && !done; k++ {
				c, rest := a[k:k+1], a[k+1:]
				kind := nothing
				switch {
				case strings.Contains(sp.joined, c):
					if rest != "" && k == 1 {
						out, done = append(out, a[:k+1]+blanked), true
					}
					continue
				case strings.Contains(sp.secret, c):
					kind = aSecret
				case strings.Contains(sp.login, c):
					kind = aLogin
				case strings.Contains(sp.text, c):
					kind = aText
				case strings.Contains(sp.header, c):
					kind = aHeader
				case strings.Contains(sp.value, c):
					kind = aValue
				default:
					continue
				}
				done = true
				if rest != "" {
					out = append(out, a[:k+1]+value(kind, strings.TrimPrefix(rest, "=")))
				} else {
					out, want = append(out, a), kind
				}
			}
			if done {
				continue
			}
		}
		if secretOption(a) {
			out, want = append(out, a), aNamed
			continue
		}
		if !strings.HasPrefix(a, "-") {
			seen++
			if scripts[prog] {
				// Its own words from here on.
				return append(append(out, Text(a)), unknown(args[i+1:])...)
			}
			if sp.after > 0 && seen >= sp.after || sp.last && i == len(args)-1 && seen > 1 {
				if both && sp.pairs {
					out = append(out, name+"="+blanked)
				} else {
					out = append(out, blanked)
				}
				continue
			}
			if sp.names && !both && (secretName(a) || strings.EqualFold(a, "auth")) && i+1 < len(args) {
				out, want = append(out, a), aSecret
				continue
			}
		}
		out = append(out, pair(a))
	}
	return out
}

// safeHeaders are those whose value is kept.
var safeHeaders = map[string]bool{"accept": true, "content-type": true, "content-length": true, "user-agent": true, "host": true, "accept-encoding": true, "accept-language": true, "range": true, "origin": true, "referer": true, "connection": true, "if-none-match": true, "x-github-api-version": true, "metadata-flavor": true}

func header(h string) string {
	name, val, ok := strings.Cut(h, ":")
	if !ok || !safeHeaders[strings.ToLower(strings.TrimSpace(name))] {
		return name + ": " + blanked
	}
	return name + ":" + Text(val)
}

var queryRE = regexp.MustCompile(`(?i)pass|secret|token|identified|encrypted|key|cred`)

// query is a text in a language of its own (SQL, a program, a body). A short one
// that has no word about secrets and no change under Text stays.
func query(s string) string {
	if len(s) <= 200 && !queryRE.MatchString(s) && !strings.ContainsAny(s, "=:'\"") && Text(s) == s {
		return s
	}
	return unreadText("text", s)
}

// fine reports whether a is an option, a path, a number, an address or a file:
// no word somebody made up.
func fine(a string) bool {
	return a == "" || a == "true" || a == "false" || optionRE.MatchString(a) || countRE.MatchString(a) || hostRE.MatchString(a) || fileRE.MatchString(a) || isPath(a)
}

// unknown is the words of a program nobody told us about: they stay if each is
// an option, a path, a number or an address, and go as a whole if one is not.
func unknown(args []string) []string {
	if len(args) == 0 {
		return nil
	}
	next := false
	for _, a := range args {
		name, val, both := strings.Cut(a, "=")
		ok := fine(a) || both && optionRE.MatchString(name) && fine(val)
		if next && !isPath(a) || !ok || both && secretName(name) && !isPath(val) || secretOption(a) && len(a) > 3 && !strings.HasPrefix(a, "--") {
			return []string{unread(args...)}
		}
		next = secretOption(a)
	}
	return args
}

// shell is what stands behind the name of a shell.
func (b *budget) shell(args []string, joined bool) []string {
	for i, a := range args {
		if !strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "+") {
			// A script in a file, and its own words.
			return append(append(kept(args[:i]), Text(a)), unknown(args[i+1:])...)
		}
		if !strings.HasPrefix(a, "--") && strings.HasPrefix(a, "-") && strings.Contains(a, "c") {
			out := kept(args[:i+1])
			rest := args[i+1:]
			if len(rest) > 0 && rest[0] == "-o" && len(rest) > 2 {
				out, rest = append(out, rest[:2]...), rest[2:]
			}
			if len(rest) == 0 {
				return out
			}
			if joined {
				return append(out, b.script(strings.Join(rest, " ")))
			}
			return append(append(out, b.script(rest[0])), unknown(rest[1:])...)
		}
		if a == "-o" && i+1 < len(args) {
			return append(append([]string{}, args[:i+2]...), b.shell(args[i+2:], joined)...)
		}
	}
	return kept(args)
}

// remote is what stands behind ssh: its options, the host, and a command the far
// shell reads.
func (b *budget) remote(args []string) []string {
	const takes = "BbcDEeFIiJLlmOoPpQRSWw"
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") {
			out := kept(args[:i+1])
			if i+1 < len(args) {
				out = append(out, b.script(strings.Join(args[i+1:], " ")))
			}
			return out
		}
		if len(a) == 2 && strings.Contains(takes, a[1:]) {
			i++
		}
	}
	return kept(args)
}

// cut keeps the first most bytes of s, whole runes, and says how long it was.
// Only of what is blanked already: half a secret is not found.
func cut(s string, most int) string {
	if len(s) <= most {
		return s
	}
	return strings.ToValidUTF8(s[:most], "") + fmt.Sprintf("[cut: %d bytes]", len(s))
}

// underSecret reports whether v has a text or a number under a key that names a
// secret and was not blanked.
func underSecret(v any) bool {
	switch x := v.(type) {
	case []any:
		return slices.ContainsFunc(x, underSecret)
	case map[string]any:
		for k, sub := range x {
			if (secretName(k) || zhencapture.NamesSecret(k)) && holds(sub) || underSecret(sub) {
				return true
			}
		}
	}
	return false
}

func holds(v any) bool {
	switch x := v.(type) {
	case string:
		return x != "" && !strings.HasPrefix(x, "[REDACTED:")
	case float64:
		return true
	case []any:
		return slices.ContainsFunc(x, holds)
	case map[string]any:
		for _, sub := range x {
			if holds(sub) {
				return true
			}
		}
	}
	return false
}
