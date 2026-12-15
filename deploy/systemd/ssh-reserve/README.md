# Memory kept for a login over ssh

Drop-ins that keep a little memory from being reclaimed, so that a person can
log in while something else eats the rest. On 2026-12-15 west swapped for ten
minutes and sshd timed out before it had asked for a password.

| Unit | `MemoryMin` | Why |
|---|---|---|
| `ssh.service` | 64M | sshd and the connections that have not logged in yet (about 4 MB each) |
| `systemd-logind.service`, `dbus.service` | 16M each | a login asks them for its session |
| `system.slice` | 96M | the sum of the three above |
| `session-.scope` | 32M | every login session: the shell |
| `user-1000.slice`, `user.slice` | 96M | three such sessions; 1000 is the operator's uid on west |

A reservation counts only as far as every slice above it has one too: west's
cgroup2 is mounted without `memory_recursiveprot`. It is not a limit, and
nothing is set aside while it is not used. It does not help with a full
process table (`TasksMax`) or a disk that does not answer.

Install, as root, from the repository (nothing restarts):

```
for d in deploy/systemd/ssh-reserve/*.d; do
  install -D -m 0644 "$d/60-ssh-reserve.conf" "/etc/systemd/system/$(basename "$d")/60-ssh-reserve.conf"
done
systemctl daemon-reload
systemctl show -p MemoryMin ssh.service system.slice user-1000.slice
```

Undo: remove the seven files, `systemctl daemon-reload`.
