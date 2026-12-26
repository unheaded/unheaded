// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"unheaded/pkg/ports"
)

const (
	maxConfig        = 64 << 10
	maxBanner        = 512
	defaultSSHBanner = "SSH-2.0-OpenSSH_9.6p1 Ubuntu-3ubuntu13.5"
)

// Decoy kinds (ADR-153).
const (
	kindSSH    = "ssh"
	kindBanner = "banner"
	kindHTTP   = "http"
	kindSilent = "silent"
)

var kinds = map[string]bool{kindSSH: true, kindBanner: true, kindHTTP: true, kindSilent: true}

var nameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// Decoy is one listening port.
type Decoy struct {
	Name    string `yaml:"name"`
	Kind    string `yaml:"kind"`
	Port    int    `yaml:"port"`
	Banner  string `yaml:"banner"`
	Enabled *bool  `yaml:"enabled"` // nil: on
}

func (d Decoy) on() bool { return d.Enabled == nil || *d.Enabled }

// Limits bound what a stranger can make the honeypot do.
type Limits struct {
	MaxConns          int           `yaml:"max_conns"`
	MaxConnsPerSource int           `yaml:"max_conns_per_source"`
	NewConnsPerSecond int           `yaml:"new_conns_per_second"`
	ReadTimeout       time.Duration `yaml:"read_timeout"`
	ReadBytes         int           `yaml:"read_bytes"`
	LogBytes          int           `yaml:"log_bytes"`
}

// Config is /etc/unheaded/honeypot.yaml.
type Config struct {
	Listen           []string   `yaml:"listen"`
	MetricsListen    string     `yaml:"metrics_listen"`
	InternalPortBase int        `yaml:"internal_port_base"`
	Limits           Limits     `yaml:"limits"`
	StateDir         string     `yaml:"state_dir"`
	Decoys           []Decoy    `yaml:"decoys"`
	PersonaStateDir  string     `yaml:"persona_state_dir"`
	PersonaNet       PersonaNet `yaml:"persona_net"`
	Personas         []Persona  `yaml:"personas"`
}

func defaults() Config {
	return Config{
		Listen:           []string{"192.168.13.1", "fd00:dead:beef::2"},
		MetricsListen:    fmt.Sprintf("[fd00:dead:beef::2]:%d", ports.HoneypotMetrics),
		InternalPortBase: 42000,
		Limits:           Limits{MaxConns: 64, MaxConnsPerSource: 4, NewConnsPerSecond: 20, ReadTimeout: 10 * time.Second, ReadBytes: 4096, LogBytes: 256},
		StateDir:         "/var/lib/unheaded/honeypot",
		PersonaStateDir:  "/var/lib/unheaded/honeypot-persona",
		PersonaNet:       defaultPersonaNet(),
		Personas:         []Persona{},
		Decoys: []Decoy{
			{Name: "ssh", Kind: kindSSH, Port: 2222, Banner: defaultSSHBanner},
			{Name: "telnet", Kind: kindBanner, Port: 23, Banner: "\r\nUbuntu 24.04 LTS\r\nlogin: "},
			{Name: "http", Kind: kindHTTP, Port: 80},
			{Name: "http-alt", Kind: kindHTTP, Port: 8080},
			{Name: "smb", Kind: kindSilent, Port: 445},
			{Name: "rdp", Kind: kindSilent, Port: 3389},
			{Name: "postgres", Kind: kindSilent, Port: 5432},
			{Name: "redis", Kind: kindBanner, Port: 6379, Banner: "-NOAUTH Authentication required.\r\n"},
		},
	}
}

// Load reads and checks a configuration file.
func Load(path string) (Config, error) {
	f, err := os.Open(path) // #nosec G304 G703 -- the operator names the file
	if err != nil {
		return Config{}, err
	}
	defer func() { _ = f.Close() }()
	c, err := parseConfig(f)
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

func parseConfig(r io.Reader) (Config, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxConfig+1))
	if err != nil {
		return Config{}, err
	}
	if len(b) > maxConfig {
		return Config{}, fmt.Errorf("larger than %d bytes", maxConfig)
	}
	c := defaults()
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	// A list given replaces the default list whole: yaml.v3 decodes into a
	// fresh slice.
	if err := dec.Decode(&c); err != nil && !errors.Is(err, io.EOF) {
		return Config{}, err
	}
	var more yaml.Node
	if err := dec.Decode(&more); !errors.Is(err, io.EOF) {
		return Config{}, errors.New("more than one document")
	}
	for i := range c.Decoys {
		if c.Decoys[i].Kind == kindSSH && c.Decoys[i].Banner == "" {
			c.Decoys[i].Banner = defaultSSHBanner
		}
	}
	if err := c.validate(); err != nil {
		return Config{}, err
	}
	if err := validatePersonas(c.PersonaNet, c.Personas); err != nil {
		return Config{}, err
	}
	return c, nil
}

func between(name string, v, lo, hi int) error {
	if v < lo || v > hi {
		return fmt.Errorf("%s: %d is outside %d..%d", name, v, lo, hi)
	}
	return nil
}

func (c Config) validate() error {
	l := c.Limits
	for _, err := range []error{
		between("internal_port_base", c.InternalPortBase, 1024, 65535-1023),
		between("limits.max_conns", l.MaxConns, 1, 4096),
		between("limits.max_conns_per_source", l.MaxConnsPerSource, 1, l.MaxConns),
		between("limits.new_conns_per_second", l.NewConnsPerSecond, 1, 10000),
		between("limits.read_bytes", l.ReadBytes, 1, 1<<20),
		between("limits.log_bytes", l.LogBytes, 0, l.ReadBytes),
	} {
		if err != nil {
			return err
		}
	}
	if l.ReadTimeout < 100*time.Millisecond || l.ReadTimeout > 10*time.Minute {
		return fmt.Errorf("limits.read_timeout: %v is outside 100ms..10m", l.ReadTimeout)
	}
	if !filepath.IsAbs(c.StateDir) {
		return errors.New("state_dir must be absolute")
	}
	if !filepath.IsAbs(c.PersonaStateDir) || filepath.Clean(c.PersonaStateDir) == filepath.Clean(c.StateDir) {
		return errors.New("persona_state_dir must be absolute and not state_dir")
	}
	addrs := map[netip.Addr]bool{}
	for _, s := range c.Listen {
		a, err := netip.ParseAddr(s)
		if err != nil || a.Zone() != "" {
			return fmt.Errorf("listen: %q is not an address", s)
		}
		if addrs[a] {
			return fmt.Errorf("listen: %s twice", a)
		}
		addrs[a] = true
	}
	bound := map[int]string{}
	if c.MetricsListen != "" {
		ap, err := netip.ParseAddrPort(c.MetricsListen)
		if err != nil || ap.Addr().IsUnspecified() || ap.Port() < 1024 {
			return fmt.Errorf("metrics_listen: %q is not one address and a port of 1024 or more", c.MetricsListen)
		}
		bound[int(ap.Port())] = "metrics_listen"
	}
	names := map[string]bool{}
	for i, d := range c.Decoys {
		where := fmt.Sprintf("decoys[%d]", i)
		if !nameRE.MatchString(d.Name) {
			return fmt.Errorf("%s: name %q must match %s", where, d.Name, nameRE)
		}
		where += " " + d.Name
		if names[d.Name] {
			return fmt.Errorf("%s: the name is taken", where)
		}
		names[d.Name] = true
		if !kinds[d.Kind] {
			return fmt.Errorf("%s: kind %q is not ssh, banner, http or silent", where, d.Kind)
		}
		if d.Port < 1 || d.Port > 65535 {
			return fmt.Errorf("%s: port %d is outside 1..65535", where, d.Port)
		}
		p := c.bindPort(d.Port)
		if other, ok := bound[p]; ok {
			return fmt.Errorf("%s: port %d is already %s's", where, p, other)
		}
		bound[p] = d.Name
		switch {
		case len(d.Banner) > maxBanner:
			return fmt.Errorf("%s: banner longer than %d bytes", where, maxBanner)
		case d.Banner != "" && d.Kind != kindSSH && d.Kind != kindBanner:
			return fmt.Errorf("%s: kind %s sends no banner", where, d.Kind)
		case d.Kind == kindSSH && !sshVersionOK(d.Banner):
			return fmt.Errorf("%s: an ssh banner is one printable line that starts with SSH-2.0-", where)
		}
	}
	return nil
}

func sshVersionOK(s string) bool {
	if !strings.HasPrefix(s, "SSH-2.0-") || len(s) > 200 {
		return false
	}
	for i := range len(s) {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// bindPort is the port the process listens on for decoy port p.
func (c Config) bindPort(p int) int {
	if p < 1024 {
		return c.InternalPortBase + p
	}
	return p
}

// active lists the decoys that are switched on.
func (c Config) active() []Decoy {
	var out []Decoy
	for _, d := range c.Decoys {
		if d.on() {
			out = append(out, d)
		}
	}
	return out
}
