// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"unheaded/pkg/auth"
)

// The fronts the issuer serves as an OIDC provider (ADR-158 build order 1,
// S-FEDERATE Phase 1). A client is a front's service identity and the exact
// redirect URIs it may send a browser back to. The file is the only way to
// add one: no request names a client into being.

const (
	// defaultClientsFile is AUTH_CLIENTS_FILE's default.
	defaultClientsFile  = "/etc/unheaded/auth/clients.yaml"
	maxClientsFileBytes = 64 << 10
	maxClients          = 64
	maxRedirectURIs     = 8
	maxRedirectURILen   = 512
)

// client is one front.
type client struct {
	ID           string   `yaml:"id"`
	RedirectURIs []string `yaml:"redirect_uris"`
}

type clientsFile struct {
	Clients []client `yaml:"clients"`
}

// loadClients reads the clients file. An empty path or a missing file is
// no clients: /authorize and /token then answer 404. A file group or
// others can read, an unknown key, a duplicate, or a redirect URI that is
// not an exact https URL (http only with dev) refuses the start.
func loadClients(path string, dev bool) (map[string]client, error) {
	out := map[string]client{}
	if path == "" {
		return out, nil
	}
	raw, err := readPrivateFile(path, maxClientsFileBytes)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	var cf clientsFile
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&cf); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s: one YAML document only", path)
	}
	if len(cf.Clients) > maxClients {
		return nil, fmt.Errorf("%s: more than %d clients", path, maxClients)
	}
	for i, c := range cf.Clients {
		if !auth.ValidKeyName(c.ID) {
			return nil, fmt.Errorf("%s: client %d: id %q is not a service identity", path, i, c.ID)
		}
		if _, dup := out[c.ID]; dup {
			return nil, fmt.Errorf("%s: client %q twice", path, c.ID)
		}
		if len(c.RedirectURIs) == 0 || len(c.RedirectURIs) > maxRedirectURIs {
			return nil, fmt.Errorf("%s: client %q: 1 to %d redirect_uris", path, c.ID, maxRedirectURIs)
		}
		seen := map[string]bool{}
		for _, u := range c.RedirectURIs {
			if err := checkRedirectURI(u, dev); err != nil {
				return nil, fmt.Errorf("%s: client %q: %w", path, c.ID, err)
			}
			if seen[u] {
				return nil, fmt.Errorf("%s: client %q: redirect URI %q twice", path, c.ID, u)
			}
			seen[u] = true
		}
		out[c.ID] = c
	}
	return out, nil
}

// checkRedirectURI accepts an absolute https URL with a host, no
// credentials, no fragment and no wildcard; http too when dev.
func checkRedirectURI(raw string, dev bool) error {
	if raw == "" || len(raw) > maxRedirectURILen {
		return fmt.Errorf("redirect URI: 1 to %d bytes", maxRedirectURILen)
	}
	if strings.ContainsAny(raw, "#* \t\r\n\\") {
		return fmt.Errorf("redirect URI %q: no fragment, wildcard, space or backslash", raw)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("redirect URI %q: %w", raw, err)
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && dev:
	default:
		return fmt.Errorf("redirect URI %q: must be https", raw)
	}
	if u.Host == "" || u.Hostname() == "" || u.User != nil || u.Opaque != "" {
		return fmt.Errorf("redirect URI %q: want scheme://host[:port]/path, no credentials", raw)
	}
	return nil
}

// redirectAllowed is the exact, byte-for-byte match of an asked-for
// redirect URI against the client's list: no prefix, no case folding, no
// trailing slash forgiven, no added query.
func (c client) redirectAllowed(uri string) bool {
	for _, r := range c.RedirectURIs {
		if r == uri {
			return true
		}
	}
	return false
}

// loadClientsInto reads the clients file into s and, when there are
// clients, readies what /authorize and /token need: every client must be
// an audience the issuer offers (its tokens name it), and the fronts'
// service keys must be in the trust directory, since a front proves itself
// at /token with its service token (Step 20).
func (s *issuer) loadClientsInto() error {
	cs, err := loadClients(s.cfg.ClientsFile, s.cfg.DevPlaintext)
	if err != nil {
		return err
	}
	s.clients = cs
	s.authReqs = newAuthRequests()
	s.codes = newCodes()
	if len(cs) == 0 {
		return nil
	}
	ids := make([]string, 0, len(cs))
	for id := range cs {
		if !slices.Contains(s.cfg.Audiences, id) {
			return fmt.Errorf("AUTH_CLIENTS_FILE: client %q is not an audience this issuer offers (-audiences)", id)
		}
		ids = append(ids, id)
	}
	slices.Sort(ids)
	dir := s.cfg.TrustDir
	if dir == "" {
		dir = defaultTrustDir
	}
	td, err := auth.NewTrustDir(dir)
	if err != nil {
		return fmt.Errorf("AUTH_CLIENTS_FILE needs the fronts' service keys: %w", err)
	}
	s.fronts, err = auth.NewEdDSAVerifier(auth.EdDSAVerifierConfig{Trust: td, Issuer: auth.EdDSAServiceIssuer, Audience: serviceName, AllowCallers: ids})
	return err
}
