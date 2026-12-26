// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tap

import (
	"fmt"
	"os"
	"slices"
	"strings"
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

func misses(cases [][]string, blank func([]string) string) (out [][]string) {
	for _, c := range cases {
		if strings.Contains(blank(slices.Clone(c)), secret) {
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

// The rate at which secrets get through, by road. What is missed is written down
// here: a change that misses more is red.
func TestBlank_Misses(t *testing.T) {
	for road, blank := range map[string]func([]string) string{"exec": byExec, "sudo in the journal": bySudo, "sudo in auditd": byAuditdsSudo} {
		for list, c := range map[string]struct {
			cases [][]string
			known int
		}{"the review's": {reviewed(secret), 0}, "our own": {tried(secret), 5}, "held out": {heldOut(secret), 1}, "held out again": {heldOutAgain(secret), 5}} {
			m := misses(c.cases, blank)
			t.Logf("%s, %s: %d of %d get through", road, list, len(m), len(c.cases))
			if len(m) > c.known {
				for _, a := range m {
					t.Errorf("%s: %q becomes %q", road, a, blank(slices.Clone(a)))
				}
			}
		}
	}
}

// What a reader of the stream needs stays.
func TestBlank_WhatStays(t *testing.T) {
	for _, c := range [][]string{
		{"ls", "-la", "/etc/passwd"}, {"go", "test", "-race", "./pkg/token"}, {"git", "commit", "-m", "fix: the password is not here"},
		{"grep", "-rn", "key", "src"}, {"docker", "run", "-p", "127.0.0.1:80:80", "nginx"}, {"mkdir", "-p", "a/b"}, {"ssh", "govan@east"},
		{"ssh", "-p", "22", "east", "systemctl restart x"}, {"bash", "-c", "cd /x && go test ./... 2>&1 | tail -5"},
		{"bash", "-c", "for f in a b; do echo \"$f\"; done; if [ -f x ]; then rm -- x; fi"}, {"sh", "-c", "x=$(git rev-parse HEAD); echo ok"},
		{"tar", "-pxf", "a"}, {"git", "-c", "log.showSignature=false", "-C", "/tmp/TestSomething_OfOurs123456789/001/repo", "log"}, {"mysql", "-p", "db"}, {"curl", "-s", "-o", "/dev/null", "http://127.0.0.1:9090/-/ready"}, {"mytool", "--config", "/etc/x.json", "--count=3", "-v"},
		{"openssl", "x509", "-in", "/etc/x.pem", "-key", "/etc/x.key"}, {"env", "A=1", "make", "-j4"}, {"env", "GOFLAGS=-mod=readonly", "P=/a:$PATH", "go", "vet"}, {"sudo", "-u", "postgres", "id"},
		{"bash", "/usr/local/bin/x.sh", "--all"}, {"env", "TOKEN=$TOKEN", "make"}, {"bash", "-c", "export TOKEN=\"$T\""}, {"id", ""}, {"systemctl", "restart", "unheaded-kanban.service"},
		{"useradd", "-m", "-s", "/bin/bash", "bob"}, {"psql", "-c", "select 1"},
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

func TestBlank_NotUnderstood(t *testing.T) {
	got := Args([]string{"/opt/mytool", "login", "bob", secret})
	if len(got) != 2 || got[0] != "/opt/mytool" || !strings.HasPrefix(got[1], "[3 arguments, not read: ") {
		t.Errorf("%q", got)
	}
	if again := Args([]string{"/opt/mytool", "login", "bob", secret}); !slices.Equal(got, again) {
		t.Error("the same line has another hash")
	}
	if other := Args([]string{"/opt/mytool", "login", "bob", secret + "x"}); slices.Equal(got, other) {
		t.Error("another line has the same hash")
	}
	old := *hashKey.Load()
	defer UseKey(old)
	UseKey([]byte("another"))
	if again := Args([]string{"/opt/mytool", "login", "bob", secret}); slices.Equal(got, again) {
		t.Error("the hash has no key: a dictionary finds the word")
	}
	defer UseKnown(nil)
	UseKnown([]string{"mytool"})
	if got := Args([]string{"/opt/mytool", "status", "x y"}); !slices.Equal(got, []string{"/opt/mytool", "status", "x y"}) {
		t.Errorf("a program that was named: %q", got)
	}
	if got := Message("bob : (command continued) y:" + secret + " -x"); strings.Contains(got, secret) {
		t.Errorf("the rest of a long line: %q", got)
	}
	for _, m := range []string{"(root) CMD (mysql -p" + secret + " db)", "root: Executing command [USER=root] [TTY=unknown] [CWD=/] [COMMAND=/usr/bin/mysql -p" + secret + "]", "the old one is glpat-abcd" + secret} {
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

// Scripts in scripts, made to take for ever.
func TestBlank_Nested(t *testing.T) {
	for name, one := range map[string][2]string{"eval": {"eval $(", ")"}, "ssh": {"ssh h $(", ")"}, "watch": {"watch \"$(", ")\""}, "quotes": {"bash -c \"$(", ")\""}, "pairs": {"a=", ""}, "json": {`{"a":`, "}"}} {
		for _, n := range []int{18, 5000} {
			s := strings.Repeat(one[0], n) + cu + " a:" + secret + " h" + strings.Repeat(one[1], n)
			began := time.Now()
			got := Script(s)
			if d := time.Since(began); d > 5*time.Second {
				t.Errorf("%s, %d deep: %s", name, n, d)
			}
			if strings.Contains(got, secret) && one[1] != "" && name != "json" {
				t.Errorf("%s, %d deep: it gets through", name, n)
			}
		}
	}
}

// Whoever runs commands chooses what is read here: no text takes long.
func TestBlank_Time(t *testing.T) {
	for _, u := range []string{"a=", "a:b@", "-x ", "\"", "'", "(", "`", "$((", "${a", "\\", "http://", "a://b", "key: ", "x-key", "Aa1", "<<a\n", "{\"", "COMMAND=", "--token ", ")", "[", "-c bash "} {
		for _, n := range []int{maxRead - 100, 4*maxRead - 100, 1 << 20} {
			s := strings.Repeat(u, n/len(u))
			for name, f := range map[string]func(string) string{"Text": Text, "Script": Script, "Message": Message, "Line": Line} {
				began := time.Now()
				_ = f(s)
				if d := time.Since(began); d > 5*time.Second {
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

// TestBlank_Legible says how much of a real log stays readable:
// AUDIT_STREAM_MEASURE as in TestMeasure. It prints counts and the names of
// programs only.
func TestBlank_Legible(t *testing.T) {
	name := os.Getenv("AUDIT_STREAM_MEASURE")
	if name == "" {
		t.Skip("AUDIT_STREAM_MEASURE names no log")
	}
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	all, unreadN, changed := 0, 0, 0
	progs := map[string]int{}
	j := &joiner{}
	for l := range strings.SplitSeq(string(b), "\n") {
		r, ok := parseRecord(l)
		if !ok || r.kind != "EXECVE" {
			continue
		}
		_ = j
		var args []string
		for _, f := range fields(r.body) {
			if m := argRE.FindStringSubmatch(f.key); m != nil && m[2] == "" {
				args = append(args, f.text())
			}
		}
		if len(args) == 0 {
			continue
		}
		all++
		got := strings.Join(Args(slices.Clone(args)), "\x00")
		if strings.Contains(got, "not read:") {
			unreadN++
			progs[args[0][strings.LastIndexByte(args[0], '/')+1:]]++
		} else if got != strings.Join(args, "\x00") {
			changed++
		}
	}
	t.Logf("%d commands: %d with a part not read, %d with a part blanked", all, unreadN, changed)
	type pn struct {
		p string
		n int
	}
	var top []pn
	for p, n := range progs {
		top = append(top, pn{p, n})
	}
	slices.SortFunc(top, func(a, b pn) int { return b.n - a.n })
	t.Logf("not read, by program: %v", top[:min(len(top), 25)])
}
