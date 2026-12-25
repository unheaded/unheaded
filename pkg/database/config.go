// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package database

import (
	"crypto/x509"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"strings"
	"time"
)

// ErrMissingCredentials is returned by Connect when no user or password is
// configured. There is deliberately no built-in credential (FND-007): a
// shipped fallback password is public, and it turns a missing setting into
// a silent superuser login attempt instead of a startup error.
var ErrMissingCredentials = errors.New("database credentials not set (credentials are not stored in this repo)")

// ErrWeakTLS is returned by Connect (and CheckTLS) for an sslmode that
// could carry the session in plaintext to another host. The Well accepts
// TLS only (db/pg_hba.conf, ERDA 4.2), so a server that answers without it
// over the network is not The Well; allow and prefer would fall back to
// plaintext without a word.
var ErrWeakTLS = errors.New("database sslmode must be require, verify-ca or verify-full (disable only on this host)")

// ErrMissingCA is returned by Connect (and CheckTLS) when the client was told
// to verify the server and has no usable CA. Without it verify-ca and
// verify-full would judge a private CA's certificate against whatever roots
// the host holds, and require with a missing file would silently verify nothing.
var ErrMissingCA = errors.New("database CA unusable: sslmode verify-ca and verify-full need WELL_SSLROOTCERT, a readable PEM file")

// CheckTLS refuses an sslmode that would let the session run without TLS
// to anything but this host: allow and prefer anywhere, disable unless the
// host is a loopback address, localhost or a Unix socket directory. It also
// refuses a client told to verify the server that has no usable CA.
func CheckTLS(c Config) error {
	switch c.SSLMode {
	case "require", "verify-ca", "verify-full":
		return checkCA(c)
	case "disable":
		if isLocalHost(c.Host) {
			return checkCA(c)
		}
	}
	return fmt.Errorf("%w: sslmode %q for host %q", ErrWeakTLS, c.SSLMode, c.Host)
}

// checkCA loads the configured CA the way the driver will. A path that is set
// is always checked, because it means someone expects verification.
func checkCA(c Config) error {
	if c.SSLRootCert == "" {
		if c.SSLMode == "verify-ca" || c.SSLMode == "verify-full" {
			return fmt.Errorf("%w: sslmode %q with no CA path", ErrMissingCA, c.SSLMode)
		}
		return nil
	}
	data, err := os.ReadFile(c.SSLRootCert) // #nosec G304 -- operator-set path of a public certificate
	if err != nil {
		return fmt.Errorf("%w: %v", ErrMissingCA, err)
	}
	if !x509.NewCertPool().AppendCertsFromPEM(data) {
		return fmt.Errorf("%w: no certificate in %s", ErrMissingCA, c.SSLRootCert)
	}
	return nil
}

func isLocalHost(host string) bool {
	if host == "localhost" || strings.HasPrefix(host, "/") || strings.HasPrefix(host, "@") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}

// Config holds PostgreSQL connection parameters.
type Config struct {
	Host     string
	Port     string
	User     string
	Password string
	DBName   string
	SSLMode  string
	// The CA that signed the server's certificate (WELL_SSLROOTCERT), as a
	// file path. Empty means none is configured.
	SSLRootCert string
	// IOTimeout is how long the server may take to answer one request in full,
	// and for a connect as a whole (dial, TLS, login); then the connection is
	// given up. The driver does not hold a context to a read, so without a
	// limit a server that goes silent holds its caller for ever. Zero:
	// WELL_IO_TIMEOUT, or DefaultIOTimeout; NoIOTimeout: none. Set it a little
	// over the longest statement's own timeout, so that a slow statement is
	// cancelled and only a silent server costs the connection.
	IOTimeout time.Duration
	// ReadOnly makes every transaction of the connection read-only.
	ReadOnly bool
}

// DSN returns the PostgreSQL connection string. Every value is quoted, so
// a space or quote in one (a password, say) cannot add or override a
// keyword such as sslmode.
func (c Config) DSN() string {
	dsn := fmt.Sprintf(
		"host=%s port=%s user=%s password=%s dbname=%s sslmode=%s",
		quoteDSN(c.Host), quoteDSN(c.Port), quoteDSN(c.User), quoteDSN(c.Password), quoteDSN(c.DBName), quoteDSN(c.SSLMode),
	)
	if c.SSLRootCert != "" {
		dsn += " sslrootcert=" + quoteDSN(c.SSLRootCert)
	}
	if c.ReadOnly {
		dsn += " default_transaction_read_only='on'"
	}
	return dsn
}

// quoteDSN quotes a libpq keyword/value: single quotes around it, with
// backslash and single quote escaped by a backslash.
func quoteDSN(v string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(v) + "'"
}

// OpsWriterConfig returns the database config for the dashboard-backend
// (operational writes: health reports, transitions, hourly stats).
// Reads from environment variables. The default user is the scoped role
// ops_writer, never the superuser, and there is no default password.
func OpsWriterConfig() Config {
	return Config{
		Host:        getEnv("WELL_HOST", "localhost"),
		Port:        getEnv("WELL_PORT", "5432"),
		User:        getEnv("WELL_USER", "ops_writer"),
		Password:    os.Getenv("WELL_PASSWORD"),
		DBName:      getEnv("WELL_DB", "unheaded_ops"),
		SSLMode:     getEnv("WELL_SSLMODE", "require"),
		SSLRootCert: os.Getenv("WELL_SSLROOTCERT"),
	}
}

// AppKanbanConfig returns the database config for the kanban-app
// (task CRUD against the kanban_tasks table). The default user is the
// scoped role app_kanban; there is no default password.
func AppKanbanConfig() Config {
	return Config{
		Host:        getEnv("WELL_HOST", "localhost"),
		Port:        getEnv("WELL_PORT", "5432"),
		User:        getEnv("WELL_USER", "app_kanban"),
		Password:    os.Getenv("WELL_PASSWORD"),
		DBName:      getEnv("WELL_DB", "unheaded_app"),
		SSLMode:     getEnv("WELL_SSLMODE", "require"),
		SSLRootCert: os.Getenv("WELL_SSLROOTCERT"),
	}
}

// AppAuthConfig returns the database config for API-key stores (pkg/auth
// WellStore, unheaded-cli apikey): the scoped role app_auth on
// unheaded_app's api_keys table (migrations 035/036). The login is its
// own, AUTH_WELL_USER / AUTH_WELL_PASSWORD / AUTH_WELL_DB, never the
// service's WELL_USER/WELL_PASSWORD/WELL_DB: those belong to the role the
// service otherwise uses (app_kanban, ops_writer on unheaded_ops). Host,
// port, sslmode and CA are the same Well's (WELL_HOST, WELL_PORT,
// WELL_SSLMODE, WELL_SSLROOTCERT). There is no default password.
func AppAuthConfig() Config {
	return Config{
		Host:        getEnv("WELL_HOST", "localhost"),
		Port:        getEnv("WELL_PORT", "5432"),
		User:        getEnv("AUTH_WELL_USER", "app_auth"),
		Password:    os.Getenv("AUTH_WELL_PASSWORD"),
		DBName:      getEnv("AUTH_WELL_DB", "unheaded_app"),
		SSLMode:     getEnv("WELL_SSLMODE", "require"),
		SSLRootCert: os.Getenv("WELL_SSLROOTCERT"),
	}
}

// TyrinConfig returns the database config for Tyrin, the third-party
// verdicts register (ADR-113, migrations 065 and 066): its own login role tyrin_svc
// on unheaded_config's schema tyrin, which no other role may read. The
// password is TYRIN_WELL_PASSWORD; there is no default. The sslmode is
// TYRIN_WELL_SSLMODE, default verify-full: the verdicts gate CI, so a server
// that merely answers is not good enough (CheckVerifiedTLS).
func TyrinConfig() Config {
	return Config{
		Host:        getEnv("WELL_HOST", "localhost"),
		Port:        getEnv("WELL_PORT", "5432"),
		User:        getEnv("TYRIN_WELL_USER", "tyrin_svc"),
		Password:    os.Getenv("TYRIN_WELL_PASSWORD"),
		DBName:      getEnv("TYRIN_WELL_DB", "unheaded_config"),
		SSLMode:     getEnv("TYRIN_WELL_SSLMODE", "verify-full"),
		SSLRootCert: os.Getenv("WELL_SSLROOTCERT"),
	}
}

// IdentityConfig returns the database config for the issuer's federated
// users (ADR-158, migrations 068/069): identity_svc on unheaded_config,
// verify-full by default, the password IDENTITY_WELL_PASSWORD.
func IdentityConfig() Config {
	return Config{
		Host:        getEnv("WELL_HOST", "localhost"),
		Port:        getEnv("WELL_PORT", "5432"),
		User:        getEnv("IDENTITY_WELL_USER", "identity_svc"),
		Password:    os.Getenv("IDENTITY_WELL_PASSWORD"),
		DBName:      getEnv("IDENTITY_WELL_DB", "unheaded_config"),
		SSLMode:     getEnv("IDENTITY_WELL_SSLMODE", "verify-full"),
		SSLRootCert: os.Getenv("WELL_SSLROOTCERT"),
	}
}

// BFFSessionConfig returns the database config for a login front's session
// store (pkg/bff/sessions, ADR-114 N5): the front's own role on
// unheaded_app, which is granted the view bff_sessions_own and nothing else
// (migrations 055/056). The role is given, not configured: the view shows a
// role the sessions of the front it is named after, so another user would
// see none. The password is AUTH_SESSION_WELL_PASSWORD and the database
// AUTH_SESSION_WELL_DB, never the service's WELL_USER/WELL_PASSWORD/WELL_DB
// (app_kanban, ops_writer) nor the API-key store's AUTH_WELL_*. Host, port
// and CA (WELL_SSLROOTCERT) are the same Well's. There is no default
// password.
//
// The sslmode is the store's own, AUTH_SESSION_WELL_SSLMODE, default
// verify-full. It is not the service's WELL_SSLMODE: every shipped service
// is given "require" unless its operator says otherwise, and require
// encrypts without checking who answers. What this store is told decides
// who is logged in, so a server that merely answers is not good enough
// (CheckVerifiedTLS).
func BFFSessionConfig(role string) Config {
	return Config{
		Host:        getEnv("WELL_HOST", "localhost"),
		Port:        getEnv("WELL_PORT", "5432"),
		User:        role,
		Password:    os.Getenv("AUTH_SESSION_WELL_PASSWORD"),
		DBName:      getEnv("AUTH_SESSION_WELL_DB", "unheaded_app"),
		SSLMode:     getEnv("AUTH_SESSION_WELL_SSLMODE", "verify-full"),
		SSLRootCert: os.Getenv("WELL_SSLROOTCERT"),
	}
}

// CheckVerifiedTLS refuses a config whose connection would not verify the
// server's certificate: only verify-full and verify-ca do. require, which
// encrypts to whoever answers, and disable pass for this host alone (a
// loopback address, localhost, a socket directory), where there is no
// network to stand in the middle of. allowUnverified admits require to
// another host, for a development stack with no CA to check against; it
// never admits disable, allow or prefer. The error wraps ErrWeakTLS.
func CheckVerifiedTLS(c Config, allowUnverified bool) error {
	switch c.SSLMode {
	case "verify-full", "verify-ca":
		return nil
	case "require":
		if allowUnverified || isLocalHost(c.Host) {
			return nil
		}
	case "disable":
		if isLocalHost(c.Host) {
			return nil
		}
	}
	return fmt.Errorf("%w: sslmode %q for host %q does not verify the server", ErrWeakTLS, c.SSLMode, c.Host)
}

// LogWriterConfig returns the database config for cmd/logstore-writer: the
// scoped role log_writer on unheaded_ops, which may INSERT into log_events
// and call log_events_maintain() and nothing else (migration 048). There is
// no default password.
func LogWriterConfig() Config {
	return Config{
		Host:        getEnv("WELL_HOST", "localhost"),
		Port:        getEnv("WELL_PORT", "5432"),
		User:        getEnv("WELL_USER", "log_writer"),
		Password:    os.Getenv("WELL_PASSWORD"),
		DBName:      getEnv("WELL_DB", "unheaded_ops"),
		SSLMode:     getEnv("WELL_SSLMODE", "require"),
		SSLRootCert: os.Getenv("WELL_SSLROOTCERT"),
	}
}

func getEnv(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok {
		return v
	}
	return fallback
}
