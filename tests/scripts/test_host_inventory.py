# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""scripts/monitoring/host-inventory.sh names the unit files, listeners and
tunnel programs a host's two lists do not state (S-POSTERN-GATE Phase 7). It
runs here on a fixture tree (ROOT=) with a stand-in for ss; the lists the
repository ships are read as they are."""
import os
import pathlib
import re
import subprocess
import time

import pytest

REPO = pathlib.Path(__file__).resolve().parents[2]
SCRIPT = pathlib.Path(os.environ.get("HOST_INVENTORY_UNDER_TEST", REPO / "scripts/monitoring/host-inventory.sh"))
LISTS = REPO / "deploy/host-settings"
UNIT, LISTENER = "unheaded_host_unit_unexpected", "unheaded_host_listener_unexpected"
TUNNEL, DYNAMIC = "unheaded_host_tunnel_seen", "unheaded_host_listener_dynamic"
LAST = "unheaded_host_inventory_last_run_timestamp_seconds"
SESSION = "/user.slice/user-1000.slice/session-6.scope"
TOKEN = "notarealtoken" * 14  # nosec B105 - no token: a long argument that must reach no label


class Host:
    def __init__(self, tmp):
        self.tmp, self.root, self.out = tmp, tmp / "root", tmp / "textfile"
        self.etc = self.root / "etc/systemd/system"
        self.etc.mkdir(parents=True)
        (self.root / "proc/sys/net/ipv4").mkdir(parents=True)
        (self.root / "proc/sys/net/ipv4/ip_local_port_range").write_text("32768\t60999\n")
        self.out.mkdir()
        self.bin = tmp / "bin"
        self.bin.mkdir()
        self.units, self.listeners = tmp / "units.txt", tmp / "listeners.txt"
        self.units.write_text("# a comment\nlisted.service\t-\tstated\n")
        self.listeners.write_text("tcp\tloopback\t5432\tthe Well\ntcp\tany\t7375\tsshd\n")
        self.ss("tcp LISTEN 0 128 127.0.0.1:5432 0.0.0.0:*")
        self.pid = 100
        self.process("systemd", ["/sbin/init"], "/init.scope", pid=1)

    def ss(self, *lines, code=0):
        (self.tmp / "ss.out").write_text("".join(ln + "\n" for ln in lines))
        f = self.bin / "ss"
        f.write_text(f'#!/bin/sh\necho "$*" >"{self.tmp}/ss.args"\ncat "{self.tmp}/ss.out"\nexit {code}\n')
        f.chmod(0o755)

    def process(self, comm, args, cgroup=SESSION, pid=None):
        self.pid += 1
        d = self.root / "proc" / str(pid or self.pid)
        d.mkdir()
        (d / "comm").write_text(comm[:15] + "\n")
        (d / "cmdline").write_bytes(b"".join(a.encode() + b"\0" for a in args))
        (d / "cgroup").write_text(f"0::{cgroup}\n")
        return d

    def call(self, **env):
        base = {k: v for k, v in os.environ.items() if not k.startswith("HOST_")}
        return subprocess.run(["bash", str(SCRIPT), str(self.units), str(self.listeners), str(self.out)], capture_output=True, text=True,
                              check=False, timeout=60, env={**base, "PATH": f"{self.bin}:{os.environ['PATH']}", "ROOT": str(self.root), **env})

    def read(self):
        return dict(ln.rsplit(" ", 1) for ln in (self.out / "host_inventory.prom").read_text().splitlines() if not ln.startswith("#"))

    def run(self, **env):
        p = self.call(**env)
        assert p.returncode == 0, p.stdout + p.stderr
        return self.read()

    def tunnels(self, **env):
        return {re.search(r'name="([^"]*)"', k)[1]: int(v) for k, v in self.run(**env).items() if k.startswith(TUNNEL)}


@pytest.fixture
def host(tmp_path):
    return Host(tmp_path)


def named(m, series):
    return sorted(k for k in m if k.startswith(series + "{"))


# --- units -------------------------------------------------------------------

def test_a_unit_not_on_the_list_is_named_and_a_listed_one_is_not(host):
    for n in ("listed.service", "cloudflared.service", "cloudflared-update.timer"):
        (host.etc / n).write_text("[Unit]\n")
    (host.etc / "alias.service").symlink_to("/usr/lib/systemd/system/x.service")
    before = int(time.time())
    m = host.run()
    assert named(m, UNIT) == [f'{UNIT}{{unit="{n}"}}' for n in ("alias.service", "cloudflared-update.timer", "cloudflared.service")]
    assert before <= int(m[LAST]) <= time.time()
    assert (host.out / "host_inventory.prom").stat().st_mode & 0o777 == 0o644


def test_a_drop_in_is_named_and_an_enabling_link_is_not(host):
    (host.etc / "listed.service").write_text("")
    for d, f in (("listed.service.d", "evil.conf"), ("listed.service.d", "note.txt"), ("multi-user.target.wants", "listed.service")):
        (host.etc / d).mkdir(exist_ok=True)
        (host.etc / d / f).write_text("")
    assert named(host.run(), UNIT) == [f'{UNIT}{{unit="listed.service.d/evil.conf"}}']


def test_every_directory_units_are_loaded_from_is_read(host):
    for d in ("run/systemd/system", "usr/local/lib/systemd/system"):
        (host.root / d).mkdir(parents=True)
        (host.root / d / f"{d.split('/')[0]}.service").write_text("")
    assert named(host.run(), UNIT) == [f'{UNIT}{{unit="run.service"}}', f'{UNIT}{{unit="usr.service"}}']


def test_a_pattern_states_what_it_matches_and_stops_at_a_slash(host):
    host.units.write_text("snap-core*\t-\tsnapd makes one a revision\n")
    (host.etc / "snap-core22-1.mount").write_text("")
    (host.etc / "snap-evil-1.mount").write_text("")
    (host.etc / "snap-core22-1.mount.d").mkdir()
    (host.etc / "snap-core22-1.mount.d/x.conf").write_text("")
    assert named(host.run(), UNIT) == [f'{UNIT}{{unit="snap-core22-1.mount.d/x.conf"}}', f'{UNIT}{{unit="snap-evil-1.mount"}}']


def test_a_name_that_could_break_a_label_is_made_harmless(host):
    (host.etc / 'a"} 1\nforged 2.service').write_text("")
    m = host.run()
    assert "forged" not in m
    assert named(m, UNIT) and all(re.fullmatch(r'[A-Za-z0-9@:._/-]+', re.search('unit="(.*)"', k)[1]) for k in named(m, UNIT))


def test_past_the_limit_the_rest_is_counted(host):
    for i in range(7):
        (host.etc / f"u{i}.service").write_text("")
    m = host.run(HOST_INVENTORY_MAX="3")
    assert len(named(m, UNIT)) == 3 and m['unheaded_host_inventory_left_out{kind="unit"}'] == "4"


# --- listeners ---------------------------------------------------------------

def test_listeners(host):
    host.ss("tcp LISTEN 0 128 127.0.0.1:5432 0.0.0.0:*",
            "tcp LISTEN 0 128 127.0.0.1:20241 0.0.0.0:*",  # the tunnel client's own metrics port
            "tcp LISTEN 0 128 [::]:7375 [::]:*",
            "tcp LISTEN 0 128 127.0.0.1:7375 0.0.0.0:*",
            "udp UNCONN 0 0 0.0.0.0%lxdbr0:67 0.0.0.0:*",
            "udp UNCONN 0 0 [fe80::1]%wlp1:546 [::]:*",
            "tcp LISTEN 0 128 *:9100 *:*")
    m = host.run()
    assert named(m, LISTENER) == sorted(f'{LISTENER}{{proto="{p}",port="{n}",reach="{r}"}}' for p, n, r in (
        ("tcp", "20241", "loopback"), ("udp", "67", "host"), ("udp", "546", "host"), ("tcp", "9100", "any")))
    args = (host.tmp / "ss.args").read_text().split()
    assert args == ["-Hltnu"]  # no -p: whose socket it is takes a privilege


def test_a_listed_port_on_a_wider_reach_is_named(host):
    host.ss("tcp LISTEN 0 128 192.0.2.7:5432 0.0.0.0:*", "tcp LISTEN 0 128 0.0.0.0:5432 0.0.0.0:*")
    assert named(host.run(), LISTENER) == [f'{LISTENER}{{proto="tcp",port="5432",reach="{r}"}}' for r in ("any", "host")]


def test_dynamic_ports_are_counted_but_a_tcp_one_others_reach_is_named(host):
    host.ss("tcp LISTEN 0 128 127.0.0.1:40257 0.0.0.0:*", "tcp LISTEN 0 128 [::1]:40258 [::]:*",
            "udp UNCONN 0 0 [2001:db8::1]:52378 [::]:*", "udp UNCONN 0 0 0.0.0.0:45000 0.0.0.0:*",
            "tcp LISTEN 0 128 0.0.0.0:41000 0.0.0.0:*")
    m = host.run()
    assert named(m, LISTENER) == [f'{LISTENER}{{proto="tcp",port="41000",reach="any"}}']
    assert {k: v for k, v in m.items() if k.startswith(DYNAMIC)} == {
        f'{DYNAMIC}{{proto="tcp",reach="loopback"}}': "2", f'{DYNAMIC}{{proto="udp",reach="loopback"}}': "0",
        f'{DYNAMIC}{{proto="udp",reach="host"}}': "1", f'{DYNAMIC}{{proto="udp",reach="any"}}': "1"}


# --- tunnels -----------------------------------------------------------------

def test_a_reverse_tunnel_in_a_session_is_named_without_its_arguments(host):
    host.process("ssh", ["ssh", "-NT", "-R", "2222:localhost:22", "somebody@host.invalid"])
    assert host.tunnels() == {"ssh-reverse": 1}
    text = (host.out / "host_inventory.prom").read_text()
    assert "2222" not in text and "host.invalid" not in text


def test_a_token_in_an_argument_reaches_no_label(host):
    host.process("cloudflared", ["/usr/bin/cloudflared", "tunnel", "run", "--token", TOKEN], "/system.slice/cloudflared.service")
    assert host.tunnels() == {"cloudflared": 1}
    assert TOKEN[:12] not in (host.out / "host_inventory.prom").read_text()


@pytest.mark.parametrize("args,want", [
    (["ssh", "-fNTR", "1:h:2", "h"], "ssh-reverse"),
    (["ssh", "-R1:h:2", "h"], "ssh-reverse"),
    (["ssh", "h", "-R", "1:h:2"], "ssh-reverse"),
    (["ssh", "-oRemoteForward=1 h:2", "h"], "ssh-reverse"),
    (["ssh", "-o", "remoteforward 1 h:2", "h"], "ssh-reverse"),
    (["/usr/bin/ssh", "-D", "1080", "h"], "ssh-dynamic"),
    (["ssh", "-w", "0:0", "h"], "ssh-tun"),
    (["ssh", "-o", "Tunnel=no", "h"], None),
    (["ssh", "-L", "1:h:2", "h"], None),
    (["ssh", "-p", "22", "h", "grep", "-R", "x"], None),   # the remote command's own flag
    (["ssh", "-i", "-R", "h"], None),                      # -i takes the next word, whatever it is
    (["ssh", "h"], None),
])
def test_what_an_ssh_command_line_asks_for(host, args, want):
    host.process("ssh", args)
    assert host.tunnels() == ({want: 1} if want else {})


def test_only_the_name_of_the_program_counts(host):
    host.process("vim", ["vim", "cloudflared"])
    host.process("grep", ["grep", "ngrok", "/var/log/syslog"])
    host.process("sshd", ["sshd: govan [priv]"])
    host.process("ssh-agent", ["/usr/bin/ssh-agent", "-D"])
    host.process("kworker/0:1", [], "/")
    assert host.tunnels() == {}


def test_a_program_that_renamed_one_of_its_two_names_is_seen(host):
    host.process("kworker", ["/tmp/ngrok", "http", "80"])
    host.process("cloudflared", ["nothing"])
    assert host.tunnels() == {"cloudflared": 1, "ngrok": 1}


def test_the_names_are_a_setting(host):
    host.process("my-very-long-tunnel", ["x"])
    assert host.tunnels(HOST_TUNNEL_NAMES="my-very-long-tunnel") == {"my-very-long-tunnel": 1}
    assert host.tunnels() == {}


STATED = "home-tunnel.service\tssh-reverse\tthe standing tunnel\n"
REVERSE = ["ssh", "-NT", "-R", "2222:localhost:22", "h"]


def test_the_stated_unit_may_run_one(host):
    host.units.write_text(STATED)
    host.process("ssh", REVERSE, "/system.slice/home-tunnel.service")
    assert host.tunnels() == {}
    host.process("ssh", REVERSE, "/system.slice/home-tunnel.service")
    assert host.tunnels() == {"ssh-reverse": 1}, "a second one beside it"


@pytest.mark.parametrize("cgroup", [
    SESSION,
    "/system.slice/home-tunne1.service",
    "/system.slice/evil.service/home-tunnel.service",
    "/user.slice/user-1000.slice/user@1000.service/app.slice/home-tunnel.service",
    "/lxc.payload.web/system.slice/home-tunnel.service",
    "/system.slice/docker-0123456789ab.scope/system.slice/home-tunnel.service",
    "/user.slice/user-1000.slice/session-6.scope/home-tunnel.service",
])
def test_a_look_alike_is_not_the_stated_unit(host, cgroup):
    host.units.write_text(STATED)
    host.process("ssh", REVERSE, cgroup)
    assert host.tunnels() == {"ssh-reverse": 1}


def test_a_listed_unit_is_not_free_to_run_a_tunnel(host):
    """Only the tunnels column states one: a listed service that was broken
    into and runs a tunnel is seen."""
    host.process("cloudflared", ["cloudflared"], "/system.slice/listed.service")
    host.units.write_text(STATED + "listed.service\t-\tstated\n")
    host.process("ssh", ["ssh", "-D", "1080", "h"], "/system.slice/home-tunnel.service")
    assert host.tunnels() == {"cloudflared": 1, "ssh-dynamic": 1}


def test_a_users_unit_is_stated_with_its_account(host):
    host.units.write_text("user@1000.service/home-tunnel.service\tssh-reverse\tthe standing tunnel\n")
    d = host.process("ssh", REVERSE, "/user.slice/user-1000.slice/user@1000.service/app.slice/home-tunnel.service")
    assert host.tunnels() == {}
    (d / "cgroup").write_text("0::/user.slice/user-1001.slice/user@1001.service/app.slice/home-tunnel.service\n")
    assert host.tunnels() == {"ssh-reverse": 1}


# --- blind is not clean ------------------------------------------------------

def blind(host, **env):
    assert host.call().returncode == 0
    old = (host.out / "host_inventory.prom").read_bytes()
    yield
    p = host.call(**env)
    assert p.returncode != 0 and "host-inventory: " in p.stderr, p.stderr
    assert (host.out / "host_inventory.prom").read_bytes() == old
    assert [f.name for f in host.out.iterdir()] == ["host_inventory.prom"]
    yield


@pytest.mark.parametrize("break_it", [
    lambda h: h.units.unlink(),
    lambda h: h.listeners.unlink(),
    lambda h: h.units.write_text("no-reason.service\t-\n"),
    lambda h: h.units.write_text("spaces.service - why\n"),
    lambda h: h.units.write_text("*.service\tssh-reverse\ta pattern may state no tunnel\n"),
    lambda h: h.units.write_text("x.service\tssh-revers\ta slip\n"),
    lambda h: h.listeners.write_text("tcp\teverywhere\t1\twhy\n"),
    lambda h: h.listeners.write_text("tcp\tany\t1\n"),
    lambda h: h.ss("tcp LISTEN 0 128 127.0.0.1:5432 0.0.0.0:*", code=1),
    lambda h: h.ss(),
    lambda h: h.ss("garbage"),
    lambda h: (h.root / "proc/1/comm").unlink(),
    lambda h: (h.root / "proc/sys/net/ipv4/ip_local_port_range").unlink(),
    lambda h: h.etc.rename(h.tmp / "gone"),
])
def test_what_cannot_be_read_fails_and_keeps_the_old_file(host, break_it):
    step = blind(host)
    next(step)
    break_it(host)
    next(step)


@pytest.mark.parametrize("env", [{"HOST_TUNNEL_NAMES": "a;b"}, {"HOST_INVENTORY_MAX": "0"}, {"HOST_UNIT_DIRS": "/etc/$x"}])
def test_a_bad_setting_is_refused(host, env):
    p = host.call(**env)
    assert p.returncode == 2 and next(iter(env)) in p.stderr


# --- the lists the repository ships -------------------------------------------

@pytest.mark.parametrize("name", ["west", "east"])
def test_the_shipped_lists_are_read(host, name):
    host.units, host.listeners = LISTS / f"{name}-units.txt", LISTS / f"{name}-listeners.txt"
    host.run()


def test_no_shipped_list_states_the_left_over_tunnel_client():
    for f in LISTS.glob("*-units.txt"):
        rows = [ln for ln in f.read_text().splitlines() if ln and not ln.startswith("#")]
        assert not [r for r in rows if "cloudflared" in r]
        assert not [r for r in rows if r.split("\t")[0] in ("*", "*.service")]


def test_what_was_left_on_west_is_named_by_wests_own_list(host):
    host.units, host.listeners = LISTS / "west-units.txt", LISTS / "west-listeners.txt"
    left = ("cloudflared-update.service", "cloudflared-update.timer", "cloudflared.service")
    for n in (*left, "huginn.service"):
        (host.etc / n).write_text("")
    host.ss("tcp LISTEN 0 128 127.0.0.1:20241 0.0.0.0:*")
    m = host.run()
    assert named(m, UNIT) == sorted(f'{UNIT}{{unit="{n}"}}' for n in left)
    assert named(m, LISTENER) == [f'{LISTENER}{{proto="tcp",port="20241",reach="loopback"}}']
