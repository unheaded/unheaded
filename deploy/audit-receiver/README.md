<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# The audit receiver, by hand

For the person who owns the machines. No agent runs any of this, and no agent gets a login here (ADR-167). What it is and what its mails mean: `wiki/Audit-Stream.md`.

`192.0.2.10` stands for the box, `west` for the sender. Commands with `#` are root's.

## 1. The box

1. Debian, from an image whose checksum you compared. Its own user and password, used nowhere else. No SSH server: at the installer's software selection leave everything out. Screen and keyboard only.
2. A disk for the lines. West, 2026-12-26: half a gigabyte on a quiet day; 3 to 5 GB a day at the rate of its busiest hour's builds.
3. A fixed address on the lab's network. The clock from the house's router or a time server.
4. The firewall: in, only port 19160 and only from west; out, only the mail relay, names and time.
   ```
   # apt install nftables
   # cat > /etc/nftables.conf
   flush ruleset
   table inet filter {
     chain input {
       type filter hook input priority 0; policy drop;
       iif lo accept
       ct state established,related accept
       ip saddr 192.0.2.1 tcp dport 19160 accept
     }
     chain forward { type filter hook forward priority 0; policy drop; }
   }
   # systemctl enable --now nftables
   ```

## 2. The program

On west, from a clean checkout you read:

```
scripts/build-binaries.sh --out bin/release audit-receiver audit-sender
sha384sum bin/release/audit-receiver
```

Write the sum down on paper. Copy to a USB stick: `bin/release/audit-receiver` and this directory. On the box:

```
# sha384sum audit-receiver        # the same as on the paper
# install -m 0755 audit-receiver /usr/local/bin/
# adduser --system --group --no-create-home audit-receiver
# install -d -m 0750 -g audit-receiver /etc/audit-receiver
# cd /etc/audit-receiver
# audit-receiver keygen --dir . --name box
# chown audit-receiver: stream.key
```

`keygen` prints the certificate's fingerprint. Write it down. `stream.key` never leaves the box; copy `stream.crt` to the stick as `box.crt`.

## 3. The sender on west

```
sudo install -m 0755 bin/release/audit-sender /usr/local/bin/
sudo install -d -m 0755 /etc/unheaded/audit-stream
sudo audit-sender keygen --dir /etc/unheaded/audit-stream --name west
sudo install -m 0644 box.crt /etc/unheaded/audit-stream/box.crt
audit-sender fingerprint --cert /etc/unheaded/audit-stream/box.crt     # as on the paper
sudo install -m 0644 deploy/audit-sender/sender.json.example /etc/unheaded/audit-stream/sender.json
```

Edit `sender.json`: the box's address; `"zhen": null` until orion is ready. The rest of the installation is at the top of `deploy/systemd/unheaded-audit-sender.service`. Do not start it yet. Write west's fingerprint down; `stream.crt` goes on the stick as `west.crt`.

## 4. The receiver's settings

On the box:

```
# install -m 0644 west.crt /etc/audit-receiver/west.crt
# audit-receiver fingerprint --cert /etc/audit-receiver/west.crt       # west's, as on the paper
# install -m 0640 -g audit-receiver receiver.json.example /etc/audit-receiver/receiver.json
# install -m 0600 -o audit-receiver /dev/null /etc/audit-receiver/mail.password
```

Edit `receiver.json`: the mail relay, a login made for this box alone, your address. Write the login's password into `mail.password`. No mail wanted: leave `mail` out; alarms are then in `alarms/` and in the journal.

```
# cp audit-receiver.service audit-receiver-seal.service audit-receiver-seal.timer /etc/systemd/system/
# systemctl daemon-reload
# runuser -u audit-receiver -- audit-receiver test-mail
# systemctl enable --now audit-receiver.service audit-receiver-seal.timer
```

The mail has to arrive. Then on west: `sudo systemctl enable --now unheaded-audit-sender.service`.

## 5. Try it

| Do | Then |
|---|---|
| `journalctl -u audit-receiver -f` on the box | "west/full from line 1" |
| `sudo true` on west | the line is in the box's newest file under `/var/lib/audit-receiver/data/west/full/` within seconds |
| pull the box's cable for six minutes | a mail: silent |
| put it back | a mail: back. No mail of a gap |
| shut west down for the night | no mail |
| `systemctl stop unheaded-audit-sender` on west, for eleven minutes | a mail: silent, "stopped on a host that stays up" |

## 6. Orion

First, on orion, limit west's tunnel login to the tunnel. In `authorized_keys`, before that key: `restrict,port-forwarding,permitlisten="localhost:PORT",command="/usr/sbin/nologin"` with the tunnel's own port. `restrict` alone still runs commands. The tunnel's own command on west needs `-N`. Try the tunnel, then `ssh orion` and `ssh orion id` from west: neither may give anything.

Then steps 2 and 4 again, with `"streams": ["west/zhen"]`, a key of its own and a login at the relay of its own. Its address and `orion.crt` go into `zhen` in west's `sender.json`; restart the sender.

What a person asks Zhen is not in it yet (the plan, "What was asked of Zhen").

## 7. Compare the two, once a month

On orion: `audit-receiver heads --data /var/lib/audit-receiver/data > heads.jsonl`. Carry the file to the box:

```
# audit-receiver verify --data /var/lib/audit-receiver/data --heads heads.jsonl
```

Exit 0 and `"breaks": []`: every line orion was told of is on the box with the same hash, and the chain between them is whole. After west's spool was put back from a copy, the lines orion was told of in the old life are named; the mail "new life" said so on that day.

## 8. When the disk fills

The program deletes nothing. It mails at 80 %, and at the last gigabyte it takes no more and says so; west keeps what waits. To make room: copy the oldest files to another disk, then `chattr -i` and `rm` them. `verify` then reports that the first lines are missing, which is so.

## 9. If the box's key is lost or the box was stolen

Make a new box with a new key. On west replace `box.crt`, restart the sender. The new box begins in the middle of the stream: one mail of a gap. Every line that only the old box had is gone, but for what orion holds and the last `keep_bytes` on west.
