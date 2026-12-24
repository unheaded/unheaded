# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""Runs raft/zhen_app.py for the side-by-side test (parity_test.go).

    python3 parity_driver.py RAFT_DIR SOCKET_DIR PORT...

The app has health probes with fixed ports, and commands that start programs.
On a host that runs the Kingdom those reach live services. So before any of it
is imported, an audit hook, which nothing can take off again, refuses every
connection but to the test's own stubs (the PORTs, on 127.0.0.1) and to Unix
sockets under SOCKET_DIR, and every start of a program. What it refuses it
writes to stderr.

The app believes the front's headers only of another account. The test has one
account, so its peer is taken for the front here; whether a peer is the front
is raft/tests/test_zhen_socket.py's to test.
"""
import os
import socket
import sys

RAFT, SOCKET_DIR = sys.argv[1], os.path.realpath(sys.argv[2])
PORTS = {int(p) for p in sys.argv[3:]}
PROGRAMS = ('subprocess.Popen', 'os.system', 'os.exec', 'os.fork', 'os.forkpty', 'os.posix_spawn', 'os.spawn', 'pty.spawn')


def _allowed(sock, address):
    if sock.family == socket.AF_UNIX:
        path = address.decode() if isinstance(address, bytes) else address
        return os.path.realpath(path).startswith(SOCKET_DIR + os.sep)
    return address[0] == '127.0.0.1' and address[1] in PORTS


def _guard(event, args):
    if event in ('socket.connect', 'socket.sendto', 'socket.sendmsg') and not _allowed(*args[:2]):
        print(f'parity-driver: refused {event} {args[1]!r}', file=sys.stderr, flush=True)
        raise ConnectionRefusedError(111, 'refused by the parity driver')
    if event in PROGRAMS:
        print(f'parity-driver: refused {event}', file=sys.stderr, flush=True)
        raise PermissionError(1, 'refused by the parity driver')


sys.addaudithook(_guard)
sys.path.insert(0, RAFT)

import zhen_socket  # noqa: E402

zhen_socket.peer_is_front = lambda *_: True

import zhen_app  # noqa: E402

zhen_socket.serve(zhen_app.app)
