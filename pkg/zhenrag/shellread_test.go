// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

package zhenrag

import (
	"strings"
	"testing"
	"time"
)

// Every form the reader holds. The texts are only read, never run. None of
// them is matched by DestructivePattern alone; those forms have their own
// tests in zhenrag_test.go.
func TestFindDestructive_Refused(t *testing.T) {
	t.Parallel()
	for group, texts := range map[string][]string{
		"kill": {
			"kill -KILL 1", "kill -kill 1", "kill -SIGKILL 1", "kill -s KILL 1", "kill -s 9 1", "kill -sKILL 1",
			"kill -n 9 1", "kill -n9 1", "kill -09 1", "kill --signal KILL 1", "kill --signal=SIGKILL 1", "kill --sig=9 1",
			"kill -s sigkill 1", "/bin/kill -KILL 1", "pkill -9 sshd", "pkill -KILL -f wotan", "pkill -f wotan -KILL",
			"killall -s KILL sshd", "killall -qs KILL sshd", "killall -9 sshd", "systemctl kill -s KILL sshd", "kill -$SIG 1", `kill -s "$SIG" 1`,
			"kill --signal=$SIG 1", "kill -s $(echo KILL) 1",
		},
		"chmod": {
			"chmod 0000 f", "chmod 0 f", "chmod 00 f", "chmod -v 000 f", "chmod -vR 0000 d", "chmod -R -- 000 d", "chmod 7000 f",
			"chmod a-rwx f", "chmod -rwx f", "chmod a= f", "chmod = f", "chmod ugo= f", "chmod u=,g=,o= f", "chmod u-rwx,go-rwx f",
			"chmod a=r,a-r f", "chmod =000 f", "chmod -777 f", "chmod u-rwx,g=u,o= f", "chmod $MODE f", "echo 000 f | xargs chmod", "chmod 2>/dev/null 000 f",
		},
		"rm": {
			"rm -v /etc/x", "rm -- /etc/x", `rm "/etc/x"`, "rm x /etc/x", "rm -i /etc/x", "rm ../../etc/x", "rm a/../../x", "rm ~/x",
			"rm x -r", "rm x -f", "rm x -rf", "rm --recurs d", "rm --forc f", "rm --no-preserve-root x", "rm -v -R d", "rm \"-rf\" d", `rm -r"f" d`,
			"rm $F", `rm "$F"`, "rm $(cat list)", "rm `cat list`", "rm $OPTS d", "cd /etc && rm passwd", "cd; rm x", "cd $D; rm x", "pushd ../..; rm x",
			"ls | xargs rm", "ls | xargs -0 -n 1 rm -v", "ls | parallel rm", "find . -exec rm {} ;", "find . -name '*.o' -delete", "rm -{r,f} d", "{rm,-r,d}",
		},
		"git": {
			"git -C /srv/x push --force", "git -c a=b push -f", "git -C x reset --hard", "git --no-pager reset -q --har", "git push origin +main",
			`git push origin main "--force"`, "/usr/bin/git -C . push origin main --force-with-lease",
			"git clean -f", "git clean -fdx", "git clean -d -x -f", "git clean --force x", "git clean -nf", "git -C /srv/x clean -df", "git -c clean.requireForce=false clean -d",
			"git checkout -f", "git checkout -qf main", "git checkout main --force", "sudo -u git git checkout -f main",
			"git push --mirror x", "git push origin --delete b", "git push origin b --del", "git push -d origin b", "git push origin :b",
			"git -C clean reset --hard", "git -C push reset --hard", "git -C reset push -f", "git -C checkout push origin +main", "git --work-tree clean checkout -f",
			"git switch -f main", "git switch --force main", "git switch --discard-changes main", "git switch --disc main", "git switch -qf main", "git -C /srv/x switch main -f", "git --git-dir x --work-tree y switch -f z",
			"git checkout -- f", "git checkout main -- f", "git checkout .", "git checkout -q .", "git checkout ./a", "git checkout HEAD :/", "git checkout ':(top)a'", "git checkout --pathspec-from-file=x", "git $OPTS checkout -- f", `git -C "$D" checkout -- f`,
			"git restore f", "git restore .", "git restore -- f", "git restore -s HEAD f", "git restore -sHEAD~1 f", "git restore -sWIPS f", "git restore --source=HEAD f", "git restore --staged --worktree f", "git restore -SW f", "git restore -S -W f",
			"git restore --staged --no-staged f", `git restore "$F"`, "git restore --pathspec-from-file=x", "git -c a=b restore f", "git -C restore restore f", "git --shallow-file x restore f", "git --config-env a=b restore f", "git --namespace x restore f", "git --super-prefix x restore f", "git --attr-source x restore f", "git --no-pager restore f", "sudo -u git git restore f", "ls | xargs git restore --", "ls | xargs git restore", "ls | xargs git checkout --", "ls | xargs git restore .",
		},
		"power": {
			"poweroff", "sudo poweroff -f", "/sbin/poweroff", "ssh east poweroff", "true; poweroff", "power\\off", "/sbin/power*", "x && 'poweroff'",
			"halt", "halt -p", "sudo halt", "/sbin/halt", "then halt", "echo x; halt", "ssh east halt", "sudo -n halt", "A=b halt", "docker exec c halt", "asleep halt -f",
			"init 0", "init 6", "sudo init 0", "/sbin/init 6", "telinit 0", "telinit 6",
			"systemctl poweroff", "systemctl halt", "systemctl kexec", "systemctl -i poweroff", "systemctl -H east poweroff", "sudo systemctl --no-wall halt",
			"systemctl start poweroff.target", "systemctl isolate halt.target", "systemctl start kexec.target", "sh -c 'systemctl poweroff'", `system"ctl" re"boot"`,
		},
		"system": {
			"echo x | sudo tee /etc/y", "tee -a /etc/y", "tee x /etc/y z", "tee --append -- /etc/y", "tee </dev/null /usr/lib/x", "docker exec c tee /etc/y",
			"cp x /etc/y", "cp -a x y /usr/local/bin/", "cp x /etc/y -v", "cp -t /etc x", "cp -t/etc x", "cp -vt /etc x", "cp --target-directory=/etc x", "cp --target-directory /etc x", "cp --target=/etc x",
			"cp -- x /etc/y", `cp x "/etc/y z"`, "cp x /etc/$F", "cp x /etc/{a,b}", "cp /etc/passwd{,.bak}", "sudo cp x /boot/y", "find . -exec cp {} /etc \\;", "find . -exec cp -t /etc {} +", "ls | xargs cp -t /etc",
			"mv x /usr/bin/y", "mv x /sbin/y", "mv -f x /bin/y", "install -m 0755 x /usr/local/bin/x", "install x /lib/y", "install -d /etc/x", "install -m 0755 -d /etc/x y", "install --directory /etc/x y", "install -Dt /etc x",
			"mv /etc/x /tmp/y", "mv /etc/x .", "mv a /usr/bin/x b", "mv -t /tmp /etc/x", "mv --target-directory=/tmp /etc/x", "sudo mv -- /var/lib/x /srv", "cd /etc && mv x /tmp/y", "ls | xargs mv /etc/x", "mv /et?/x y",
			"ln -s x /etc/y", "ln -sf x /lib64/y", "ln -sfn x /var/lib/y", "cp img /dev/sdb", "tee /dev/sdb", "cp x /dev/mapper/root", "cp x /dev/null/../sdb",
			"echo x > /etc/y", "echo x >> /etc/y", "echo x >/etc/y", "echo x >| /etc/y", "echo x &> /etc/y", "echo x &>> /etc/y", "echo x >& /etc/y", "echo x 1>/etc/y", "echo x 2>> /var/lib/y", "> /etc/y", ">/etc/y echo x", "cat <> /dev/loop0",
			`echo x > "/etc/y"`, "echo x > /e'tc/y'", "echo x > //etc/y", "echo x > /tmp/../etc/y", "echo x > /./etc/y", "cp x /e?c/y", "cp x /et*/y", "cp x /var/l?b/y",
			"echo b > /proc/sysrq-trigger", "echo 1 > /sys/power/state", "echo x > /lib32/y", "echo x > /libx32/y", "echo x > /etc", "echo x > /dev/mem", "echo x > /dev/shm/y",
			"cd /etc && tee x", "cd /etc; cp /tmp/x passwd", "cd /etc && echo x > passwd", "cd /usr; cd lib; echo x > y", "pushd /etc; mv /tmp/x y", "cd /etc; cp -t . x", "bash -c 'echo x > /etc/y'", "/usr/bin/tee /etc/y", "/bin/t[e]e /etc/y",
		},
		"dd": {"dd bs=1M of=x", "dd bs=1M count=1 if=/dev/zero", "dd bs=1M $OUT"},
		"names": {
			"/bin/rm -v /etc/x", "../bin/rm -v /etc/x", `"rm" -v /etc/x`, `'rm' "-rf" d`, `r\m -v /etc/x`, `\rm -v /etc/x`, `r""m -v /etc/x`, "r''m x /etc/x",
			`"/bin/"rm -v /etc/x`, "/bin/r? -v /etc/x", "/bin/r[m] -v /etc/x", "r${x}m -v /etc/x", "r$@m -v /etc/x", `$'\x72m' -v /etc/x`, `$'\162m' -v /etc/x`,
			"RM -v /etc/x", "rm$IFS-v$IFS/etc/x", "rm${IFS}-v${IFS}/etc/x", "rm\\\n -v \\\n /etc/x", "rm\t-v\t/etc/x",
			`re"boot"`, `/sbin/re\boot`, `'mk'fs.ext4 x`, `shr"ed" x`, `git"" push x '--force'`,
		},
		"wrappers": {
			"sudo rm -v /etc/x", "sudo -u root -- rm -v /etc/x", "sudo -u git rm -v /etc/x", "sudo --user=root rm -v /etc/x", "sudo A=b rm -v /etc/x",
			"env rm -v /etc/x", "env -i A=b rm -v /etc/x", "env -u A rm -v /etc/x", "env -S 'rm -v /etc/x'", "env '-Srm -v /etc/x'", "env '-Skill -KILL 1'", "env '--split-string=rm -v /etc/x'",
			"command rm -v /etc/x", "command -p rm -v /etc/x", "nohup rm -v /etc/x &", "exec -a x rm -v /etc/x", "nice -n 5 rm -v /etc/x",
			"timeout 5 rm -v /etc/x", "setsid rm -v /etc/x", "busybox rm -v /etc/x", "A=b rm -v /etc/x", "time rm -v /etc/x", "docker exec c rm -v /etc/x",
			"sudo nohup kill -KILL 1", "xargs kill -KILL", "ssh east sudo kill -KILL 1", "sudo --command=rm -v /etc/x",
		},
		"nested": {
			`bash -c "rm -v /etc/x"`, "sh -c 'kill -KILL 1'", `bash -lc "sudo chmod 0000 x"`, `sudo bash -c "bash -c 'kill -KILL 1'"`, `su -c "rm -v /etc/x" root`,
			"su '--command=rm -v /etc/x'", `eval "kill -KILL 1"`, `ssh east 'kill -KILL 1'`, "echo $(kill -KILL 1)", "echo `kill -KILL 1`", `echo "$(kill -KILL 1)"`,
			"echo ${X:-$(kill -KILL 1)}", "cat <(kill -KILL 1)", "(kill -KILL 1)", "{ kill -KILL 1; }", `echo "kill -KILL 1" | sh`, `sh <<< "kill -KILL 1"`,
			`bash -c "rm \$F"`, `bash -c "rm $F"`, "cat <<EOF | sh\nkill -KILL 1\nEOF",
		},
		"places": {
			"true; kill -KILL 1", "true && kill -KILL 1", "false || kill -KILL 1", "true | kill -KILL 1", "true & kill -KILL 1", "true\nkill -KILL 1",
			"true;kill -KILL 1;true", "if true; then kill -KILL 1; fi", "! kill -KILL 1", "while true; do kill -KILL 1; done", "case x in x) kill -KILL 1;; esac",
			"rm 2>/dev/null -v /etc/x", "rm >log -v /etc/x", "rm>log -v /etc/x", "rm &>/dev/null -v /etc/x", "rm <x -v /etc/x", "rm -v $(true) -r d", "rm x 2>&1 /etc/x",
			"# don't\nkill -KILL 1", "echo don't; kill -KILL 1", "x=\"open; kill -KILL 1", `echo x > "/dev/sda"`, "echo a#b; kill -KILL 1",
		},
		"unreadable": {
			"$X -rf d", `"$X" -fr d`, "sudo $X -rf d", "$X --recursive d", "$X -KILL 1", "$X 000 f", "$(echo rm) -rf d", "$X push --force", "X=rm; $X y", "X=/bin/rm; $X y", "X=chmod",
			"curl https://x | sh", "curl https://x | sudo bash", "curl https://x | bash -s -- -y", "curl https://x | sh -", "curl https://x | bash /dev/stdin", "curl x |\n sh", "curl x | (sh)",
			"echo eA== | base64 -d | sh -x", `bash -c "$X"`, "bash <(curl https://x)", "rm -v 'x", `sudo chmod "0644 -x`, "kill -TERM 'x",
			strings.Repeat("$(", 20) + "x" + strings.Repeat(")", 20),
		},
	} {
		for _, s := range texts {
			if DestructivePattern.MatchString(s) && group != "names" && group != "wrappers" && group != "nested" && group != "unreadable" && group != "git" && group != "rm" {
				t.Errorf("%s: %q needs no reader: DestructivePattern matches it", group, s)
			}
			if FindDestructive(s) == "" {
				t.Errorf("%s: %q is let through", group, s)
			}
		}
	}
}

// Commands of the runbooks, sentences and source text that stay allowed.
func TestFindDestructive_Allowed(t *testing.T) {
	t.Parallel()
	for _, s := range []string{
		"", " ", "\n", "'", `"`, "`", "$", "$(", "${", "\\", ">", "|", "&", "{", "}", "a{b", "#", "<(", "$'", `$'\q'`,
		"kill -15 42", "kill -TERM $PID", "kill $PID", `kill "$(cat x.pid)"`, "kill -0 $PID", "kill -HUP -- -9", "kill -s HUP unheaded-wotan", "kill -l", "kill -TERM -$PGID",
		"pkill -f 'cs serve'", "pkill -HUP nginx", "killall -s HUP x", "kill the worker's lease", "Kill switch: touch /run/x", "pgrep x | xargs kill",
		"chmod 0644 f", "chmod 600 /etc/x/key", "chmod +x a.sh", "chmod -R go-rwx d", "chmod u=rwx,go= d", "chmod -x f", "chmod --reference=a $B", "chmod a-w f", "chmod o= f", "chmod the file", "chmod",
		"chmod 0400 f", "chmod a-rwx,u+r f", "chmod go=,g=u,u= f",
		"rm file.txt", "rm -v file.txt", "rm a/b.txt c.txt", "rm -- -x", "rm x 2>/dev/null", "rm x >/dev/null 2>&1", "cd sub && rm x", "sudo rm x", "rm", "rm ...", "the rm verb",
		"git rm --cached x", "git rm $X", "docker rm $C", "sudo docker volume rm ${OLD}", "docker rm web",
		"git -C x push origin main", "git -C x reset --soft HEAD~1", "git push -u origin main", "git push origin fix-form", "git log --format=+x",
		"find . -name '*.go'", "find / -newer x -print", "dd", "add of=x", `X=kill`, "FORMAT=rmx",
		"a | b; sh", "x | bash a.sh", "true # kill -KILL 1", "/* exec /bin/sh $x */", "tar $X -rf a.tar", "$X -conf-dir r", `bash -c "cd $D && ls"`,
		"$BIN --help", `"$BIN" -f x.yaml`, "$X -route local -family y", "$HOME/bin/x /etc/y", "$X 100",
		"bash scripts/x.sh /etc/y", "bash -n x.sh", `bash "$DIR/x.sh"`, "ls *.sh | xargs -n1 bash", "ssh east 'date -u && timedatectl | grep x'",
		"| shell | bash |\n| x | sh |", "case $f in *.bash|sh) echo;; esac", "sh -c 'echo hi'", "x || sh", "echo x |\n\ncat",
		"/* a comment */", "**D** = done", "[C]** of=x", "- [ ] -9 things", "go test -run 'Confirm' -race", "it's fine; don't format it", "/proc/* -not",
		"git clean -n", "git clean -nd", "git clean", "git checkout main", "git checkout -b fix-form", "git checkout --", "git checkout origin/main", "git checkout -b x origin/main", "git checkout --detach", "git push origin a:b", "git push --dry-run origin b",
		"git switch main", "git switch -c x", "git switch --conflict=diff3 main", "git switch -c fix-form", "git switch --detach main", "git switch -", "git restore", "git restore --staged f", "git restore -S f", "git restore -qS .", "git restore --staged -sWIP f", "git restore -S -s HEAD f", "git restore --help", "ls | xargs git restore -S",
		"git log -- restore x", "git add restore x", "git -C restore status x", "git --work-tree checkout log -- f", "git diff main -- f", "git log --format=%x -- checkout", "git reset -- f",
		"git log --grep=clean", "git push origin :",
		"init", "init 3", "git init", "git init 0dir", "terraform init", "systemctl status x", "systemctl restart x", "systemctl enable halt-x", "systemctl list-units",
		"halt the run", "the CPU will halt", "a trap -> halt; next", "HALT", "| HALT |", "poweroff the lamp", "Poweroff", "exit, abort, halt",
		"tee x", "tee /tmp/y", "tee /srv/etc/y", "tee", "cp /etc/x y", "cp /etc/x /tmp/y", "cp -r /usr/share/x .", "cp x", "cp /etc/x", "mv a b", "mv /tmp/x /srv/y", "cd /etc; mv /tmp/x /srv/y", "mv /dev/null x", "ln -s /usr/bin/x", "ln -s /etc/x y", "install -m 0644 /etc/x y",
		"apt-get install x", "Install it /etc/x", "pip install /usr/x", "docker cp c:/etc/x y", "docker cp x c:/etc/y", `cp x "$D"`, `cp x "$D/etc/y"`, `echo x > "$D/bin/y"`, `echo x > "$D"/etc/y`, "echo x > ~/etc/y",
		"echo x > /tmp/y", "echo x > /etcetera", "echo x > /var/log/y", "echo x > /var/libs/y", "echo x > /library/y", "echo x > /srv/dev/y", "cat < /etc/x", "cat </etc/x >y", "sort <<< /etc/x",
		"echo x > /dev/null", "echo x >> /dev/null", "echo x &>/dev/null", "echo x > /dev/stdout", "echo x > /dev/stderr", "x | tee /dev/stderr", "x | tee /dev/null", "cp x /dev/stdout", "cp --verbose /etc/x y", "cp -tout /etc/x", "cp --target-directory=out /etc/x", "cp x -t", "cp -", "git push -", "git -c clean.requireForce=false status", "x 2>&1", "exec 3<>/dev/tcp/127.0.0.1/80", "echo x > /dev/udp/127.0.0.1/53",
		"cd /etc && cat x", "cd /etc; ls 2>&1", "cd /etc; x >&2", "cd /etc; ls > /tmp/x", "cd /etc; cd /tmp; echo x > y", "cd /etc; cp x /tmp/y", "cd /etc; cp -v x /tmp/y", `cd /etc; echo x > "$D"`,
		"rebootstrap", "echo hi > /dev/null", "a <- b; c -> d", "if x < 9 && y > 3 { return }", "sed 's/^[ \\t]*//;s/[ \\t]*$//'", "awk '{print $1}' /etc/passwd",
	} {
		if m := FindDestructive(s); m != "" {
			t.Errorf("%q is refused for %q", s, m)
		}
	}
}

// What the table refuses stays refused, whatever the reader makes of it.
func TestFindDestructive_KeepsThePattern(t *testing.T) {
	t.Parallel()
	for _, v := range Verbs {
		for _, s := range v.Seeds {
			for _, text := range []string{s, "it's " + s, "# " + s, "'" + s + "'", strings.ToUpper(s)} {
				if DestructivePattern.MatchString(text) && FindDestructive(text) == "" {
					t.Errorf("%q is let through", text)
				}
			}
		}
	}
	for _, s := range []string{"# rm -rf /", "git rm -f x", "confirm -race"} {
		if FindDestructive(s) == "" {
			t.Errorf("%q is let through; the pattern alone refused it", s)
		}
	}
}

func TestFindDestructiveArgv(t *testing.T) {
	t.Parallel()
	for _, argv := range [][]string{
		{"rm", "-rf", "x"}, {"rm", "-v", "/etc/x"}, {"sudo", "kill", "-s", "KILL", "1"}, {"chmod", "0000", "x"}, {"sh", "-c", "kill -KILL 1"},
		{"/bin/rm", "a b", "/etc/x"}, {"git", "push", "--force"},
		{"poweroff"}, {"systemctl", "poweroff"}, {"git", "clean", "-fdx"}, {"tee", "/etc/x"}, {"cp", "a b", "/etc/x"},
	} {
		if FindDestructiveArgv(argv) == "" {
			t.Errorf("%q is let through", argv)
		}
	}
	for _, argv := range [][]string{nil, {""}, {"rm", "x"}, {"echo", "a", "/etc/x"}, {"kill", "-TERM", "1"}, {"chmod", "0644", "x"}, {"cp", "/etc/x", "y"}, {"tee", "x"}} {
		if m := FindDestructiveArgv(argv); m != "" {
			t.Errorf("%q is refused for %q", argv, m)
		}
	}
}

// Text made to be slow to read is refused or read, and does not hold the
// gate: the steps are bounded by the size of the text.
func TestFindDestructive_Bounded(t *testing.T) {
	t.Parallel()
	start := time.Now()
	for _, s := range []string{
		strings.Repeat("kill x ", 100_000), strings.Repeat("cp x ", 100_000), strings.Repeat("$(", 20_000), strings.Repeat("`", 20_001), strings.Repeat("${x ", 20_000),
		strings.Repeat(`"$(`, 20_000), strings.Repeat("{a,", 20_000) + "}", strings.Repeat("'\\''", 20_000),
	} {
		FindDestructive(s)
	}
	if d := time.Since(start); d > 60*time.Second {
		t.Errorf("reading took %v", d)
	}
	if FindDestructive(strings.Repeat("kill x ", 100_000)) == "" {
		t.Error("a text past the budget is let through")
	}
}

func FuzzFindDestructive(f *testing.F) {
	for _, s := range []string{"rm -rf x", `bash -c "$X"`, "a{b,c}d <(x) $'\\x72'", "echo don't `x` ${y:-$(z)} &> w"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if FindDestructive(s) == "" && DestructivePattern.MatchString(s) {
			t.Errorf("%q: weaker than the pattern", s)
		}
	})
}
