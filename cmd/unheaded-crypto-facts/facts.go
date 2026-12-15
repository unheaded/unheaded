// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

// exposition builds a Prometheus text file: each family once, its samples
// sorted, so the file is the same for the same facts.
type exposition struct {
	order   []string
	help    map[string]string
	samples map[string][]string
}

func (e *exposition) family(name, help string) {
	if e.help == nil {
		e.help, e.samples = map[string]string{}, map[string][]string{}
	}
	if _, ok := e.help[name]; !ok {
		e.order = append(e.order, name)
		e.help[name] = help
	}
}

// set adds a sample; labels are name, value pairs, every value from a list in
// this program or held to labelRE, ifaceRE or algRE.
func (e *exposition) set(name string, value int64, labels ...string) {
	var parts []string
	for i := 0; i+1 < len(labels); i += 2 {
		parts = append(parts, fmt.Sprintf("%s=%q", labels[i], labels[i+1]))
	}
	l := ""
	if len(parts) > 0 {
		l = "{" + strings.Join(parts, ",") + "}"
	}
	e.samples[name] = append(e.samples[name], fmt.Sprintf("%s%s %d", name, l, value))
}

func (e *exposition) String() string {
	var b strings.Builder
	for _, name := range e.order {
		if len(e.samples[name]) == 0 {
			continue
		}
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s gauge\n", name, e.help[name], name)
		s := slices.Clone(e.samples[name])
		sort.Strings(s)
		b.WriteString(strings.Join(s, "\n") + "\n")
	}
	return b.String()
}

func boolean(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// collect gathers every fact. A source that fails says so in
// unheaded_crypto_facts_collect_error and the others still appear.
func collect(o options, do runner, now time.Time) string {
	e := &exposition{}
	e.family("unheaded_crypto_facts_last_run_seconds", "When unheaded-crypto-facts last ran, as Unix time")
	e.family("unheaded_crypto_facts_collect_error", "1 if this source could not be read on the last run")
	e.set("unheaded_crypto_facts_last_run_seconds", now.Unix())
	failed := func(source string, err error) {
		e.set("unheaded_crypto_facts_collect_error", boolean(err != nil), "source", source)
	}

	e.family("unheaded_crypto_dir_readable", "1 if the directory of this class exists and was read")
	e.family("unheaded_crypto_cert_not_after_seconds", "When the first certificate of this class, algorithm and kind ends, as Unix time")
	e.family("unheaded_crypto_certs", "Certificates on disk, by class, algorithm and kind (leaf, ca)")
	e.family("unheaded_crypto_key_oldest_seconds", "When the oldest key file of this class and kind was written, as Unix time")
	e.family("unheaded_crypto_keys", "Private key files on disk, by class and kind")
	e.family("unheaded_crypto_key_files_exposed", "Private key files others could read or change, by class")
	e.family("unheaded_crypto_files_skipped", "Symlinks and the like, and certificate files that hold none, by class")
	e.family("unheaded_crypto_files_over_limit", "Files past the limit of a class, not looked at")
	for _, c := range o.classes {
		e.files(scanClass(c))
	}

	if o.sshd {
		lists, err := sshdFacts(do)
		failed("sshd", err)
		if err == nil {
			e.sshd(lists)
		}
	}
	ifaces := o.ifaces
	if o.autoIfaces {
		var err error
		ifaces, err = wireguardInterfaces(do)
		failed("wireguard", err)
	}
	for _, iface := range ifaces {
		err := e.wireguard(do, o.wgDir, iface)
		failed("wireguard-"+strings.ToLower(iface), err)
	}
	return e.String()
}

func (e *exposition) files(f classFacts) {
	e.set("unheaded_crypto_dir_readable", boolean(f.readable), "path_class", f.name)
	if !f.readable {
		return
	}
	type group struct{ a, b string }
	ends, certs := map[group]int64{}, map[group]int64{}
	for _, c := range f.certs {
		g := group{c.alg, c.kind}
		if t := c.notAfter.Unix(); certs[g] == 0 || t < ends[g] {
			ends[g] = t
		}
		certs[g]++
	}
	for g, n := range certs {
		l := []string{"path_class", f.name, "cert_alg", g.a, "kind", g.b}
		e.set("unheaded_crypto_cert_not_after_seconds", ends[g], l...)
		e.set("unheaded_crypto_certs", n, l...)
	}
	oldest, keys, exposed := map[string]int64{}, map[string]int64{}, int64(0)
	for _, k := range f.keys {
		if t := k.written.Unix(); keys[k.kind] == 0 || t < oldest[k.kind] {
			oldest[k.kind] = t
		}
		keys[k.kind]++
		exposed += boolean(k.exposed)
	}
	for kind, n := range keys {
		e.set("unheaded_crypto_key_oldest_seconds", oldest[kind], "path_class", f.name, "kind", kind)
		e.set("unheaded_crypto_keys", n, "path_class", f.name, "kind", kind)
	}
	e.set("unheaded_crypto_key_files_exposed", exposed, "path_class", f.name)
	e.set("unheaded_crypto_files_skipped", int64(f.skipped+f.unparsed), "path_class", f.name)
	e.set("unheaded_crypto_files_over_limit", int64(f.overLimit), "path_class", f.name)
}

func sshdFacts(do runner) (map[string][]string, error) {
	out, err := do(sshdPath, "-T")
	if err != nil {
		return nil, err
	}
	return parseSSHD(out)
}

func (e *exposition) sshd(lists map[string][]string) {
	for _, list := range []string{"kex", "cipher", "mac", "hostkey"} {
		name := "unheaded_sshd_" + list + "_info"
		e.family(name, "Always 1: an algorithm sshd offers ("+list+"), by its position from 1; the first "+fmt.Sprint(maxAlgorithms))
		for i, alg := range lists[list][:min(len(lists[list]), maxAlgorithms)] {
			e.set(name, 1, "algorithm", alg, "position", fmt.Sprint(i+1))
		}
	}
	e.family("unheaded_sshd_kex_classical_offered", "1 if sshd offers a key exchange with no post-quantum part")
	// Over the whole list, not the reported part of it.
	e.set("unheaded_sshd_kex_classical_offered", boolean(slices.ContainsFunc(lists["kex"], func(a string) bool { return !hybridKex(a) })))
}

func (e *exposition) wireguard(do runner, dir, iface string) error {
	out, err := do(wgPath, "show", iface, "latest-handshakes")
	if err != nil {
		return err
	}
	peers, oldest, err := parseHandshakes(out)
	if err != nil {
		return err
	}
	e.family("unheaded_wireguard_peers", "Peers of the WireGuard interface")
	e.family("unheaded_wireguard_latest_handshake_seconds", "Latest handshake of the peer that has been silent longest, as Unix time; 0 if it never made one")
	e.family("unheaded_wireguard_psk_written_seconds", "When the interface's pre-shared key file was written, as Unix time; absent without one")
	e.set("unheaded_wireguard_peers", int64(peers), "interface", iface)
	if peers > 0 {
		e.set("unheaded_wireguard_latest_handshake_seconds", oldest, "interface", iface)
	}
	if t, err := pskWritten(dir, iface); err == nil {
		e.set("unheaded_wireguard_psk_written_seconds", t.Unix(), "interface", iface)
	}
	return nil
}
