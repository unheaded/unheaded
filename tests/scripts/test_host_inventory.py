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
import threading
import time

import pytest

REPO = pathlib.Path(__file__).resolve().parents[2]
SCRIPT = pathlib.Path(os.environ.get("HOST_INVENTORY_UNDER_TEST", REPO / "scripts/monitoring/host-inventory.sh"))
LISTS = REPO / "deploy/host-settings"
UNIT, LISTENER = "unheaded_host_unit_unexpected", "unheaded_host_listener_unexpected"
TUNNEL, DYNAMIC = "unheaded_host_tunnel_seen", "unheaded_host_listener_dynamic"
LAST = "unheaded_host_inventory_last_run_timestamp_seconds"
OK, LEFT = "unheaded_host_inventory_part_ok", "unheaded_host_inventory_left_out"
QUICK = 5.0  # seconds; the unit runs every minute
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

    def process(self, comm, args, cgroup=SESSION, pid=None, start=None, state="S", threads=1):
        self.pid += 1
        d = self.root / "proc" / str(pid or self.pid)
        d.mkdir()
        (d / "comm").write_text(comm[:15] + "\n")
        (d / "cmdline").write_bytes(b"".join(a.encode() + b"\0" for a in args))
        (d / "cgroup").write_text(f"0::{cgroup}\n")
        n = int(d.name)
        # proc_pid_stat(5): the name may hold ") S 1", the start is field 22.
        (d / "stat").write_text(f"{n} ({comm[:15]}) {state} 1 " + "0 " * 15 + f"{threads} 0 {start or n * 10} {0 if state == "Z" else 9000} 0\n")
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
        """How many processes of each name are told: one series for each."""
        out = {}
        for k, v in self.run(**env).items():
            if k.startswith(TUNNEL):
                name, process = re.fullmatch(TUNNEL + r'\{name="([^"]*)",process="([^"]*)"\}', k).groups()
                assert v == "1" or name in ("past-the-limit", "not-looked-at"), k
                assert re.fullmatch(r"[0-9]+-[0-9]+" + "(-[0-9a-f]{12})" * (name == "past-the-limit"), process), k
                out[name] = out.get(name, 0) + 1
        return out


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


def test_a_linked_drop_in_directory_is_named(host):
    (host.tmp / "elsewhere").mkdir()
    (host.tmp / "elsewhere/x.conf").write_text("[Service]\n")
    (host.etc / "listed.service.d").symlink_to(host.tmp / "elsewhere")
    assert named(host.run(), UNIT) == [f'{UNIT}{{unit="listed.service.d"}}']


def test_two_long_names_that_are_cut_make_one_series(host):
    for c in "ab":
        (host.etc / ("u" * 140 + c + ".service")).write_text("")
    text = host.run() and (host.out / "host_inventory.prom").read_text().splitlines()
    assert len([ln for ln in text if ln.startswith(UNIT + "{")]) == 1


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
    host.process("kworker", ["/opt/ngrok", "http", "80"])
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

@pytest.mark.parametrize("part,break_it", [
    ("units", lambda h: h.units.unlink()),
    ("units", lambda h: h.units.write_text("no-reason.service\t-\n")),
    ("units", lambda h: h.units.write_text("spaces.service - why\n")),
    ("units", lambda h: h.units.write_text("*.service\tssh-reverse\ta pattern may state no tunnel\n")),
    ("units", lambda h: h.units.write_text("x.service\tssh-revers\ta slip\n")),
    ("units", lambda h: h.etc.rename(h.tmp / "gone")),
    ("listeners", lambda h: h.listeners.unlink()),
    ("listeners", lambda h: h.listeners.write_text("tcp\teverywhere\t1\twhy\n")),
    ("listeners", lambda h: h.listeners.write_text("tcp\tany\t1\n")),
    ("listeners", lambda h: h.ss("tcp LISTEN 0 128 127.0.0.1:5432 0.0.0.0:*", code=1)),
    ("listeners", lambda h: h.ss()),
    ("listeners", lambda h: h.ss("garbage")),
    ("listeners", lambda h: h.ss("tcp LISTEN 0 128 127.0.0.1:5432 0.0.0.0:*", "tcp LISTEN 0 128 127.0.0.1:what 0.0.0.0:*")),
    ("listeners", lambda h: (h.root / "proc/sys/net/ipv4/ip_local_port_range").unlink()),
    ("tunnels", lambda h: (h.root / "proc/1/comm").unlink()),
])
def test_a_part_that_cannot_be_read_says_so_and_the_others_are_written(host, part, break_it):
    """Review F1: what is known reaches the file, above all a tunnel."""
    (host.etc / "evil.service").write_text("")
    host.ss("tcp LISTEN 0 128 127.0.0.1:20241 0.0.0.0:*")
    host.process("cloudflared", ["cloudflared"])
    break_it(host)
    p = host.call()
    assert p.returncode == 1 and "host-inventory: " in p.stderr, p.stderr
    m = host.read()
    assert {k: v for k, v in m.items() if k.startswith(OK)} == {f'{OK}{{part="{x}"}}': "01"[x != part] for x in ("tunnels", "units", "listeners")}
    assert len([k for k in m if k.startswith(TUNNEL)]) == 1
    assert bool(named(m, UNIT)) == (part != "units") and bool(named(m, LISTENER)) == (part != "listeners")
    assert LAST in m and [f.name for f in host.out.iterdir()] == ["host_inventory.prom"]


def test_with_no_units_list_no_tunnel_is_stated(host):
    host.units.write_text(STATED + "a line that does not read\n")
    host.process("ssh", REVERSE, "/system.slice/home-tunnel.service")
    assert host.call().returncode == 1
    assert [k for k in host.read() if k.startswith(TUNNEL)]


def test_when_all_parts_read_they_say_so(host):
    m = host.run()
    assert [m[f'{OK}{{part="{x}"}}'] for x in ("tunnels", "units", "listeners")] == ["1"] * 3
    assert {k: v for k, v in m.items() if k.startswith(LEFT)} == {f'{LEFT}{{kind="{x}"}}': "0" for x in ("tunnel", "unit", "listener", "socket", "process")}


# --- what a local account can do to it (review F1, F2, F3) ---------------------

def quick(host, **env):
    t = time.monotonic()
    m = host.run(**env)
    took = time.monotonic() - t
    assert took < QUICK, f"{took:.1f} s"
    return m


@pytest.mark.parametrize("args", [
    ["ssh", "-" + "v" * 131000, "h"],
    ["ssh"] + ["-" + "v" * 131000] * 8 + ["-R", "1:h:2", "h"],
    ["ssh", "-o", "ProxyCommand=" + "x" * 131000, "h"],
    ["ssh"] + ["-v"] * 100000 + ["-R", "1:h:2", "h"],
    ["ssh"] + [""] * 1 + ["-v"] * 5000 + ["h"],
    ["ssh", "-" + "v" * 65 + "R", "1:h:2", "h"],
    ["ssh"] + ["-v"] * 300 + ["h"],  # few bytes, too many
    ["ssh"] + ["-oUser=" + "x" * 1000] * 10 + ["h"],  # few, too many bytes
])
def test_an_ssh_too_long_to_read_is_a_tunnel_and_costs_nothing(host, args):
    host.process("ssh", args)
    host.process("cloudflared", ["cloudflared"])
    quick(host)
    assert host.tunnels() == {"ssh-unread": 1, "cloudflared": 1}


def test_a_long_remote_command_is_no_tunnel(host):
    host.process("ssh", ["ssh", "h", "x" * 100000, "-R"])
    assert host.tunnels() == {}


def test_an_ssh_that_shows_no_arguments_is_a_tunnel_unless_it_has_ended(host):
    host.process("ssh", [])
    host.process("ssh", [], state="Z")
    assert host.tunnels() == {"ssh-unread": 1}


def test_a_master_that_took_a_title_is_a_tunnel(host):
    """With ControlPersist ssh writes a title over its arguments: what it forwards is not to be read."""
    host.process("ssh", ["ssh: /home/x/.ssh/cm-h [mux]"])
    assert host.tunnels() == {"ssh-unread": 1}


def test_thousands_of_processes_and_of_sockets(host):
    for i in range(3000):
        host.process("sleep", ["sleep", "x" * 2000])
    for i in range(1000):
        host.process("ssh", ["ssh", "-" + "v" * 5000, "h"])
    host.ss(*[f"tcp LISTEN 0 1 127.0.{i >> 14}.1:{33000 + (i & 16383)} 0.0.0.0:*" for i in range(19000)])
    m = quick(host, HOST_TUNNELS_MAX="20")
    assert len([k for k in m if k.startswith(TUNNEL)]) == 21 and m[f'{LEFT}{{kind="tunnel"}}'] == "980"


def test_too_many_sockets_is_said(host):
    host.ss(*[f"tcp LISTEN 0 1 127.0.0.1:{1000 + i} 0.0.0.0:*" for i in range(50)])
    m = host.run(HOST_SOCKETS_MAX="10")  # exit 0: no account can fail the unit
    assert m[f'{OK}{{part="listeners"}}'] == "0" and m[f'{LEFT}{{kind="socket"}}'] == "1"
    assert len(named(m, LISTENER)) == 10


def test_an_ss_that_hangs_costs_its_own_part_only(host):
    (host.bin / "ss").write_text("#!/bin/sh\nexec sleep 50\n")
    host.process("cloudflared", ["cloudflared"])
    t = time.monotonic()
    p = host.call(HOST_INVENTORY_SECONDS="1")
    assert time.monotonic() - t < QUICK
    m = host.read()
    assert p.returncode == 1 and m[f'{OK}{{part="listeners"}}'] == "0" and [k for k in m if k.startswith(TUNNEL)]


QUIET = ["ssh", "-o", "X" + "y" * 900, "h"]  # the dearest ssh that is no finding


@pytest.mark.parametrize("n,seconds,late,pid", [(2000, 10, False, 7), (10000, 10, None, 7), (4000, 1, True, 99999)])
def test_a_flood_of_ssh_hides_no_new_tunnel(host, n, seconds, late, pid):
    """Review S2: the newest are looked at first. Pid 7: the numbers have come round."""
    for i in range(n):
        host.process("ssh", QUIET, pid=20000 + i, start=1000 + i)
    host.process("ssh", REVERSE, pid=pid, start=10**6)
    m = host.run(HOST_INVENTORY_SECONDS=str(seconds))
    assert f'{TUNNEL}{{name="ssh-reverse",process="{pid}-1000000"}}' in m
    blind = [k for k in m if k.startswith(f'{TUNNEL}{{name="not-looked-at"')]
    assert late is None or bool(blind) == late
    assert m[f'{OK}{{part="tunnels"}}'] == "01"[not blind] and (int(m[f'{LEFT}{{kind="process"}}']) > 0) == bool(blind)


def test_not_looked_at_is_told_again_each_hour(host):
    """What starts while it lasts is told within the hour: the label holds the hour."""
    for _ in range(4000):
        host.process("ssh", QUIET)
    before = int(time.time()) // 3600
    m = host.run(HOST_INVENTORY_SECONDS="1")
    after = int(time.time()) // 3600
    (k,) = [k for k in m if "not-looked-at" in k]
    assert k in [f'{TUNNEL}{{name="not-looked-at",process="0-{h}"}}' for h in (before, after)]
    assert m[k] == m[f'{LEFT}{{kind="process"}}'] != "0"


def slow(d, seconds=0.0, ends=False):
    """The process's command line is a pipe: whoever opens it waits seconds.
    ends: the process is over by then."""
    (d / "cmdline").unlink()
    os.mkfifo(d / "cmdline")

    def feed():
        with open(d / "cmdline", "wb") as f:  # waits for the reader
            time.sleep(seconds)
            if ends:
                (d / "stat").write_text((d / "stat").read_text().replace(" S ", " Z ", 1))
            else:
                f.write(b"ssh\0h\0")
    threading.Thread(target=feed, daemon=True).start()


def test_the_ssh_left_when_the_time_is_up_are_counted(host):
    for i in range(130):
        host.process("ssh", QUIET, start=1000 + i)
    slow(host.process("ssh", [], start=10**6), 2.5)
    m = host.run(HOST_INVENTORY_SECONDS="2")
    assert m[f'{LEFT}{{kind="process"}}'] == "31" and m[f'{OK}{{part="tunnels"}}'] == "0"


def test_only_a_unit_stated_for_a_tunnel_goes_before_the_newest(host):
    host.units.write_text(STATED)
    for i in range(130):
        host.process("ssh", QUIET, "/system.slice/other.service", start=1000 + i)
    slow(host.process("ssh", [], "/system.slice/other.service", start=5000), 2.5)
    host.process("ssh", REVERSE, pid=9000, start=10**6)
    assert f'{TUNNEL}{{name="ssh-reverse",process="9000-1000000"}}' in host.run(HOST_INVENTORY_SECONDS="2")


def test_an_ssh_that_ends_while_it_is_read_is_no_tunnel(host):
    slow(host.process("ssh", []), ends=True)
    assert host.tunnels() == {}


@pytest.mark.parametrize("length", range(1010, 1020))
def test_options_that_just_fill_the_bounds_hide_nothing(host, length):
    """1,024 bytes of one ssh are read, "ssh" and "-o" among them."""
    host.process("ssh", ["ssh", "-o", "X" + "y" * (length - 1), "-R", "1:h:2", "h"])
    assert list(host.tunnels()) in (["ssh-unread"], ["ssh-reverse"])


@pytest.mark.parametrize("flood", [["-oSetEnv=A=", "x"], ["-", "v"]])
def test_options_after_the_host_that_just_fill_the_bounds_hide_nothing(host, flood):
    """Review R1: with no byte left the next option passed for the remote command."""
    head = ["ssh", "h"]
    used = sum(len(a) + 1 for a in head)
    first, fill = flood
    for total in range(1000, 1041):
        args, left = list(head), total - used
        while left:
            size = min(left, 61) if fill == "v" else left  # one cluster of flags is read to 64
            size -= left - size == 1 or left - size == 2  # the rest must hold "-v" and its end
            args.append((first + fill * size)[:size - 1])
            left -= size
        assert sum(len(a) + 1 for a in args) == total
        host.process("ssh", [*args, "-NTR", "2222:localhost:22"])
    told = host.tunnels(HOST_TUNNELS_MAX="50")
    assert sum(told.values()) == 41 and set(told) <= {"ssh-reverse", "ssh-unread"}, told


@pytest.mark.parametrize("standing", [20, 21, 40])
def test_a_process_older_than_the_decoys_that_becomes_a_tunnel(host, standing):
    """Review R2: a start survives exec, so the newest are not all that is new."""
    d = host.process("bash", ["bash"], pid=50, start=10)
    for i in range(standing):
        host.process("ngrok", ["ngrok"], pid=500 + i)
    before = set(tunnel_keys(host.run()))
    assert set(tunnel_keys(host.run())) == before, "nothing changed"
    (d / "comm").write_text("ssh\n")
    (d / "cmdline").write_bytes(b"\0".join(a.encode() for a in REVERSE) + b"\0")
    assert set(tunnel_keys(host.run())) - before


def test_other_processes_do_not_use_up_the_time(host):
    for i in range(10000):
        host.process("sleep", ["x" * 5000, "1"], pid=20000 + i)
    host.process("ssh", REVERSE, pid=7)
    m = host.run()
    assert f'{TUNNEL}{{name="ssh-reverse",process="7-70"}}' in m and m[f'{OK}{{part="tunnels"}}'] == "1"


def test_the_stated_tunnel_is_looked_at_before_a_flood(host):
    """Else a second one in its unit would pass for the stated one."""
    host.units.write_text(STATED)
    host.process("ssh", REVERSE, "/system.slice/home-tunnel.service", pid=99998, start=5)
    host.process("ssh", REVERSE, "/system.slice/home-tunnel.service", pid=99999, start=10**6)
    for i in range(4000):
        host.process("ssh", QUIET, pid=20000 + i, start=1000 + i)
    keys = [k for k in host.run(HOST_INVENTORY_SECONDS="1") if k.startswith(TUNNEL)]
    assert keys[0] == f'{TUNNEL}{{name="ssh-reverse",process="99999-1000000"}}' and "not-looked-at" in keys[1] and len(keys) == 2


def test_a_process_whose_first_thread_has_ended_is_looked_at(host):
    host.process("cloudflared", [], state="Z", threads=9)
    host.process("ssh", [], state="Z", threads=2)
    host.process("cloudflared", [], state="Z")
    assert host.tunnels() == {"cloudflared": 1, "ssh-unread": 1}


def test_the_limits_of_a_run_fit_in_the_units_time():
    unit = (REPO / "deploy/systemd/unheaded-host-inventory.service").read_text()
    text = SCRIPT.read_text()
    most = int(re.search(r'"\$seconds" -le ([0-9]+)', text)[1])
    assert text.count('"$seconds"') - 2 == 2  # the check and its line apart: ss, and find once for all directories
    assert 3 * most + 10 < int(re.search(r"^TimeoutStartSec=([0-9]+)s$", unit, re.MULTILINE)[1])


def test_a_full_file_is_whole_under_huginns_limit(host):
    """Huginn cuts a file at 64 KiB; what matters most comes first."""
    for i in range(60):
        host.process("cloudflared", ["cloudflared"], start=10**11 + i)
    for i in range(201):
        (host.etc / (f"{i:03}" + "u" * 140 + ".service")).write_text("")
    host.ss(*[f"tcp LISTEN 0 1 192.0.2.1:{10000 + i} 0.0.0.0:*" for i in range(201)])
    host.run(HOST_TUNNELS_MAX="50", HOST_INVENTORY_MAX="200", HOST_TUNNEL_NAMES="cloudflared " + "x" * 32)
    f = host.out / "host_inventory.prom"
    assert f.stat().st_size < 64 << 10
    order = [f.read_text().index(f"\n{x}{{") for x in (TUNNEL, OK, LISTENER, UNIT)]
    assert order == sorted(order)


def test_each_process_is_a_series_named_by_its_start(host):
    host.process("ssh", REVERSE, pid=500, start=9000)
    host.process("ssh", REVERSE, pid=501, start=9000)
    host.process("x) S 1 0 0 (y", ["ngrok"], pid=502, start=9100)
    assert sorted(k for k in host.run() if k.startswith(TUNNEL)) == [
        f'{TUNNEL}{{name="ngrok",process="502-9100"}}',
        f'{TUNNEL}{{name="ssh-reverse",process="500-9000"}}', f'{TUNNEL}{{name="ssh-reverse",process="501-9000"}}']


def tunnel_keys(m):
    return [k for k in m if k.startswith(TUNNEL)]


def past(m, newest):
    """The past-the-limit series, whose process is the newest left out and a checksum of all."""
    (k,) = [k for k in m if '"past-the-limit"' in k]
    assert re.fullmatch(re.escape(f'{TUNNEL}{{name="past-the-limit",process="{newest}-') + '[0-9a-f]{12}"}', k), k
    return k


def test_past_the_limit_the_newest_are_named_and_the_newest_left_out_too(host):
    for i in range(5):
        host.process("cloudflared", ["cloudflared"], pid=900 - i, start=1000 + i)
    m = host.run(HOST_TUNNELS_MAX="3")
    assert tunnel_keys(m) == [f'{TUNNEL}{{name="cloudflared",process="{p}"}}' for p in ("896-1004", "897-1003", "898-1002")] + [past(m, "899-1001")]
    assert m[past(m, "899-1001")] == m[f'{LEFT}{{kind="tunnel"}}'] == "2"


@pytest.mark.parametrize("standing", [19, 20, 21, 40, 200])
def test_a_new_tunnel_is_a_new_series_whatever_stands_there(host, standing):
    """Review S1."""
    for _ in range(standing):
        host.process("ngrok", ["ngrok"])
    before = set(tunnel_keys(host.run()))
    host.process("ssh", REVERSE, pid=5000)
    assert f'{TUNNEL}{{name="ssh-reverse",process="5000-50000"}}' in set(tunnel_keys(host.run())) - before


@pytest.mark.parametrize("place,told", [(0, False), (10, False), (15, True), (30, True)])
def test_a_burst_within_one_run(host, place, told):
    """31 start between two runs, one of them real. Named when it is among the newest 20; else one of the 11 that past-the-limit counts."""
    host.process("cloudflared", ["cloudflared"])
    before = set(tunnel_keys(host.run()))
    for i in range(31):
        host.process(*(("ssh", REVERSE) if i == place else ("ngrok", ["ngrok"])), pid=500 + i)
    m = host.run()
    assert any("ssh-reverse" in k for k in m) == told
    assert past(m, "510-5100") in set(tunnel_keys(m)) - before and m[past(m, "510-5100")] == "12"


def test_the_stated_one_is_the_first_that_started(host):
    host.units.write_text(STATED)
    host.process("ssh", REVERSE, "/system.slice/home-tunnel.service", pid=100, start=9000)
    host.process("ssh", REVERSE, "/system.slice/home-tunnel.service", pid=700, start=5000)
    assert [k for k in host.run() if k.startswith(TUNNEL)] == [f'{TUNNEL}{{name="ssh-reverse",process="100-9000"}}']


@pytest.mark.parametrize("value,want", [
    ("RemoteForward\t1 h:2", "ssh-reverse"), ('"RemoteForward" 1 h:2', "ssh-reverse"), ("  REMOTEFORWARD = 1 h:2", "ssh-reverse"),
    ("RemoteForward=1", "ssh-reverse"), ('RemoteForward"1 h:2"', "ssh-reverse"), ("\x0cRemoteForward\r1", "ssh-reverse"),
    ("DynamicForward\t1080", "ssh-dynamic"), ("dynamicforward  =  1080", "ssh-dynamic"),
    ("Tunnel=yes #no", "ssh-tun"), ("Tunnel\tpoint-to-point", "ssh-tun"), ("Tunnel no x", "ssh-tun"), ("Tunnel=notreally", "ssh-tun"),
    ("Tunnel", "ssh-tun"), ('Tunnel = "no"', None), ("tunnel\tNO # off", None), ("TunnelDevice=any", None),
    ("ExitOnForwardFailure=yes", None), ("LocalCommand=RemoteForward 1", None),
])
def test_o_is_read_as_ssh_reads_it(host, value, want):
    host.process("ssh", ["ssh", "-o", value, "h"])
    host.process("ssh", ["ssh", "-o" + value, "h"])
    assert host.tunnels() == ({want: 2} if want else {})


@pytest.mark.parametrize("env", [{"HOST_TUNNEL_NAMES": "a;b"}, {"HOST_TUNNEL_NAMES": "  "}, {"HOST_INVENTORY_MAX": "0"}, {"HOST_INVENTORY_MAX": "201"}, {"HOST_TUNNEL_NAMES": "x" * 33},
                                 {"HOST_TUNNELS_MAX": "0"}, {"HOST_TUNNELS_MAX": "51"}, {"HOST_SOCKETS_MAX": "0"}, {"HOST_INVENTORY_SECONDS": "16"}, {"HOST_UNIT_DIRS": "/etc/$x"}])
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
