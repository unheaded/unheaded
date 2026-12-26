<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# The audit receiver, by hand

For the person who owns the machines. No agent runs any of this, and no agent gets a login on a receiver (ADR-167). What it is and what its mails mean: `wiki/Audit-Stream.md`.

| Word | Is |
|---|---|
| west | the sender, `192.0.2.1` here |
| the box | the first receiver, `192.0.2.10` here |
| orion | the second receiver |
| the clean machine | a computer of yours no agent has ever had a login on: a laptop, or one started from a Debian live stick. Not west, not east |
| the paper | a sheet you write sums on by hand |

`#` is a root prompt, `$` yours. Do the steps in their order: each needs the ones before it.

## 1. The program, on the clean machine

West must not make the program that watches west.

1. Go, from <https://go.dev/dl/>: go1.27.5, the version in the line `toolchain` of this repository's `go.mod`, for linux-amd64. Compare its SHA-256 with the one on that page.
2. The source, at one commit you have looked at:
   ```
   $ git clone https://github.com/unheaded/unheaded && cd unheaded
   $ git checkout COMMIT
   $ git verify-commit HEAD              # signed by you; import your public key first
   $ git log -5 --stat -- pkg/auditstream cmd/audit-receiver pkg/audit deploy/audit-receiver
   ```
3. Build, into the directory beside the source: a file in the tree would make the next build another one. It needs no other module, and with that version of Go no network:
   ```
   $ CGO_ENABLED=0 GOTOOLCHAIN=go1.27.5 GOFLAGS= go build -trimpath -ldflags="-s -w" -o ../audit-receiver ./cmd/audit-receiver
   $ sha384sum ../audit-receiver
   ```
   Write COMMIT and the sum on the paper.
4. On west, a fresh clone at the same commit, and the same two lines. West's own Go is older and fetches that version, unless it has it. Both sums have to be the same. If they are not, stop: one of the two machines has another source or another compiler.
5. Copy to a USB stick, from the clean machine: `../audit-receiver` and the directory `deploy/audit-receiver`. This stick is called the program stick; it never goes into west.

## 2. The box

1. Debian, from an image you downloaded and checked on the clean machine. A user and a password of its own. At "software selection" leave out the desktop and the SSH server.
2. A disk for the lines: half a gigabyte on a quiet day of west's, 3 to 5 GB a day at the rate of a busy hour (2026-12-26).
3. A fixed address, the house's router as its gateway, and names and time from the router:
   ```
   # printf '[Time]\nNTP=192.0.2.254\n' > /etc/systemd/timesyncd.conf      # the router's address
   # systemctl restart systemd-timesyncd
   ```
4. The firewall, in and out. `192.0.2.1` is west, `192.0.2.254` the router; the mail relay's port stands for any address, because a relay has many:
   ```
   # apt install nftables
   # cat > /etc/nftables.conf <<'E'
   #!/usr/sbin/nft -f
   flush ruleset
   table inet filter {
     chain input {
       type filter hook input priority 0; policy drop;
       iif lo accept
       ct state established,related accept
       ip saddr 192.0.2.1 tcp dport 19160 accept
     }
     chain forward { type filter hook forward priority 0; policy drop; }
     chain output {
       type filter hook output priority 0; policy drop;
       oif lo accept
       ct state established,related accept
       ip daddr 192.0.2.254 udp dport { 53, 123 } accept
       ip daddr 192.0.2.254 tcp dport 53 accept
       tcp dport 587 accept
     }
   }
   E
   # systemctl enable --now nftables
   # nft list ruleset | grep -c 'policy drop'                              # 3
   ```
   Check it: `timeout 5 bash -c '</dev/tcp/deb.debian.org/443'` has to fail.
5. Updates of Debian do not pass this firewall. Once a month, at the keyboard: `systemctl stop nftables && apt update && apt upgrade; systemctl start nftables`, and restart the box.

## 3. The receiver on the box

With the program stick:

```
# sha384sum audit-receiver                                  # as on the paper
# install -m 0755 audit-receiver /usr/local/bin/
# adduser --system --group --no-create-home audit-receiver
# install -d -m 0750 -g audit-receiver /etc/audit-receiver
# audit-receiver keygen --dir /etc/audit-receiver --name box
# chown audit-receiver: /etc/audit-receiver/stream.key
```

`keygen` prints the fingerprint of the box's certificate: on the paper. `stream.key` never leaves the box. Copy `/etc/audit-receiver/stream.crt` to a second stick as `box.crt`. The second stick is called the certificate stick: it goes between the machines and holds certificates and, in step 9, a file of hashes: nothing secret and no program.

## 4. The sender on west

```
$ scripts/build-binaries.sh --out bin/release audit-sender
$ sudo install -m 0755 bin/release/audit-sender /usr/local/bin/
$ sudo install -d -m 0755 /etc/unheaded/audit-stream
$ sudo audit-sender keygen --dir /etc/unheaded/audit-stream --name west      # west's fingerprint: on the paper
$ sudo install -m 0644 box.crt /etc/unheaded/audit-stream/box.crt            # from the certificate stick
$ audit-sender fingerprint --cert /etc/unheaded/audit-stream/box.crt         # the box's, as on the paper
$ sudo install -m 0644 deploy/audit-sender/sender.json.example /etc/unheaded/audit-stream/sender.json
```

In `sender.json`: the box's address under `full`; `"zhen": null` until step 7 is done; `"audit_events": false` until migration 078 is applied. A table of your own of what may be shown of a command line is for later (`programs_file`, `wiki/Audit-Stream.md`). Then the account, the Well's password and the unit, as the head of `deploy/systemd/unheaded-audit-sender.service` says, **without starting it**. Copy `/etc/unheaded/audit-stream/stream.crt` to the certificate stick as `west.crt`.

## 5. The receiver's settings, and its start

1. At your mail provider: a login for the box alone.
2. On the box, with both sticks:
   ```
   # install -m 0644 west.crt /etc/audit-receiver/west.crt
   # audit-receiver fingerprint --cert /etc/audit-receiver/west.crt          # west's, as on the paper
   # install -m 0640 -g audit-receiver receiver.json.example /etc/audit-receiver/receiver.json
   # install -m 0600 -o audit-receiver /dev/null /etc/audit-receiver/mail.password
   ```
3. Edit `receiver.json`: the relay, the login, your address, the day and hour of the weekly mail (`all_well`). Write the password into `mail.password`.
4. ```
   # cp audit-receiver.service audit-receiver-seal.service audit-receiver-seal.timer /etc/systemd/system/
   # systemctl daemon-reload
   # runuser -u audit-receiver -- audit-receiver test-mail
   ```
   The mail has to arrive before you go on.
5. `# systemctl enable --now audit-receiver.service audit-receiver-seal.timer`
6. On west: `$ sudo systemctl enable --now unheaded-audit-sender.service`

After every later change of `receiver.json`, a certificate or the password: `# systemctl restart audit-receiver`. It reads its settings only when it starts.

## 6. Try it

| Do | Then |
|---|---|
| `# journalctl -u audit-receiver -f` on the box | "west/full from line 1" |
| `$ sudo true` on west | the line stands in the newest file under `/var/lib/audit-receiver/data/west/full/` within seconds |
| pull the box's cable for six minutes | when it is back, a mail "silent" and one "back"; none of a gap |
| on west `$ sudo systemctl stop unheaded-audit-sender`, for eleven minutes, then start it | "silent", with "stopped on a host that stays up", at the eleventh minute; then "back" |
| shut west down for the night | no mail |
| wait for the day of `all_well` | "all is well" |

**Put the weekly mail in your calendar.** A receiver that is dead, or whose way to the relay somebody cut, cannot say so: that mail not coming is how you know.

## 7. Orion

First close west's way in, then let the stream come. Everything here is done from the clean machine or at orion's own console, never from west.

1. West's tunnel gets an account of its own on orion that can do one thing:
   ```
   # adduser --disabled-password --gecos '' tunnel
   ```
   and the public key west's tunnel uses into `/home/tunnel/.ssh/authorized_keys`, with `restrict,port-forwarding ` before it.
2. In `/etc/ssh/sshd_config.d/10-tunnel.conf`, with the tunnel's own port for `PORT`:
   ```
   Match User tunnel
       AllowTcpForwarding remote
       PermitListen localhost:PORT
       PermitOpen none
       AllowStreamLocalForwarding no
       AllowAgentForwarding no
       X11Forwarding no
       PermitTTY no
       PasswordAuthentication no
       KbdInteractiveAuthentication no
       ForceCommand /usr/sbin/nologin
   ```
   `# sshd -t && systemctl reload ssh`, with your own session left open. `restrict` or `permitlisten` on the key alone is not enough: with them west may still connect to whatever orion reaches (`-L`, `-D`, `-W`), or run commands.
3. Your own way in, before any other is shut. On the clean machine make a key, if it has none, and put it on orion while the password still works:
   ```
   $ ssh-keygen -t ed25519
   $ ssh-copy-id YOUR-ACCOUNT@orion
   ```
   Leave this session on orion open, with a root shell in it, until step 5 is done. In a second window, from the clean machine:
   ```
   $ ssh -o PasswordAuthentication=no -o KbdInteractiveAuthentication=no YOUR-ACCOUNT@orion
   $ sudo -v
   ```
   Go on only if both work. Then, in the first window, take every other key of west out of every account on orion (`# grep west /home/*/.ssh/authorized_keys* /root/.ssh/authorized_keys*`: sshd reads `authorized_keys2` too. Look at each key you do not know, and leave the new one), and turn password logins off for all, in a file of its own that is read before the block above:
   ```
   # printf 'PasswordAuthentication no\nKbdInteractiveAuthentication no\n' > /etc/ssh/sshd_config.d/05-no-passwords.conf
   # sshd -t && systemctl reload ssh
   # sshd -T -C user=YOUR-ACCOUNT,host=x,addr=192.0.2.1 | grep -i -e passwordauth -e kbdinter      # no, twice
   ```
   At the end of `10-tunnel.conf` it would hold for `tunnel` alone. Log in from the clean machine once more, in a new window, before you close the first. If that fails, the way back, in the first window or at orion's console:
   ```
   # rm /etc/ssh/sshd_config.d/05-no-passwords.conf && sshd -t && systemctl reload ssh
   ```
4. On west, the tunnel as `ssh -N -R PORT:127.0.0.1:22 tunnel@orion`. Written `-R 127.0.0.1:PORT:...` it does not match `localhost` and is refused.
5. Check from west. Each has to fail:

   | Command | Has to say |
   |---|---|
   | `ssh tunnel@orion id` | "This account is currently not available." and nothing of `id` |
   | `ssh -W 127.0.0.1:22 tunnel@orion` | "administratively prohibited" |
   | `ssh -N -L 9000:127.0.0.1:22 tunnel@orion`, and in a second window `nc -w 3 127.0.0.1 9000` | nothing in the second, "administratively prohibited" in the first. `SSH-2.0` means it is open |
   | `ssh -N -o ExitOnForwardFailure=yes -R 9001:127.0.0.1:22 tunnel@orion` | "remote port forwarding failed" |
   | `ssh YOUR-ACCOUNT@orion` | "Permission denied" |

6. The program stick and the certificate stick, or `scp` from the clean machine under your own login. Steps 3 and 5.1 to 5.5 again on orion, with `"name": "orion"`, `"streams": ["west/zhen"]`, a key and a mail login of its own; the certificate goes back to west as `orion.crt`.
7. Orion's firewall: port 19160 in. If your house has a fixed address, from that alone. If it has none, the port is open to everybody: without west's certificate nobody gets further than the handshake, and 32 at once is the most, 4 from one address.
8. On west: `orion.crt` into `/etc/unheaded/audit-stream/`, its fingerprint against the paper, the block `zhen` of the example into `sender.json` with orion's address, `$ sudo systemctl restart unheaded-audit-sender`.

What a person types to Zhen is not in this stream (`wiki/Audit-Stream.md`).

## 8. When a mail says "gap" or "broken"

It comes at once and then every day until you have looked into it. Look first: `wiki/Audit-Stream.md` says what each means, `verify` shows where. Then, on that receiver:

```
# runuser -u audit-receiver -- audit-receiver looked
```

The daily mail stops within a minute. The next gap is mailed again.

## 9. Compare the two, once a month

1. On orion, its own copy first: `# audit-receiver verify --data /var/lib/audit-receiver/data`. Exit 0.
2. `# audit-receiver heads --data /var/lib/audit-receiver/data > heads.jsonl`. Exit 0; it says so if a line it should have read is damaged.
3. Carry the file to the box, by the clean machine and the certificate stick.
4. On the box: `# audit-receiver verify --data /var/lib/audit-receiver/data --heads heads.jsonl; echo $?`

`0`, `"breaks": []`, and `matched` the same as `told`: every line orion was told of is on the box with the same hash, and the chain between them is whole. A heads file whose end is missing is refused. After west's spool was put back from a copy, lines of the old life are named; the mail "new life" said so on that day.

## 10. When the disk fills

The program deletes nothing. It mails at 80 %, and at the last gigabyte it takes no more and says so; west keeps what waits. To make room: copy the oldest files to another disk, compare them (`sha384sum`), then `# chattr -i FILE && rm FILE`. From then on `verify` says that the first lines are missing, and exits 1, every time: note the first line that is left, and read whether that is the only break. With `--heads`, lines orion was told of from before it are named too.

## 11. A new key

| Lost or taken | Do |
|---|---|
| the box, or its key | a new box from step 2 on, with a new key. On west the new `box.crt`, then restart the sender. The new box begins in the middle: one mail "gap", then `looked`. What only the old box had is gone, but for what orion holds and the last `keep_bytes` on west |
| west's key, or you think so | on west, stop the sender, `$ sudo audit-sender keygen --dir NEWDIR --name west`, put both files in the place of the old ones, a new fingerprint on the paper. Carry the new `west.crt` to **both** receivers, replace the old one, compare, restart each, then start the sender. The old key is worth nothing from the moment the receivers have restarted. The stream goes on with the next number. Lines from the time somebody had the key may be theirs: the mails "second sender", "fork" and "new life" say when |

## 12. A new version of the program

Step 1 again with the new commit, then `install` it over the old one on the receiver and `# systemctl restart audit-receiver`. The receivers first, then west.
