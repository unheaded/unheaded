// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
	"gopkg.in/yaml.v3"

	"unheaded/pkg/database"
	"unheaded/pkg/identity"
	"unheaded/pkg/metrics/auto"
	"unheaded/pkg/metrics/prom"
	"unheaded/pkg/oidcrp"
)

// The adopter's identity providers (ADR-158 section 1, S-FEDERATE Phase 4).
// They come from root's file on the host only: nothing a request carries
// names, adds or changes one. The policy blocks of later phases (jit,
// admit, roles, caps, scim, public) are read and checked here so a file is
// refused at start, not at a stranger's first login.

const (
	defaultProvidersFile  = "/etc/unheaded/auth/providers.yaml"
	maxProvidersFileBytes = 256 << 10
	maxProviders          = 16

	defaultMaxNewPerHour      = 20
	defaultMaxUsers           = 500
	defaultMaxDisablesPerHour = 20
	defaultPublicMaxTotal     = 1000
	defaultPublicExpire       = 30 * 24 * time.Hour
)

var providerUp = auto.NewGaugeVec(prom.GaugeOpts{
	Name: "unheaded_auth_fed_provider_up",
	Help: "1 when the issuer has a provider's discovery document, 0 while it cannot fetch it",
}, []string{"provider"})

// reservedProviderIDs cannot name a provider.
var reservedProviderIDs = []string{"local", "public", "admin", "service", "unheaded"}

type providersFile struct {
	PublicSignin bool `yaml:"public_signin"`
	Public       struct {
		MaxUsersTotal int `yaml:"max_users_total"`
	} `yaml:"public"`
	Providers []providerEntry `yaml:"providers"`
}

type providerEntry struct {
	ID               string            `yaml:"id"`
	Label            string            `yaml:"label"`
	Kind             string            `yaml:"kind"`
	Issuer           string            `yaml:"issuer"`
	ClientID         string            `yaml:"client_id"`
	ClientSecretFile string            `yaml:"client_secret_file"`
	PrivateKeyFile   string            `yaml:"private_key_file"`
	ClientKeyID      string            `yaml:"client_key_id"`
	AuthorizeURL     string            `yaml:"authorize_url"`
	ExchangeURL      string            `yaml:"token_url"`
	UserURL          string            `yaml:"user_url"`
	IDPath           string            `yaml:"id_path"`
	RedirectURI      string            `yaml:"redirect_uri"`
	Scopes           []string          `yaml:"scopes"`
	PinnedCA         string            `yaml:"pinned_ca"`
	AllowPrivate     bool              `yaml:"allow_private"`
	JIT              bool              `yaml:"jit"`
	Admit            admitEntry        `yaml:"admit"`
	Roles            map[string]string `yaml:"roles"`
	DefaultRole      string            `yaml:"default_role"`
	MaxNewPerHour    int               `yaml:"max_new_per_hour"`
	MaxUsers         int               `yaml:"max_users"`
	SCIM             scimEntry         `yaml:"scim"`
	PublicMode       publicEntry       `yaml:"public"`
}

type admitEntry struct {
	Tenants      []string `yaml:"tenants"`
	Groups       []string `yaml:"groups"`
	EmailDomains []string `yaml:"email_domains"`
	Public       bool     `yaml:"public"`
	// Anyone admits anyone the provider vouches for (jit without tenants
	// or groups): said on purpose, and observer at most (review F9).
	Anyone bool `yaml:"anyone"`
}

type scimEntry struct {
	Enabled            bool     `yaml:"enabled"`
	AllowFrom          []string `yaml:"allow_from"`
	MaxDisablesPerHour int      `yaml:"max_disables_per_hour"`
}

type publicEntry struct {
	Role        string `yaml:"role"`
	ExpireAfter string `yaml:"expire_after"`
}

// fedProvider is one checked provider entry.
type fedProvider struct {
	ID    string
	Label string
	Kind  string
	rp    oidcrp.ProviderConfig

	JIT           bool
	Admit         admitEntry
	Roles         map[string]string // group ID -> role
	DefaultRole   string
	MaxNewPerHour int
	MaxUsers      int
	SCIM          scimPolicy
	Public        bool
	PublicRole    string
	PublicExpire  time.Duration
}

type scimPolicy struct {
	Enabled            bool
	AllowFrom          []netip.Prefix
	MaxDisablesPerHour int
}

// providers are the checked entries, and which of them answer.
type providers struct {
	list           []*fedProvider
	byID           map[string]*fedProvider
	publicSignin   bool
	publicMaxTotal int

	mu sync.RWMutex
	up map[string]bool
}

func (ps *providers) isUp(id string) bool {
	ps.mu.RLock()
	defer ps.mu.RUnlock()
	return ps.up[id]
}

func (ps *providers) setUp(id string, up bool) {
	ps.mu.Lock()
	ps.up[id] = up
	ps.mu.Unlock()
	v := 0.0
	if up {
		v = 1
	}
	providerUp.WithLabelValues(id).Set(v)
}

// available are the providers whose discovery the issuer holds, in file
// order: the page shows a button for each.
func (ps *providers) available() []*fedProvider {
	out := []*fedProvider{}
	for _, p := range ps.list {
		if ps.isUp(p.ID) {
			out = append(out, p)
		}
	}
	return out
}

func emptyProviders() *providers {
	return &providers{byID: map[string]*fedProvider{}, up: map[string]bool{}}
}

// loadProviders reads the providers file. An absent file is no providers.
func loadProviders(path, issuerURL string) (*providers, error) {
	ps := emptyProviders()
	if path == "" {
		return ps, nil
	}
	raw, err := readPrivateFile(path, maxProvidersFileBytes)
	if errors.Is(err, os.ErrNotExist) {
		return ps, nil
	}
	if err != nil {
		return nil, err
	}
	var pf providersFile
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&pf); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s: one YAML document only", path)
	}
	if len(pf.Providers) > maxProviders {
		return nil, fmt.Errorf("%s: more than %d providers", path, maxProviders)
	}
	ps.publicSignin = pf.PublicSignin
	ps.publicMaxTotal = pf.Public.MaxUsersTotal
	if ps.publicMaxTotal == 0 {
		ps.publicMaxTotal = defaultPublicMaxTotal
	}
	if ps.publicMaxTotal < 1 || ps.publicMaxTotal > 100000 {
		return nil, fmt.Errorf("%s: public.max_users_total %d: want 1 to 100000", path, ps.publicMaxTotal)
	}
	for i, e := range pf.Providers {
		p, err := checkProvider(e, issuerURL, pf.PublicSignin)
		if err != nil {
			return nil, fmt.Errorf("%s: provider %d (%q): %w", path, i, e.ID, err)
		}
		if _, dup := ps.byID[p.ID]; dup {
			return nil, fmt.Errorf("%s: provider %q twice", path, p.ID)
		}
		ps.byID[p.ID] = p
		ps.list = append(ps.list, p)
	}
	return ps, nil
}

func validRole(r string) bool { return slices.Contains(identity.Roles, r) }

// checkProvider validates one entry and reads its secret or key.
func checkProvider(e providerEntry, issuerURL string, publicSignin bool) (*fedProvider, error) {
	if !identity.ValidProvider(e.ID) {
		return nil, fmt.Errorf("id %q: lowercase letters, digits, - and _, at most 32", e.ID)
	}
	if slices.Contains(reservedProviderIDs, e.ID) {
		return nil, fmt.Errorf("id %q is reserved", e.ID)
	}
	var oauth *oidcrp.OAuthEndpoints
	switch e.Kind {
	case "", "oidc":
		if e.AuthorizeURL != "" || e.ExchangeURL != "" || e.UserURL != "" || e.IDPath != "" {
			return nil, errors.New("authorize_url, token_url, user_url and id_path are for an OAuth-only kind; an OIDC provider's come from its discovery")
		}
	case "github", "discord":
		// OAuth-only (ADR-158 2a): public sign-in only, checked below.
		preset, _ := oidcrp.OAuthPreset(e.Kind)
		for _, o := range []struct {
			v   string
			dst *string
		}{{e.AuthorizeURL, &preset.AuthorizeURL}, {e.ExchangeURL, &preset.ExchangeURL}, {e.UserURL, &preset.UserURL}, {e.IDPath, &preset.IDPath}} {
			if o.v != "" {
				*o.dst = o.v
			}
		}
		for _, u := range []string{preset.AuthorizeURL, preset.ExchangeURL, preset.UserURL} {
			if _, err := oidcrp.CheckURL(u); err != nil {
				return nil, fmt.Errorf("an OAuth endpoint: %w", err)
			}
		}
		if preset.IDPath != "id" && preset.IDPath != "data.id" {
			return nil, fmt.Errorf("id_path %q: id or data.id", preset.IDPath)
		}
		oauth = &preset
	case "x":
		return nil, errors.New("kind x stays off until X's free access is confirmed to cover /2/users/me (ADR-158 2a; S-FEDERATE Phase 12)")
	default:
		return nil, fmt.Errorf("kind %q: oidc, github or discord", e.Kind)
	}
	if oauth != nil && e.Issuer == "" {
		e.Issuer = oauth.AuthorizeURL
	}
	iu, err := oidcrp.CheckURL(e.Issuer)
	if err != nil {
		return nil, fmt.Errorf("issuer: %w", err)
	}
	if len(e.Issuer) > identity.MaxIssuer {
		// Every account keeps its issuer (review F6).
		return nil, fmt.Errorf("issuer: at most %d bytes", identity.MaxIssuer)
	}
	if e.ClientID == "" {
		return nil, errors.New("no client_id")
	}
	if (e.ClientSecretFile == "") == (e.PrivateKeyFile == "") {
		return nil, errors.New("exactly one of private_key_file (private_key_jwt) or client_secret_file; never an inline secret")
	}
	want := strings.TrimRight(issuerURL, "/") + "/federation/" + e.ID + "/callback"
	if e.RedirectURI != "" && e.RedirectURI != want {
		return nil, fmt.Errorf("redirect_uri %q: it is %q, the issuer's own callback for this provider", e.RedirectURI, want)
	}
	kind := e.Kind
	if kind == "" {
		kind = "oidc"
	}
	p := &fedProvider{ID: e.ID, Label: e.Label, Kind: kind, JIT: e.JIT, Admit: e.Admit, DefaultRole: e.DefaultRole,
		MaxNewPerHour: e.MaxNewPerHour, MaxUsers: e.MaxUsers, Roles: map[string]string{}}
	if p.Label == "" {
		p.Label = e.ID
	}
	if len(p.Label) > 64 {
		return nil, errors.New("label: at most 64 bytes")
	}
	p.rp = oidcrp.ProviderConfig{ID: e.ID, Issuer: e.Issuer, ClientID: e.ClientID, RedirectURI: want, Scopes: e.Scopes,
		ClientKeyID: e.ClientKeyID, AllowPrivate: e.AllowPrivate, OAuth: oauth}
	if e.ClientSecretFile != "" {
		if p.rp.ClientSecret, err = oidcrp.ReadSecretFile(e.ClientSecretFile); err != nil {
			return nil, fmt.Errorf("client_secret_file: %w", err)
		}
	} else if p.rp.ClientKey, err = oidcrp.LoadClientKey(e.PrivateKeyFile); err != nil {
		return nil, fmt.Errorf("private_key_file: %w", err)
	}
	if e.PinnedCA != "" {
		ca, err := readInDir(e.PinnedCA, 64<<10)
		if err != nil {
			return nil, fmt.Errorf("pinned_ca: %w", err)
		}
		if blk, _ := pem.Decode(ca); blk == nil || blk.Type != "CERTIFICATE" {
			return nil, errors.New("pinned_ca: want PEM certificates, at most 64 KiB")
		}
		p.rp.PinnedCAPEM = ca
	}

	// Roles from group IDs, and the default: never admin by default, never
	// service at all.
	for g, r := range e.Roles {
		if g == "" || len(g) > 255 || !validRole(r) {
			return nil, fmt.Errorf("roles: %q -> %q: a group ID to one of %v", g, r, identity.Roles)
		}
		p.Roles[g] = r
	}
	if p.DefaultRole != "" && (!validRole(p.DefaultRole) || p.DefaultRole == "admin") {
		return nil, fmt.Errorf("default_role %q: a role other than admin", p.DefaultRole)
	}
	for _, c := range []struct {
		name  string
		v     *int
		def   int
		bound int
	}{{"max_new_per_hour", &p.MaxNewPerHour, defaultMaxNewPerHour, 1000}, {"max_users", &p.MaxUsers, defaultMaxUsers, 100000}} {
		if *c.v == 0 {
			*c.v = c.def
		}
		if *c.v < 1 || *c.v > c.bound {
			return nil, fmt.Errorf("%s %d: want 1 to %d", c.name, *c.v, c.bound)
		}
	}

	// Multi-tenant providers: Google (hd) and Entra (tid).
	isGoogle := e.Issuer == "https://accounts.google.com"
	isEntra := iu.Hostname() == "login.microsoftonline.com"
	if isEntra {
		seg := strings.Split(strings.Trim(iu.Path, "/"), "/")
		if len(seg) == 0 || slices.Contains([]string{"common", "organizations", "consumers"}, strings.ToLower(seg[0])) {
			return nil, errors.New("an Entra issuer names the tenant (https://login.microsoftonline.com/<tenant id>/v2.0): common, organizations and consumers never match a token's iss")
		}
	}
	if e.JIT && (isGoogle || isEntra) && len(e.Admit.Tenants) == 0 {
		return nil, errors.New("jit with Google or Entra needs admit.tenants: without it any account in the world qualifies")
	}
	if e.JIT && len(e.Admit.EmailDomains) > 0 && len(e.Admit.Tenants) == 0 && len(e.Admit.Groups) == 0 {
		return nil, errors.New("admit.email_domains is never the only test: add tenants or groups")
	}
	if e.JIT && !e.Admit.Public && len(e.Admit.Tenants) == 0 && len(e.Admit.Groups) == 0 {
		if !e.Admit.Anyone {
			return nil, errors.New("jit needs admit.tenants or admit.groups: without them anyone with an account at the provider qualifies (say admit.anyone: true if that is meant)")
		}
		if (p.DefaultRole != "" && p.DefaultRole != "observer" && p.DefaultRole != "guest") || len(p.Roles) > 0 {
			return nil, errors.New("admit.anyone: true allows default_role observer or guest at most and no group mapping")
		}
	}
	for _, l := range [][]string{e.Admit.Tenants, e.Admit.Groups, e.Admit.EmailDomains} {
		for _, v := range l {
			if v == "" || len(v) > 255 {
				return nil, errors.New("admit: empty or overlong entry")
			}
		}
	}

	// SCIM (Phase 6).
	p.SCIM = scimPolicy{Enabled: e.SCIM.Enabled, MaxDisablesPerHour: e.SCIM.MaxDisablesPerHour}
	if p.SCIM.MaxDisablesPerHour == 0 {
		p.SCIM.MaxDisablesPerHour = defaultMaxDisablesPerHour
	}
	if p.SCIM.MaxDisablesPerHour < 1 || p.SCIM.MaxDisablesPerHour > 1000 {
		return nil, fmt.Errorf("scim.max_disables_per_hour %d: want 1 to 1000", p.SCIM.MaxDisablesPerHour)
	}
	for _, c := range e.SCIM.AllowFrom {
		pfx, err := netip.ParsePrefix(c)
		if err != nil {
			return nil, fmt.Errorf("scim.allow_from %q: %w", c, err)
		}
		p.SCIM.AllowFrom = append(p.SCIM.AllowFrom, pfx.Masked())
	}

	// Public sign-in (Phase 7): opt-in twice, observer at most, openid and
	// profile only, no SCIM, no mapping.
	if e.Admit.Public || e.PublicMode != (publicEntry{}) {
		if !e.Admit.Public || !publicSignin {
			return nil, errors.New("public sign-in needs both public_signin: true at the top and admit.public: true here")
		}
		p.Public = true
		p.PublicRole = e.PublicMode.Role
		if p.PublicRole != "" && p.PublicRole != "observer" && p.PublicRole != "guest" {
			return nil, fmt.Errorf("public.role %q: observer at most", p.PublicRole)
		}
		if p.SCIM.Enabled || len(p.Roles) > 0 || (p.DefaultRole != "" && p.DefaultRole != "observer" && p.DefaultRole != "guest") {
			return nil, errors.New("a public provider has no SCIM, no group mapping and no default role above observer")
		}
		for _, s := range e.Scopes {
			if s != "openid" && s != "profile" {
				return nil, fmt.Errorf("a public provider asks for openid and profile only, not %q", s)
			}
		}
		if oauth == nil {
			p.rp.Scopes = []string{"profile"}
		}
		p.PublicExpire = defaultPublicExpire
		if e.PublicMode.ExpireAfter != "" {
			if p.PublicExpire, err = parseDays(e.PublicMode.ExpireAfter); err != nil {
				return nil, fmt.Errorf("public.expire_after: %w", err)
			}
		}
	}
	if oauth != nil && !p.Public {
		return nil, errors.New("an OAuth-only provider (no signed token) is for public sign-in only: public_signin: true and admit.public: true")
	}
	if oauth != nil && (p.JIT || len(e.Admit.Tenants)+len(e.Admit.Groups)+len(e.Admit.EmailDomains) > 0) {
		return nil, errors.New("an OAuth-only provider has no tenants, groups or verified e-mail to admit by")
	}
	return p, nil
}

// federationFromEnv reads AUTH_PROVIDERS_FILE and AUTH_FED_STATE_TTL and,
// when the file exists, opens the identity store in the Well as
// identity_svc (IDENTITY_WELL_PASSWORD, verify-full). The pool connects
// lazily: a Well that is down at start leaves local login working, and a
// federated person known in the last hour logs in from the cache.
func federationFromEnv() (issuerConfig, func(), error) {
	c := issuerConfig{ProvidersFile: envOr("AUTH_PROVIDERS_FILE", defaultProvidersFile)}
	noop := func() {}
	if v := os.Getenv("AUTH_FED_STATE_TTL"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return c, noop, fmt.Errorf("AUTH_FED_STATE_TTL: %w", err)
		}
		c.FedStateTTL = d
	}
	if _, err := os.Stat(c.ProvidersFile); err != nil {
		return c, noop, nil
	}
	dcfg := database.IdentityConfig()
	if dcfg.Password == "" {
		return c, noop, errors.New("AUTH_PROVIDERS_FILE exists but IDENTITY_WELL_PASSWORD is unset: credentials are not stored in this repo")
	}
	if err := database.CheckVerifiedTLS(dcfg, false); err != nil {
		return c, noop, fmt.Errorf("the identity store: %w", err)
	}
	db, err := database.OpenDSN(dcfg.DSN())
	if err != nil {
		return c, noop, err
	}
	db.SetMaxOpenConns(2)
	db.SetConnMaxIdleTime(5 * time.Minute)
	c.Identity = identity.NewCached(identity.NewWellStore(db), time.Now)
	// Ending a federated person's sessions: migration 070's one function,
	// as the same role on unheaded_app.
	acfg := dcfg
	acfg.DBName = envOr("IDENTITY_WELL_APP_DB", "unheaded_app")
	adb, err := database.OpenDSN(acfg.DSN())
	if err != nil {
		_ = db.Close()
		return c, noop, err
	}
	adb.SetMaxOpenConns(1)
	c.Revoker = wellRevoker{adb}
	return c, func() { _ = db.Close(); _ = adb.Close() }, nil
}

// readInDir reads a file named in root's providers file, opened inside its
// own directory (os.Root), at most limit bytes.
func readInDir(path string, limit int64) ([]byte, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.Open(filepath.Base(path))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, limit)
	}
	return b, nil
}

// parseDays reads "30d" or a Go duration, 1 hour to 365 days.
func parseDays(s string) (time.Duration, error) {
	var d time.Duration
	if n, ok := strings.CutSuffix(s, "d"); ok {
		days, err := strconv.Atoi(n)
		if err != nil {
			return 0, fmt.Errorf("%q", s)
		}
		d = time.Duration(days) * 24 * time.Hour
	} else {
		var err error
		if d, err = time.ParseDuration(s); err != nil {
			return 0, err
		}
	}
	if d < time.Hour || d > 365*24*time.Hour {
		return 0, fmt.Errorf("%q: want 1h to 365d", s)
	}
	return d, nil
}

// watchProviders fetches each provider's discovery in the background: a
// provider that does not answer is left off the page and tried again each
// minute; the others and local login work meanwhile. Each minute it also says
// which providers' SCIM writes are paused.
func (s *issuer) watchProviders(ctx context.Context) {
	if s.fed == nil || len(s.fed.ps.list) == 0 {
		return
	}
	for _, p := range s.fed.ps.list {
		s.fed.ps.setUp(p.ID, false)
	}
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			s.sayPaused(ctx)
			for _, p := range s.fed.ps.list {
				if s.fed.ps.isUp(p.ID) {
					continue
				}
				cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
				err := s.fed.rp.Warm(cctx, p.ID)
				cancel()
				if err != nil {
					log.Warn().Str("provider", p.ID).Err(err).Msg("identity provider unavailable: its button is not shown; tried again in a minute")
					continue
				}
				s.fed.ps.setUp(p.ID, true)
				log.Info().Str("provider", p.ID).Msg("identity provider available")
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}
