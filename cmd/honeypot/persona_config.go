// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"errors"
	"fmt"
	"math/big"
	"net/netip"
	"regexp"
	"strings"
)

// Persona kinds (ADR-154): each is a whole machine on an address of its own.
const (
	kindRouter  = "router"
	kindBastion = "bastion"
	kindWeb     = "web"
)

var personaKinds = map[string]bool{kindRouter: true, kindBastion: true, kindWeb: true}

// A persona's name becomes an account (unheaded-hp-<name>) and a network
// namespace (hp-<name>), so it is short and plain.
var personaNameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,15}$`)

// An interface name as the kernel takes it (IFNAMSIZ less the NUL).
var ifNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,14}$`)

const (
	maxPersonas  = 16
	maxPoolRange = 256
	netRouted    = "routed"
	netSubnet    = "host_subnet"
)

// PersonaNet is where the personas' addresses come from, like a DHCP range.
// routed: a block of its own, routed by this host (ADR-154 D2 A).
// host_subnet: addresses on the host's own LAN, on Parent.
type PersonaNet struct {
	Mode   string `yaml:"mode"`
	V4     string `yaml:"v4"`
	V6     string `yaml:"v6"`
	Parent string `yaml:"parent"`
}

// Persona is one decoy machine.
type Persona struct {
	Name     string `yaml:"name"`
	Kind     string `yaml:"kind"`
	Address  string `yaml:"address"`  // empty: the next free one in the pool
	Address6 string `yaml:"address6"` // empty: the next free one in the v6 pool, if there is one
	Enabled  *bool  `yaml:"enabled"`  // nil: on
}

func (p Persona) on() bool { return p.Enabled == nil || *p.Enabled }

// Account is the persona's own nologin account.
func (p Persona) Account() string { return "unheaded-hp-" + p.Name }

// Addrs is what one persona is given.
type Addrs struct {
	V4 netip.Addr
	V6 netip.Addr // invalid when there is no v6 pool
}

func defaultPersonaNet() PersonaNet {
	return PersonaNet{Mode: netRouted, V4: "10.99.13.0/29", V6: "fd00:dead:beef:13::/64"}
}

// Pool is a run of addresses handed out first to last.
type Pool struct {
	first, last netip.Addr
}

// ParsePool reads a prefix ("10.99.13.0/29": every address but the network's
// and, in v4, the broadcast) or a range ("10.10.20.200-10.10.20.207").
func ParsePool(s string) (Pool, error) {
	if a, b, ok := strings.Cut(s, "-"); ok {
		first, err1 := netip.ParseAddr(strings.TrimSpace(a))
		last, err2 := netip.ParseAddr(strings.TrimSpace(b))
		switch {
		case err1 != nil || err2 != nil || first.Zone() != "" || last.Zone() != "":
			return Pool{}, fmt.Errorf("%q is not two addresses", s)
		case first.Is4() != last.Is4():
			return Pool{}, fmt.Errorf("%q mixes v4 and v6", s)
		case first.Compare(last) > 0:
			return Pool{}, fmt.Errorf("%q: the first address is after the last", s)
		}
		p := Pool{first, last}
		if p.count().Cmp(big.NewInt(maxPoolRange)) > 0 {
			return Pool{}, fmt.Errorf("%q: more than %d addresses", s, maxPoolRange)
		}
		return p, nil
	}
	pf, err := netip.ParsePrefix(s)
	if err != nil {
		return Pool{}, fmt.Errorf("%q is neither a prefix nor a range", s)
	}
	if pf != pf.Masked() {
		return Pool{}, fmt.Errorf("%q has host bits set (the network is %s)", s, pf.Masked())
	}
	lo, hi := 24, 30
	if pf.Addr().Is6() {
		lo, hi = 64, 120
	}
	if pf.Bits() < lo || pf.Bits() > hi {
		return Pool{}, fmt.Errorf("%q: a pool prefix is /%d to /%d", s, lo, hi)
	}
	first, last := prefixRange(pf)
	first = first.Next()
	if pf.Addr().Is4() {
		last = last.Prev()
	}
	return Pool{first, last}, nil
}

func prefixRange(pf netip.Prefix) (netip.Addr, netip.Addr) {
	pf = pf.Masked()
	b := pf.Addr().AsSlice()
	for i := pf.Bits(); i < len(b)*8; i++ {
		b[i/8] |= 0x80 >> (i % 8)
	}
	last, _ := netip.AddrFromSlice(b)
	return pf.Addr(), last
}

func (p Pool) count() *big.Int {
	a := new(big.Int).SetBytes(p.first.AsSlice())
	b := new(big.Int).SetBytes(p.last.AsSlice())
	return b.Sub(b, a).Add(b, big.NewInt(1))
}

// Size is how many addresses the pool holds, at most 2^64-1.
func (p Pool) Size() uint64 {
	c := p.count()
	if !c.IsUint64() {
		return ^uint64(0)
	}
	return c.Uint64()
}

// Contains says whether a is in the pool.
func (p Pool) Contains(a netip.Addr) bool {
	return p.first.IsValid() && a.Is4() == p.first.Is4() && p.first.Compare(a) <= 0 && a.Compare(p.last) <= 0
}

func (p Pool) String() string { return p.first.String() + "-" + p.last.String() }

func (n PersonaNet) pools() (v4, v6 Pool, err error) {
	if n.V4 == "" {
		return Pool{}, Pool{}, errors.New("persona_net.v4: a v4 pool is needed")
	}
	if v4, err = ParsePool(n.V4); err != nil {
		return Pool{}, Pool{}, fmt.Errorf("persona_net.v4: %w", err)
	}
	if !v4.first.Is4() {
		return Pool{}, Pool{}, fmt.Errorf("persona_net.v4: %q is not v4", n.V4)
	}
	if n.V6 != "" {
		if v6, err = ParsePool(n.V6); err != nil {
			return Pool{}, Pool{}, fmt.Errorf("persona_net.v6: %w", err)
		}
		if v6.first.Is4() {
			return Pool{}, Pool{}, fmt.Errorf("persona_net.v6: %q is not v6", n.V6)
		}
	}
	return v4, v6, nil
}

func (n PersonaNet) validate() error {
	switch n.Mode {
	case netRouted:
		if n.Parent != "" {
			return errors.New("persona_net.parent: routed mode has no parent interface")
		}
	case netSubnet:
		if !ifNameRE.MatchString(n.Parent) {
			return fmt.Errorf("persona_net.parent: %q is not an interface name", n.Parent)
		}
	default:
		return fmt.Errorf("persona_net.mode: %q is not %s or %s", n.Mode, netRouted, netSubnet)
	}
	_, _, err := n.pools()
	return err
}

func validatePersonas(n PersonaNet, ps []Persona) error {
	if err := n.validate(); err != nil {
		return err
	}
	if len(ps) > maxPersonas {
		return fmt.Errorf("personas: %d is more than %d", len(ps), maxPersonas)
	}
	v4, v6, _ := n.pools()
	names := map[string]bool{}
	for i, p := range ps {
		where := fmt.Sprintf("personas[%d]", i)
		if !personaNameRE.MatchString(p.Name) {
			return fmt.Errorf("%s: name %q must match %s", where, p.Name, personaNameRE)
		}
		where += " " + p.Name
		if names[p.Name] {
			return fmt.Errorf("%s: the name is taken", where)
		}
		names[p.Name] = true
		if !personaKinds[p.Kind] {
			return fmt.Errorf("%s: kind %q is not router, bastion or web", where, p.Kind)
		}
		if p.Address != "" {
			a, err := netip.ParseAddr(p.Address)
			if err != nil || a.Zone() != "" || !v4.Contains(a) {
				return fmt.Errorf("%s: address %q is not one address in the pool %s", where, p.Address, v4)
			}
		}
		if p.Address6 != "" {
			a, err := netip.ParseAddr(p.Address6)
			if err != nil || a.Zone() != "" || !v6.Contains(a) {
				return fmt.Errorf("%s: address6 %q is not one address in the v6 pool", where, p.Address6)
			}
		}
	}
	_, err := n.Assign(ps)
	return err
}

// Assign gives every persona, on or off, its addresses: the one it names, or
// the next free one in list order. A persona switched off keeps its address,
// so switching it on moves no other.
func (n PersonaNet) Assign(ps []Persona) (map[string]Addrs, error) {
	v4, v6, err := n.pools()
	if err != nil {
		return nil, err
	}
	out := make(map[string]Addrs, len(ps))
	used := map[netip.Addr]string{}
	for _, p := range ps {
		var a Addrs
		for _, s := range []string{p.Address, p.Address6} {
			if s == "" {
				continue
			}
			x, err := netip.ParseAddr(s)
			if err != nil {
				return nil, fmt.Errorf("persona %s: %q is not an address", p.Name, s)
			}
			if other, ok := used[x]; ok {
				return nil, fmt.Errorf("persona %s: %s is already %s's", p.Name, x, other)
			}
			used[x] = p.Name
			if x.Is4() {
				a.V4 = x
			} else {
				a.V6 = x
			}
		}
		out[p.Name] = a
	}
	next4, next6 := v4.first, v6.first
	take := func(pool Pool, next *netip.Addr, name string) (netip.Addr, error) {
		for ; next.IsValid() && pool.Contains(*next); *next = next.Next() {
			if _, ok := used[*next]; !ok {
				x := *next
				used[x] = name
				*next = next.Next()
				return x, nil
			}
		}
		return netip.Addr{}, fmt.Errorf("persona %s: the pool %s is exhausted", name, pool)
	}
	for _, p := range ps {
		a := out[p.Name]
		if !a.V4.IsValid() {
			if a.V4, err = take(v4, &next4, p.Name); err != nil {
				return nil, err
			}
		}
		if !a.V6.IsValid() && v6.first.IsValid() {
			if a.V6, err = take(v6, &next6, p.Name); err != nil {
				return nil, err
			}
		}
		out[p.Name] = a
	}
	return out, nil
}

// checkHost compares the pools with the host's own addresses. Routed: the
// pool is a network of its own and must not touch any network the host is
// on. host_subnet: the pool sits inside the host's LAN, but never on the
// host's own address.
func (n PersonaNet) checkHost(host []netip.Prefix) error {
	v4, v6, err := n.pools()
	if err != nil {
		return err
	}
	for _, pool := range []Pool{v4, v6} {
		if !pool.first.IsValid() {
			continue
		}
		for _, h := range host {
			if h.Addr().Is4() != pool.first.Is4() {
				continue
			}
			if n.Mode == netSubnet {
				if pool.Contains(h.Addr()) {
					return fmt.Errorf("persona_net: the pool %s holds the host's own address %s", pool, h.Addr())
				}
				continue
			}
			lo, hi := prefixRange(h)
			if lo.Compare(pool.last) <= 0 && pool.first.Compare(hi) <= 0 {
				return fmt.Errorf("persona_net: the routed pool %s overlaps the host's network %s", pool, h.Masked())
			}
		}
	}
	return nil
}
