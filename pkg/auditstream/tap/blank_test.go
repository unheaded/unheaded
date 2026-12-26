// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tap

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// secret is what no source may let out, whatever stands around it.
const secret = "Zq7hunterZq7"

// cu is a command the leak scanner of this repository knows too.
const cu = "curl" + " -u"

// reviewed are the command lines the review of 2026-12-26 tried.
func reviewed(s string) [][]string {
	return [][]string{
		{"mysql", "-u", "root", "-p" + s},
		{"curl", "-u", "bob:" + s, "https://x"},
		{"curl", "-su", "bob:" + s, "https://x"},
		{"curl", "--user=bob:" + s, "https://x"},
		{"curl", "-H", "X-Auth-Token: " + s, "https://x"},
		{"curl", "-H", "X-Vault-Token: " + s, "https://x"},
		{"curl", "-H", "Authorization: " + s, "https://x"},
		{"curl", "-H", "PRIVATE-TOKEN: " + s, "https://x"},
		{"curl", "https://" + s + "@github.com/a/b"},
		{"git", "clone", "https:" + "//bob:" + s + "@github.com/a/b"},
		{"sshpass", "-p", s, "ssh", "x"},
		{"bash", "-c", "sshpass -p " + s + " ssh x"},
		{"bash", "-c", "mysql -uroot -p" + s},
		{"bash", "-c", cu + " bob:" + s + " https://x"},
		{"bash", "-c", "PGPASSWORD=" + s + " psql"},
		{"bash", "-c", "echo " + s + " | sudo -S id"},
		{"bash", "-c", "echo root:" + s + " | chpasswd"},
		{"openssl", "enc", "-pass", "pass:" + s},
		{"docker", "login", "-u", "x", "-p", s},
		{"htpasswd", "-b", "file", "bob", s},
		{"htpasswd", "-nb", "bob", s},
		{"zip", "-P", s, "a.zip", "b"},
		{"unzip", "-P", s, "a.zip"},
		{"7z", "a", "-p" + s, "x"},
		{"gpg", "--batch", "--passphrase", s, "-d", "x"},
		{"aws", "configure", "set", "aws_secret_access_key", s},
		{"npm", "config", "set", "//r/:_authToken=" + s},
		{"kubectl", "create", "secret", "generic", "x", "--from-literal=password=" + s},
		{"nmcli", "dev", "wifi", "connect", "home", "password", s},
		{"wpa_passphrase", "home", s},
		{"usermod", "-p", s, "bob"},
		{"mongosh", "-u", "x", "-p", s},
		{"smbclient", "-U", "bob%" + s, "//x/y"},
		{"mount", "-o", "username=bob,password=" + s, "//x/y"},
		{"mount", "-o", "username=bob,pass=" + s, "//x/y"},
		{"vault", "login", s},
		{"psql", "host=x password=" + s},
		{"curl", "-d", `{"password":"` + s + `"}`, "https://x"},
		{"ldapsearch", "-x", "-w", s},
		{"mosquitto_pub", "-u", "x", "-P", s},
		{"wget", "--password=" + s, "https://x"},
		{"ansible", "-e", "ansible_become_pass=" + s},
		{"env", "DB_PASS=" + s, "x"},
		{"tool", "--db-pass", s},
		{"tool", "--key", s},
		{"tool", "glpat-" + s + s},
		{"tool", "hf_" + s + s + s},
		{"tool", "--token", "-" + s},
	}
}

// tried are more of them: what the review did not have, written before the code
// was run on them.
func tried(s string) [][]string {
	sh := func(c string) []string { return []string{"bash", "-c", c} }
	return [][]string{
		sh(`export API_KEY="` + s + `"; run`),
		sh("A=1 B_SECRET='" + s + "' x"),
		sh(`x=$(curl -su bob:` + s + ` https://h) && echo "$x"`),
		sh("cat <<EOF > /etc/x.conf\nuser=bob\n" + s + "\nEOF\n"),
		sh("cat <<-'E' | tee x\n\t" + s + "\n\tE\nls"),
		sh("sudo -S id <<< " + s),
		sh("printf '%s' " + s + " | docker login --password-stdin -u x"),
		sh("if true; then mysql -p" + s + " db; fi"),
		sh("for h in a b; do sshpass -p" + s + " ssh $h id; done"),
		sh("(cd /x && PGPASSWORD=" + s + " psql -c 'select 1') 2>/dev/null"),
		sh("echo `" + cu + " a:" + s + " h`"),
		sh("docker exec db psql \"postgres://bob:" + s + "@db/x\""),
		sh("docker run -e POSTGRES_PASSWORD=" + s + " postgres"),
		sh("eval \"$(x --token " + s + ")\""),
		sh("ssh host 'mysql -p" + s + " -e \"select 1\"'"),
		sh("curl -H 'Authorization: Bearer " + s + "' h # " + "note"),
		sh("curl -H \"Authorization: Basic " + s + "\" h"),
		sh("python3 -c 'login(\"bob\", \"" + s + "\")'"),
		sh("python3 - <<'P'\nlogin('" + s + "')\nP"),
		sh("psql -c \"ALTER ROLE bob PASSWORD '" + s + "'\""),
		sh("mysql -e \"CREATE USER x IDENTIFIED BY '" + s + "'\""),
		sh("mytool login bob " + s),
		sh("X=" + s + "unterminated 'quote"),
		sh("timeout 5 sshpass -p " + s + " ssh x"),
		sh("echo hi; mytool " + s + " > /tmp/x"),
		{"sh", "-ec", "echo " + s + " | cryptsetup open x y"},
		{"sudo", "-u", "bob", "env", "TOKEN=" + s, "x"},
		{"sudo", "sh", "-c", "mysql -p" + s},
		{"xargs", "-n1", "curl", "-u", "a:" + s},
		{"timeout", "-k", "5", "10", "curl", "-ua:" + s, "h"},
		{"env", "-i", "A=b", "mysql", "-p" + s},
		{"systemd-run", "--user", "--setenv=API_TOKEN=" + s, "x"},
		{"docker", "exec", "-i", "c", "sh", "-c", "mysql -p" + s},
		{"docker", "run", "--env", "A_KEY=" + s, "img"},
		{"kubectl", "exec", "p", "--", "psql", "postgresql://a:" + s + "@h/d"},
		{"find", ".", "-exec", "curl", "-u", "a:" + s, "h", ";"},
		{"ssh", "-p", "22", "host", "redis-cli -a " + s + " ping"},
		{"su", "bob", "-c", "mysql -p" + s},
		{"redis-cli", "-u", "redis://:" + s + "@h"},
		{"curl", "--proxy-user", "a:" + s, "h"},
		{"curl", "-b", "session=" + s, "h"},
		{"curl", "-dtoken=" + s, "h"},
		{"curl", "--data-raw", "a=1&pw=" + s, "h"},
		{"curl", "https://h/x?access_token=" + s + "&a=1"},
		{"curl", "-H", "X-Custom: " + s, "h"},
		{"wget", "--header=Authorization: Bearer " + s, "h"},
		{"git", "-c", "http.extraHeader=Authorization: Basic " + s, "fetch"},
		{"git", "remote", "add", "o", "https://" + s + ":x-oauth-basic@github.com/a/b"},
		{"ansible-playbook", "-e", "db_password=" + s, "x.yml"},
		{"openssl", "rsa", "-passin", "pass:" + s},
		{"openssl", "enc", "-K", s},
		{"rclone", "config", "create", "r", "s3", "secret_access_key", s},
		{"lftp", "-u", "bob," + s, "h"},
		{"ipmitool", "-U", "a", "-P", s, "power"},
		{"snmpwalk", "-v2c", "-c", s, "h"},
		{"twine", "upload", "-u", "a", "-p", s, "x"},
		{"restic", "--password-command", "echo " + s, "backup"},
		{"mytool", "start", s},
		{"/opt/x/bin/agent", "--config", "/etc/x", "--license=" + s},
		{"./deploy.sh", "prod", s},
		{"bash", "deploy.sh", "prod", s},
		{"python3", "manage.py", "createuser", "bob", s},
		{"skopeo", "copy", "--src-creds=a:" + s, "x", "y"},
		{"podman", "login", "--username", "a", "--password=" + s, "r"},
		// What nothing in the line gives away: known to be missed.
		{"grep", "-r", s, "."},
		{"git", "commit", "-m", "the old one was " + s},
		{"echo", s},
		{"docker", "run", "img", "--unlock", s},
		{"touch", s},
	}
}

// heldOut were written after the rules were made to pass the two lists above, and
// run once: their first rate is the honest one (report of 2026-12-26).
func heldOut(s string) [][]string {
	sh := func(c string) []string { return []string{"bash", "-c", c} }
	return [][]string{
		sh("set -e\ncurl --user bob:" + s + " https://h | jq .\n"),
		sh("test -n \"$X\" || export GITHUB_PAT=" + s),
		sh("PASSPHRASE=" + s + " gpg --batch --passphrase-fd 0 x"),
		sh("while read l; do curl -H \"X-Api-Key: " + s + "\" $l; done < f"),
		sh("nohup ./agent --secret=" + s + " >/dev/null 2>&1 &"),
		sh("echo \"" + s + "\" > /etc/x/password"),
		sh("echo '" + s + "' | openssl passwd -stdin"),
		sh("tee /etc/x.env <<E\nA=" + s + "\nE"),
		sh("sed -i 's/password=.*/password=" + s + "/' /etc/x.conf"),
		sh("jq --arg p " + s + " '.password=$p' x.json"),
		sh("kubectl create secret generic a --from-literal=x=" + s),
		sh("scp x bob:" + s + "@h:/tmp"),
		sh("git push https://bob:" + s + "@h/r.git main"),
		sh("MYSQL_PWD=" + s + " mysqldump db | gzip > x"),
		sh("sudo -u postgres psql -c \"alter user a with password '" + s + "'\""),
		sh("docker compose run -e DB_PASSWORD=" + s + " app"),
		sh("function f { mysql -p" + s + "; }; f"),
		sh("[ \"$1\" = " + s + " ] && echo yes"),
		sh("ssh-keygen -N " + s + " -f /tmp/k"),
		sh("a=(x " + s + "); echo ${a[1]}"),
		{"ssh-keygen", "-p", "-P", s, "-N", s, "-f", "k"},
		{"ssh-keygen", "-q", "-t", "ed25519", "-N", s, "-f", "k"},
		{"node", "-e", "connect('" + s + "')"},
		{"java", "-Dpassword=" + s, "-jar", "x.jar"},
		{"rsync", "-a", "--password-file=/x", "rsync://a:" + s + "@h/m", "."},
		{"mosquitto_sub", "-t", "a", "-P" + s},
		{"mariadb", "--password=" + s, "db"},
		{"pg_dump", "--dbname=postgresql://a:" + s + "@h/d"},
		{"docker", "service", "create", "--env=X_TOKEN=" + s, "i"},
		{"http", "-a", "bob:" + s, "h"},
		{"nc", "-X", "connect", "h", "1", s},
		{"terraform", "apply", "-var", "db_password=" + s},
		{"ansible-vault", "encrypt_string", s},
		{"htpasswd", "-bB", "/etc/x", "bob", s},
		{"chpasswd", "-e", "bob:" + s},
		{"mkpasswd", "-m", "sha-512", s},
		{"fetchmail", "--auth", s},
		{"mail", "-S", "smtp-auth-password=" + s, "x@h"},
		{"swaks", "--auth-password", s, "--to", "x@h"},
		{"xfreerdp", "/u:bob", "/p:" + s, "/v:h"},
		{"iwconfig", "wlan0", "key", "s:" + s},
		{"iw", "dev", "w", "connect", "home", "key", "0:" + s},
		{"stripe", "--api-key", "sk_live_" + s + s},
		{"logger", "-t", "x", "password is " + s},
		{"logger", "the new one is " + s},
	}
}

// heldOutAgain is a list like the last, made after its misses were mended and run
// once.
func heldOutAgain(s string) [][]string {
	sh := func(c string) []string { return []string{"bash", "-c", c} }
	return [][]string{
		sh("curl -sS -XPOST -d 'user=bob' -d 'pin=" + s + "' https://h/login"),
		sh("export AWS_ACCESS_KEY_ID=AKIA AWS_SECRET_ACCESS_KEY=" + s + "; aws s3 ls"),
		sh("sudo htpasswd -cb /etc/nginx/.ht bob " + s),
		sh("read -r P <<< '" + s + "'; x"),
		sh("dd if=/dev/zero | openssl enc -aes-256-ctr -pass pass:" + s + " -nosalt"),
		sh("git config --global credential.helper '!f() { echo password=" + s + "; }; f'"),
		sh("docker run -d --name db -e MARIADB_ROOT_PASSWORD='" + s + "' mariadb:11"),
		sh("cat > ~/.pgpass <<X\nh:5432:*:bob:" + s + "\nX\nchmod 600 ~/.pgpass"),
		sh("smbclient //h/s " + s + " -U bob"),
		sh("grep -q " + s + " leaked.txt && echo found"),
		sh("gpg --passphrase=" + s + " -c x"),
		sh("VAULT_TOKEN=" + s + " vault kv get a/b"),
		sh("vault kv put secret/x value=" + s),
		sh("find . -name '*.env' | xargs grep " + s),
		sh("sshfs -o password_stdin bob@h:/ /mnt <<< " + s),
		sh("node -p \"'" + s + "'.length\""),
		sh("p=" + s + "; mysql -p$p"),
		sh("PW=" + s + " ./run"),
		sh("curl ftp://bob:" + s + "@h/x -O"),
		sh("wget --user=bob --password='" + s + "' https://h"),
		sh("nmap -sV h; hydra -l bob -p " + s + " ssh://h"),
		sh("sudo cryptsetup luksOpen /dev/sda1 x --key-file=- <<<\"" + s + "\""),
		{"sudo", "chpasswd", "--root", "/x", "bob:" + s},
		{"sudo", "/usr/bin/mysql", "--user=root", "--password=" + s, "-e", "show tables"},
		{"sudo", "tee", "/etc/x/" + s},
		{"adduser", "--gecos", s, "bob"},
		{"hydra", "-l", "bob", "-p", s, "h", "ssh"},
		{"x11vnc", "-passwd", s},
		{"vncpasswd", "-f", s},
		{"sudo", "wg", "set", "wg0", "peer", "abc", "preshared-key", s},
		{"date", "+" + s},
		{"test", s, "=", "x"},
		{"redis-cli", "CONFIG", "SET", "requirepass", s},
		{"redis-cli", "AUTH", s},
		{"rabbitmqctl", "add_user", "bob", s},
		{"mc", "alias", "set", "m", "http://h", "bob", s},
		{"influx", "-username", "a", "-password", s},
		{"az", "login", "--service-principal", "-u", "a", "-p", s},
		{"flyctl", "secrets", "set", "A=" + s},
		{"heroku", "config:set", "DB=" + s},
	}
}

func misses(cases [][]string, word string, blank func([]string) string) (out [][]string) {
	for _, c := range cases {
		if strings.Contains(blank(slices.Clone(c)), word) {
			out = append(out, c)
		}
	}
	return out
}

func byExec(a []string) string { return strings.Join(Args(a), "\x00") }

func bySudo(a []string) string {
	return Message(" bob : TTY=pts/0 ; PWD=/home/bob ; USER=root ; COMMAND=/usr/bin/" + strings.Join(a, " "))
}

func byAuditdsSudo(a []string) string {
	return readable(auditRecord{kind: "USER_CMD", body: fmt.Sprintf("pid=1 msg='cwd=\"/\" cmd=%X exe=\"/usr/bin/sudo\" res=success'", strings.Join(a, " "))})
}

// weak is a secret that looks like any word: nothing in its shape gives it away.
const weak = "swordfish"

// How many secrets get through, by road, for a secret that looks like one and for
// a plain word. What is missed is written down here: a change that misses more is
// red.
func TestBlank_Misses(t *testing.T) {
	for road, blank := range map[string]func([]string) string{"exec": byExec, "sudo in the journal": bySudo, "sudo in auditd": byAuditdsSudo} {
		for list, c := range map[string]struct {
			cases func(string) [][]string
			known int // of a plain word; of one that looks like a secret there is none
		}{"the review's": {reviewed, 0}, "our own": {tried, 0}, "held out": {heldOut, 0}, "held out again": {heldOutAgain, 1}, "the manuals'": {manuals, 0}} {
			for _, w := range []string{secret, weak} {
				known := c.known
				if w == secret {
					known = 0
				}
				m := misses(c.cases(w), w, blank)
				t.Logf("%s, %s, %s: %d of %d get through", road, list, w, len(m), len(c.cases(w)))
				if len(m) > known {
					for _, a := range m {
						t.Errorf("%s: %q becomes %q", road, a, blank(slices.Clone(a)))
					}
				}
			}
		}
	}
}

// What is shown.
func TestBlank_WhatStays(t *testing.T) {
	for _, c := range [][]string{
		{"ls", "-la", "/etc/passwd"}, {"go", "test", "-race", "-count=1", "-run", "TestX", "./pkg/token"}, {"git", "-C", "/x/y", "log", "--oneline", "-5", "HEAD"}, {"git", "status", "--short"},
		{"docker", "run", "--rm", "-p", "127.0.0.1:80:80", "/x/y"}, {"mkdir", "-p", "a/b"}, {"ssh", "govan@east"}, {"docker", "ps", "-a", "--format", "{{.Names}}"},
		{"ssh", "-p", "22", "east", "systemctl restart x.service"}, {"bash", "-c", "cd /x && go test ./... 2>&1 | tail -5"}, {"systemctl", "restart", "unheaded-kanban.service"},
		{"bash", "-c", "for f in a.go b.go; do ls \"$f\"; done; if [ -f x.md ]; then rm -- x.md; fi"}, {"sh", "-c", "x=$(git rev-parse HEAD); ls \"$x\" > /tmp/y"},
		{"tar", "-xf", "a.tar"}, {"curl", "-s", "-o", "/dev/null", "http://127.0.0.1:9090/"}, {"mytool", "--config", "/etc/x.json", "--count=3", "--verbose", "/a/b"},
		{"openssl", "x509", "-in", "/etc/x.pem", "-noout"}, {"env", "GOFLAGS=/x", "make", "-j4"}, {"sudo", "-u", "postgres", "id"}, {"apt", "install", "-y", "/x/y.deb"},
		{"env", "TOKEN=$TOKEN", "make"}, {"bash", "-c", "export TOKEN=\"$T\""}, {"id", ""}, {"grep", "-rnE", "-f", "/x/y", "--include=*.go", "src/a", "b.go"}, {"sleep", "0.5"},
		{"bash", "-c", "case $1 in /a) ls ;; esac; ls"}, {"timeout", "-k", "5", "10", "ls", "/x"}, {"nft", "list", "ruleset"}, {"git", "-c", "core.fsmonitor=false", "diff"},
	} {
		if got := Args(slices.Clone(c)); !slices.Equal(got, c) {
			t.Errorf("%q is written as %q", c, got)
		}
	}
	for _, m := range []string{
		"govan :  PWD=/home/govan/tmp ; USER=root ; COMMAND=/usr/sbin/auditctl -s",
		"pam_unix(sudo:session): session opened for user root(uid=0) by govan(uid=1000)",
		"pam_unix(sshd:auth): authentication failure; logname= uid=0 euid=0 tty=ssh ruser= rhost=192.0.2.7  user=root",
		"Accepted publickey for govan from 192.0.2.7 port 40000 ssh2: ED25519 SHA256:Zm9vYmFyQmF6UXV4MTIzNDU2Nzg5MGFiY2RlZg",
		"New session 5 of user govan.", "(root) CMD (cd / && run-parts --report /etc/cron.hourly)",
	} {
		if got := Message(m); got != m {
			t.Errorf("%q is written as %q", m, got)
		}
	}
}

// What is hidden, and how: the names stay.
func TestBlank_WhatIsHidden(t *testing.T) {
	h := hidden
	for _, c := range []struct{ in, want []string }{
		{[]string{"mytool", "start", "bob"}, []string{"mytool", h("start"), h("bob")}},
		{[]string{"mytool", "--pw", "/etc/x"}, []string{"mytool", "--pw", h("/etc/x")}},
		{[]string{"mytool", "--pw=7"}, []string{"mytool", "--pw=" + h("7")}},
		{[]string{"mytool", "-pword"}, []string{"mytool", "-p" + h("word")}},
		{[]string{"mytool", "a=/x"}, []string{"mytool", "a=" + h("/x")}},
		{[]string{"A=1", "ls"}, []string{"A=" + h("1"), "ls"}},
		{[]string{"git", "commit", "-m", "fix"}, []string{"git", "commit", "-m", h("fix")}},
		{[]string{"git", "-c", "http.x=y", "log"}, []string{"git", "-c", "http.x=" + h("y"), "log"}},
		{[]string{"grep", "-q", "word", "x.go"}, []string{"grep", "-q", h("word"), "x.go"}},
		{[]string{"curl", "https://h.example.org/services/T0/x"}, []string{"curl", "https://h.example.org/" + h("services/T0/x")}},
		{[]string{"curl", "https://bob:word@h.example.org/"}, []string{"curl", h("https://bob:word@h.example.org/")}},
		{[]string{"ls", "/x/" + secret}, []string{"ls", h("/x/" + secret)}},
		{[]string{"a b", "x"}, []string{h("a b"), h("x")}},
		{[]string{"ls", "/x/glpat-abcdefgh12", "A.word"}, []string{"ls", h("/x/glpat-abcdefgh12"), h("A.word")}},
		{[]string{"curl", "https://word/", "https://" + secret + "/"}, []string{"curl", h("https://word/"), h("https://" + secret + "/")}},
		{[]string{"go", "test", "-run", "a b", "-skip", secret, "-tags=x=y"}, []string{"go", "test", "-run", h("a b"), "-skip", h(secret), "-tags=" + h("x=y")}},
		{[]string{"mytool", "word=", "-word=x"}, []string{"mytool", h("word="), h("-word=x")}},
		{[]string{"/x/glpat-abcdefgh12", "/a"}, []string{h("/x/glpat-abcdefgh12"), "/a"}},
		{[]string{secret, "/a"}, []string{h(secret), "/a"}},
		{[]string{"ssh", "a b", "ls /x word"}, []string{"ssh", h("a b"), "ls /x " + h("word")}},
		{[]string{"sh", "-c", "ls > word; ls $((x ? 'word' : 1)) $((1+x))"}, []string{"sh", "-c", "ls > " + h("word") + "; ls $((" + h("x ? 'word' : 1") + ")) $((1+x))"}},
		{[]string{"docker", "exec", "db", "psql", "-c", "select 1"}, []string{"docker", "exec", h("db"), "psql", "-c", h("select 1")}},
		{[]string{"sh", "-c", "echo hi > /x/y # why\n"}, []string{"sh", "-c", "echo " + h("hi") + " > /x/y # " + h(" why") + "\n"}},
		{[]string{"sh", "-c", "case $x in word|b) ls;; c) id;; esac; d"}, []string{"sh", "-c", "case $x in " + h("word") + "|" + h("b") + ") ls;; " + h("c") + ") id;; esac; d"}},
		{[]string{"sh", "-c", "a=(word /x); ls"}, []string{"sh", "-c", "a=(" + h("word") + " /x); ls"}},
		{[]string{"sh", "-c", "ls ${X:-word} \"q$(id)\""}, []string{"sh", "-c", "ls ${X:" + h("-word") + "} " + h("q") + "$(id)"}},
	} {
		if got := Args(slices.Clone(c.in)); !slices.Equal(got, c.want) {
			t.Errorf("%q is written as\n%q, want\n%q", c.in, got, c.want)
		}
	}
	// In a line whose quotes are lost, what stands behind a hidden word may be a
	// part of it.
	if got := Line("mytool my old/word 7 -v x"); got != strings.Join([]string{"mytool", h("my"), h("old/word"), h("7"), "-v", h("x")}, " ") {
		t.Errorf("a line: %q", got)
	}
	if got := Line("mytool --pw my old/word -v"); got != strings.Join([]string{"mytool", "--pw", h("my"), h("old/word"), "-v"}, " ") {
		t.Errorf("a line: %q", got)
	}
	if got := Line("ls " + strings.Repeat("/a ", 4*maxRead)); !strings.HasPrefix(got, "[command line of ") {
		t.Errorf("a long line: %.40q", got)
	}
	if got := Script("cat <<'a word'\nx\na word\n"); !strings.HasPrefix(got, "[script of ") {
		t.Errorf("a here-document with an end of two words: %q", got)
	}
	if got := newBudget("x").script(strings.Repeat("ls;", 5000)); !strings.HasPrefix(got, "[script of ") {
		t.Errorf("past its budget: %.40q", got)
	}
	was := Args([]string{"tool", "a b"})
	old := *hashKey.Load()
	defer UseKey(old)
	UseKey([]byte("another"))
	if again := Args([]string{"tool", "a b"}); slices.Equal(was, again) {
		t.Error("the hash has no key: a dictionary finds the word")
	}
	for _, m := range []string{"bob : (command continued) /x " + secret + " -x", "(root) CMD (mysql -p" + secret + " db)", "root: Executing command [USER=root] [TTY=unknown] [CWD=/] [COMMAND=/usr/bin/mysql -p" + secret + "]", "the old one is glpat-abcd" + secret} {
		if got := Message(m); strings.Contains(got, secret) || len(got) < 20 {
			t.Errorf("%q is written as %q", m, got)
		}
	}
	if got := Text(strings.Repeat("a ", maxRead)); !strings.HasPrefix(got, "[text of ") {
		t.Errorf("a long text: %.40q", got)
	}
	deep := strings.Repeat("$(", 100) + strings.Repeat(")", 100)
	if got := Script(deep); !strings.HasPrefix(got, "[script of ") {
		t.Errorf("%.80q", got)
	}
}

// The author's file shows more, and cannot show less.
func TestTable(t *testing.T) {
	defer func() { _ = UseTable([]byte(`{}`)) }()
	line := []string{"mytool", "start", "-x", "word", "--n", "7"}
	if err := UseTable([]byte(`{"programs": {"mytool": {"words": ["start"], "shown": ["-x"], "values": ["--n"]}, "git": {"words": ["wip"]}}}`)); err != nil {
		t.Fatal(err)
	}
	if got := Args(line); !slices.Equal(got, line) {
		t.Errorf("%q", got)
	}
	if got := Args([]string{"git", "commit", "wip"}); got[1] != "commit" || got[2] != "wip" {
		t.Errorf("%q", got)
	}
	for _, bad := range []string{`{"programs": {"x": {"word": ["a"]}}}`, `{} {}`, `x`, ``} {
		if UseTable([]byte(bad)) == nil {
			t.Errorf("%s is taken", bad)
		}
	}
	if got := Args(line); !slices.Equal(got, line) {
		t.Error("a file that is refused changed the table")
	}
	_ = UseTable([]byte(`{}`))
	if got := Args(line); slices.Equal(got, line) {
		t.Error("the file's words stay when the file is gone")
	}
}

// Scripts in scripts, made to take for ever.
func TestBlank_Nested(t *testing.T) {
	for name, one := range map[string][2]string{"eval": {"eval $(", ")"}, "ssh": {"ssh h $(", ")"}, "watch": {"watch \"$(", ")\""}, "quotes": {"bash -c \"$(", ")\""}, "pairs": {"a=", ""}, "json": {`{"a":`, "}"}} {
		for _, n := range []int{18, 5000} {
			s := strings.Repeat(one[0], n) + cu + " a:" + secret + " h" + strings.Repeat(one[1], n)
			began := cpuTime(t)
			got := Script(s)
			if d := cpuTime(t) - began; d > 5*time.Second {
				t.Errorf("%s, %d deep: %s", name, n, d)
			}
			if strings.Contains(got, secret) && one[1] != "" && name != "json" {
				t.Errorf("%s, %d deep: it gets through", name, n)
			}
		}
	}
}

// cpuTime is what this process has computed so far. A limit on it holds on a
// machine that is busy with something else.
func cpuTime(t *testing.T) time.Duration {
	t.Helper()
	var u syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &u); err != nil {
		t.Fatal(err)
	}
	return time.Duration(u.Utime.Nano() + u.Stime.Nano())
}

// Whoever runs commands chooses what is read here: no text takes long.
func TestBlank_Time(t *testing.T) {
	for _, u := range []string{"a=", "a:b@", "-x ", "\"", "'", "(", "`", "$((", "${a", "\\", "http://", "a://b", "key: ", "x-key", "Aa1", "<<a\n", "{\"", "COMMAND=", "--token ", ")", "[", "-c bash "} {
		for _, n := range []int{maxRead - 100, 4*maxRead - 100, 1 << 20} {
			s := strings.Repeat(u, n/len(u))
			for name, f := range map[string]func(string) string{"Text": Text, "Script": Script, "Message": Message, "Line": Line} {
				began := cpuTime(t)
				_ = f(s)
				if d := cpuTime(t) - began; d > 5*time.Second {
					t.Errorf("%s of %d bytes of %q: %s", name, n, u, d)
				}
			}
		}
	}
}

// Nothing a script holds makes the reader fail, and what it cannot read it does
// not pass on.
func FuzzScript(f *testing.F) {
	for _, c := range append(reviewed(secret), tried(secret)...) {
		f.Add(c[len(c)-1])
	}
	f.Fuzz(func(t *testing.T, s string) {
		_ = Script(s)
		_ = Args([]string{"bash", "-c", s})
		_ = Message(s)
		// A whole command in front of anything stays blanked, or all of it goes.
		if got := Script(cu + " bob:" + secret + " h\n" + s); strings.Contains(got, secret) && !strings.Contains(s, secret) {
			t.Fatalf("%q lets it out: %q", s, got)
		}
	})
}

// realCommands is the command lines of a log of auditd's: AUDIT_STREAM_MEASURE, one or
// more with a blank between them. Without it the test is skipped.
func realCommands(t *testing.T) (out [][]string) {
	t.Helper()
	names := os.Getenv("AUDIT_STREAM_MEASURE")
	if names == "" {
		t.Skip("AUDIT_STREAM_MEASURE names no log")
	}
	for name := range strings.FieldsSeq(names) {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for l := range strings.SplitSeq(string(b), "\n") {
			r, ok := parseRecord(l)
			if !ok || r.kind != "EXECVE" {
				continue
			}
			var args []string
			for _, f := range fields(r.body) {
				if m := argRE.FindStringSubmatch(f.key); m != nil && m[2] == "" {
					args = append(args, f.text())
				}
			}
			if len(args) > 0 && !strings.ContainsRune(strings.Join(args, " "), 0xFFFD) {
				out = append(out, args)
			}
		}
	}
	return out
}

// TestBlank_Legible says how much of a real log can still be read, with examples:
// each as it leaves the house.
func TestBlank_Legible(t *testing.T) {
	kinds := map[string]int{}
	examples := map[string][]string{}
	seen := map[string]bool{}
	hiddenRE := regexp.MustCompile(`\[(?:script of )?[0-9]+ bytes: [0-9a-f]{32}\]`)
	all := realCommands(t)
	rng := rand.New(rand.NewPCG(1, 1))
	for _, k := range rng.Perm(len(all)) {
		args := all[k]
		got := Args(slices.Clone(args))
		text := strings.Join(got, " ")
		kind := "partly"
		if slices.Equal(got, args) {
			kind = "fully"
		} else if rest := strings.TrimSpace(hiddenRE.ReplaceAllString(strings.Join(got[1:], " "), "")); rest == "" || regexp.MustCompile(`^(?:-[a-z]{1,3} ?)*$`).MatchString(rest) {
			kind = "hidden"
		}
		kinds[kind]++
		if p := kind + got[0]; !seen[p] && len(text) < 220 && len(examples[kind]) < 10 && len(args) > 1 {
			seen[p] = true
			examples[kind] = append(examples[kind], hiddenRE.ReplaceAllStringFunc(text, func(h string) string { return h[:strings.IndexByte(h, ':')] + "]" }))
		}
	}
	for _, k := range []string{"fully", "partly", "hidden"} {
		t.Logf("%s: %d of %d, %.1f %%", k, kinds[k], len(all), 100*float64(kinds[k])/float64(len(all)))
		for _, e := range examples[k] {
			t.Logf("    %q", e)
		}
	}
}

// TestBlank_Mutated puts a secret in the place of one word of a real command, at
// random, and counts how often it gets through: the lines are nobody's idea of
// where a secret stands. It prints where, never a line.
func TestBlank_Mutated(t *testing.T) {
	all := realCommands(t)
	wordRE := regexp.MustCompile(`[A-Za-z0-9_./:@%+-]+`)
	for _, n := range []int{45, 20000} {
		for _, w := range []string{secret, weak} {
			rng := rand.New(rand.NewPCG(2, uint64(n)))
			tried, through, names := 0, 0, 0
			where := map[string]int{}
			for tried < n {
				args := slices.Clone(all[rng.IntN(len(all))])
				if len(args) < 2 {
					continue
				}
				i := 1 + rng.IntN(len(args)-1)
				how := "a word"
				if parts := wordRE.FindAllStringIndex(args[i], -1); len(parts) > 1 {
					x := parts[rng.IntN(len(parts))]
					args[i] = args[i][:x[0]] + w + args[i][x[1]:]
					how = "in a word of " + fmt.Sprint(min(len(parts), 9)) + " parts"
				} else {
					args[i] = w
				}
				tried++
				if got := byExec(args); strings.Contains(got, w) {
					through++
					// The name of a program, an option or a setting is no place for a
					// secret; how many of them it is is said apart.
					if at := strings.Index(got, w) + len(w); at < len(got) && got[at] == '=' || i == 1 && args[1] == w || strings.Contains(got, "--"+w) {
						how += ", as a name"
						names++
					}
					where[args[0][strings.LastIndexByte(args[0], '/')+1:]+", "+how]++
				}
			}
			t.Logf("%s: %d of %d get through, %.2f %%; as a name %d, else %d, %.2f %%", w, through, tried, 100*float64(through)/float64(tried), names, through-names, 100*float64(through-names)/float64(tried))
			for _, k := range slices.SortedFunc(maps.Keys(where), func(a, b string) int { return where[b] - where[a] })[:min(12, len(where))] {
				t.Logf("    %d %s", where[k], k)
			}
		}
	}
}
