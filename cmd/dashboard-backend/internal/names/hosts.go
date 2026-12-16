// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package names

import (
	"fmt"
	"net/netip"
	"os"
	"strings"
)

// EnvHosts names the hosts the dashboard knows: name=address, separated by
// commas, a name as often as its host has addresses. The first address is
// where the host's huginn answers.
const EnvHosts = "DASHBOARD_HOSTS"

// Host is one host and its addresses.
type Host struct {
	Name  string
	Addrs []netip.Addr
}

// HostsFromEnv reads EnvHosts, in its order; empty: no host is known.
func HostsFromEnv() ([]Host, error) {
	raw := os.Getenv(EnvHosts)
	if raw == "" {
		return nil, nil
	}
	var out []Host
	at, whose := map[string]int{}, map[netip.Addr]string{}
	for s := range strings.SplitSeq(raw, ",") {
		name, addr, _ := strings.Cut(strings.TrimSpace(s), "=")
		a, err := netip.ParseAddr(addr)
		if err != nil || a.Zone() != "" || a.IsUnspecified() || cleanName(name) == "" || isAddr(name) {
			return nil, fmt.Errorf("%s: %q: want name=address", EnvHosts, s)
		}
		a = a.Unmap()
		if was, ok := whose[a]; ok {
			return nil, fmt.Errorf("%s: %s is %s and %s", EnvHosts, a, was, name)
		}
		whose[a] = name
		i, ok := at[name]
		if !ok {
			i = len(out)
			at[name], out = i, append(out, Host{Name: name})
		}
		out[i].Addrs = append(out[i].Addrs, a)
	}
	return out, nil
}

func isAddr(s string) bool { _, err := netip.ParseAddr(s); return err == nil }
