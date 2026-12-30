# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""The compose files carry no value measured on, or belonging to, one host.

The pid limits and the cgroup parent (S-WEST-GROUND, ADR-147) are variables
with defaults. The default of AUTH_ANONYMOUS_FROM holds loopback and Docker's
own ranges only: a deployment's networks come from its .env. db/.env.example
lists each variable, commented out, with the compose default.
check-compose-pids.sh holds the limits themselves; this holds where they come
from."""
import ipaddress
import re
from pathlib import Path

import yaml

REPO = Path(__file__).resolve().parents[2]
COMPOSE_FILES = [REPO / "docker-compose.yml", REPO / "monitoring/docker-compose.yml"]
ENV_EXAMPLE = REPO / "db/.env.example"
WITH_DEFAULT = re.compile(r"\$\{([A-Z][A-Z0-9_]*):-([^${}]+)\}")
# Loopback, and the private ranges Docker hands its bridges (docker-compose.yml
# networks; the daemon's fixed-cidr-v6 is inside fd00:d0c0::/32).
HOST_NEUTRAL = {"127.0.0.0/8", "::1/128", "172.16.0.0/12", "fd00:d0c0::/32"}
# This deployment's point-to-point link and overlay: the example value.
DEPLOYMENT = {"192.168.13.0/30", "fd00:dead:beef::/48"}


def services(path):
    doc = yaml.safe_load(path.read_text(encoding="utf-8"))
    assert doc["services"], f"{path}: no services"
    return doc["services"]


def environment(spec):
    env = spec.get("environment") or {}
    if isinstance(env, list):
        env = dict(item.split("=", 1) for item in env if "=" in item)
    return env


def compose_defaults():
    """Every ${VAR:-default} the two files write for the lane's variables."""
    found = {}
    for path in COMPOSE_FILES:
        for spec in services(path).values():
            values = [spec.get("pids_limit"), spec.get("cgroup_parent"), environment(spec).get("AUTH_ANONYMOUS_FROM")]
            for value in values:
                m = WITH_DEFAULT.fullmatch(str(value)) if value is not None else None
                if m:
                    found.setdefault(m.group(1), set()).add(m.group(2))
    return found


def test_every_pid_limit_and_cgroup_parent_is_a_variable_with_a_default():
    for path in COMPOSE_FILES:
        for name, spec in services(path).items():
            for key in ("pids_limit", "cgroup_parent"):
                assert WITH_DEFAULT.fullmatch(str(spec.get(key))), f"{path.name}: {name}: {key} is {spec.get(key)!r}"


def test_the_three_variables_and_their_defaults():
    found = compose_defaults()
    assert found["UNHEADED_PIDS_LIMIT"] == {"512"}
    assert found["UNHEADED_CH_PIDS_LIMIT"] == {"2048"}
    assert found["UNHEADED_CGROUP_PARENT"] == {"unheaded-env.slice"}


def test_one_variable_has_one_default_across_both_files():
    for name, defaults in compose_defaults().items():
        assert len(defaults) == 1, f"{name} has more than one default: {sorted(defaults)}"


def test_the_anonymous_default_names_no_deployment_network():
    carriers = 0
    for path in COMPOSE_FILES:
        for name, spec in services(path).items():
            value = environment(spec).get("AUTH_ANONYMOUS_FROM")
            if value is None:
                continue
            carriers += 1
            m = WITH_DEFAULT.fullmatch(value)
            assert m and m.group(1) == "AUTH_ANONYMOUS_FROM", f"{name}: {value!r} is not ${{AUTH_ANONYMOUS_FROM:-...}}"
            entries = m.group(2).split(",")
            for entry in entries:
                ipaddress.ip_network(entry)   # a default that does not parse stops the service
            assert set(entries) == HOST_NEUTRAL, f"{path.name}: {name}: default {m.group(2)!r}"
    assert carriers >= 2, "no service carries AUTH_ANONYMOUS_FROM; this test would pass on nothing"


def test_the_env_example_lists_each_variable_with_the_compose_default():
    text = ENV_EXAMPLE.read_text(encoding="utf-8")
    found = compose_defaults()
    for name in ("UNHEADED_PIDS_LIMIT", "UNHEADED_CH_PIDS_LIMIT", "UNHEADED_CGROUP_PARENT"):
        (default,) = found[name]
        assert re.search(rf"^# {name}={re.escape(default)}$", text, re.MULTILINE), f"db/.env.example: no '# {name}={default}'"


def test_the_env_example_shows_how_a_deployment_adds_its_networks():
    text = ENV_EXAMPLE.read_text(encoding="utf-8")
    m = re.search(r"^# AUTH_ANONYMOUS_FROM=(\S+)$", text, re.MULTILINE)
    assert m, "db/.env.example: no commented AUTH_ANONYMOUS_FROM example"
    entries = set(m.group(1).split(","))
    # The value replaces the default, so the example repeats it.
    assert entries == HOST_NEUTRAL | DEPLOYMENT


def test_the_dashboard_declares_the_address_traefik_really_has():
    """ADR-168: a fixed address, no other container's, and the one the
    dashboard believes; Traefik reaches it on that network and no other."""
    doc = yaml.safe_load(COMPOSE_FILES[0].read_text(encoding="utf-8"))
    fixed = {}
    for name, spec in doc["services"].items():
        nets = spec.get("networks") or {}
        for net, conf in (nets.items() if isinstance(nets, dict) else ()):
            if conf and "ipv4_address" in conf:
                fixed[(name, net)] = conf["ipv4_address"]
    assert fixed == {("traefik", "data"): "${TRAEFIK_DATA_IP:-172.28.1.200}"}
    subnet = ipaddress.ip_network(doc["networks"]["data"]["ipam"]["config"][0]["subnet"])
    address = ipaddress.ip_address("172.28.1.200")
    assert address in subnet
    assert int(address) - int(subnet.network_address) > 2 * len(doc["services"]), "Docker could hand it to another container"

    want = {"dashboard-backend": "${HTTP_TRUSTED_PROXIES-${TRAEFIK_DATA_IP:-172.28.1.200}}"}
    for name, spec in doc["services"].items():
        if "HTTP_TRUSTED_PROXIES" in environment(spec):
            assert environment(spec)["HTTP_TRUSTED_PROXIES"] == want.get(name, "${HTTP_TRUSTED_PROXIES:-}"), name

    routes = yaml.safe_load((REPO / "config/traefik/dynamic.yml").read_text(encoding="utf-8"))["http"]
    assert set(routes["services"]) == {"dashboard"}, "a new backend needs Traefik's address among its proxies"
    (server,) = routes["services"]["dashboard"]["loadBalancer"]["servers"]
    assert server["url"] == "https://dashboard-data:20000"
    aliases = {net: (conf or {}).get("aliases") for net, conf in doc["services"]["dashboard-backend"]["networks"].items()}
    assert aliases == {"data": ["dashboard-data"], "observe": None}
    assert routes["serversTransports"]["kingdom"]["serverName"] == "dashboard-backend"
    assert not [c for c in doc["services"]["traefik"]["command"] if "forwardedheaders" in c.lower()], "Traefik would pass on what a client claims"
