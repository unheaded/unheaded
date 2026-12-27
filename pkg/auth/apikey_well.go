// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package auth

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"time"

	"unheaded/pkg/database"
)

// wellQueryTimeout bounds every API-key query: a stuck Well refuses the
// request (fail closed) instead of hanging it.
const wellQueryTimeout = 3 * time.Second

// NewWellAPIKeyStore returns a store over unheaded_app.api_keys
// (migrations 035/036), on a connection as app_auth. It checks the table
// is readable before returning, so a service with the wrong login or an
// un-migrated Well refuses to start rather than refusing every key later.
//
// It is for a caller that already holds the pool it gives (tests do). A
// service's store comes from OpenAPIKeyStore, which opens one pool for the
// process.
func NewWellAPIKeyStore(ctx context.Context, db *sql.DB, opts ...APIKeyStoreOption) (APIKeyStore, error) {
	if db == nil {
		return nil, errors.New("auth: API key store: no database")
	}
	if err := checkWellAPIKeys(ctx, db); err != nil {
		return nil, err
	}
	return newAPIKeyStore(&wellAPIKeys{db: db}, opts), nil
}

func checkWellAPIKeys(ctx context.Context, db *sql.DB) error {
	qctx, cancel := context.WithTimeout(ctx, wellQueryTimeout)
	defer cancel()
	if _, err := db.ExecContext(qctx, `SELECT 1 FROM api_keys LIMIT 0`); err != nil {
		return fmt.Errorf("auth: API key store: the Well's api_keys is not readable (migration 036 applied? logged in as app_auth?): %w", err)
	}
	return nil
}

// connectWell opens the pool. A variable so that a test counts connections on
// a driver of its own: no test dials the Well.
var connectWell = database.Connect

// wellKeyStoreConns is the pool of the Well's API-key store: two
// connections for a process, whatever the number of roads that look keys up.
const wellKeyStoreConns = 2

// wellKeyStores is the process's pools to the Well as app_auth, by where
// they lead: the login, the host and the database.
var wellKeyStores = newShared[*wellAPIKeys]("the Well's API-key store")

// openWellAPIKeyStore connects as database.AppAuthConfig (AUTH_WELL_USER,
// AUTH_WELL_PASSWORD, WELL_HOST, ...) with a two-connection pool, once for
// the process: every caller shares the pool, where each road of a service
// used to open its own (two pools and four connections where two were
// meant). A second caller whose settings for the same login, host and
// database differ (another password, sslmode or CA) is refused; the line
// names no secret.
//
// Nothing closes the pool: APIKeyStore has no Close, and no service's
// shutdown reaches its authenticators. It lasts as long as the process and
// its connections end with it, which the Well sees as a dropped client. A
// clean end needs one call from each service's shutdown, after its
// listeners have drained (a request in flight still authenticates against
// the store): that is a change to every main, and not made here.
func openWellAPIKeyStore(ctx context.Context, opts ...APIKeyStoreOption) (APIKeyStore, error) {
	cfg := database.AppAuthConfig()
	destination := fmt.Sprintf("%s@%s:%s/%s", cfg.User, cfg.Host, cfg.Port, cfg.DBName)
	whole := sha256.Sum256([]byte(cfg.DSN() + "\x00" + cfg.IOTimeout.String()))
	b, _, err := wellKeyStores.get(destination, hex.EncodeToString(whole[:]), "its own password, sslmode, CA or timeout", func() (*wellAPIKeys, error) {
		db, err := connectWell(ctx, cfg)
		if err != nil {
			return nil, fmt.Errorf("auth: API key store (the Well, as app_auth; set AUTH_WELL_PASSWORD): %w", err)
		}
		db.SetMaxOpenConns(wellKeyStoreConns)
		db.SetMaxIdleConns(wellKeyStoreConns)
		if err := checkWellAPIKeys(ctx, db); err != nil {
			_ = db.Close()
			return nil, err
		}
		return &wellAPIKeys{db: db}, nil
	})
	if err != nil {
		return nil, err
	}
	return newAPIKeyStore(b, opts), nil
}

var uuidRE = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

type wellAPIKeys struct {
	db *sql.DB
}

const apiKeyColumns = `id::text, key_hash, prefix, owner, role, created_at, expires_at, revoked_at, last_used_at` // #nosec G101 -- column names of api_keys (hashes only), not a credential

type rowScanner interface {
	Scan(dest ...any) error
}

func scanAPIKey(row rowScanner) (APIKeyRecord, error) {
	var (
		r                 APIKeyRecord
		revoked, lastUsed sql.NullTime
	)
	if err := row.Scan(&r.ID, &r.KeyHash, &r.Prefix, &r.Owner, &r.Role, &r.CreatedAt, &r.ExpiresAt, &revoked, &lastUsed); err != nil {
		return APIKeyRecord{}, err
	}
	r.CreatedAt, r.ExpiresAt = r.CreatedAt.UTC(), r.ExpiresAt.UTC()
	if revoked.Valid {
		t := revoked.Time.UTC()
		r.RevokedAt = &t
	}
	if lastUsed.Valid {
		t := lastUsed.Time.UTC()
		r.LastUsedAt = &t
	}
	return r, r.validate()
}

func (w *wellAPIKeys) query(ctx context.Context, q string, args ...any) ([]APIKeyRecord, error) {
	ctx, cancel := context.WithTimeout(ctx, wellQueryTimeout)
	defer cancel()
	rows, err := w.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APIKeyRecord
	for rows.Next() {
		r, err := scanAPIKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (w *wellAPIKeys) insert(ctx context.Context, rec APIKeyRecord) error {
	ctx, cancel := context.WithTimeout(ctx, wellQueryTimeout)
	defer cancel()
	_, err := w.db.ExecContext(ctx,
		`INSERT INTO api_keys (id, key_hash, prefix, owner, role, created_at, expires_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		rec.ID, rec.KeyHash, rec.Prefix, rec.Owner, rec.Role, rec.CreatedAt, rec.ExpiresAt)
	if err != nil {
		return fmt.Errorf("auth: API key store insert (migration 072 applied? before it the Well takes SHA-256 hashes only): %w", err)
	}
	return nil
}

func (w *wellAPIKeys) byHash(ctx context.Context, hash string) (APIKeyRecord, bool, error) {
	recs, err := w.query(ctx, `SELECT `+apiKeyColumns+` FROM api_keys WHERE key_hash = $1`, hash)
	if err != nil || len(recs) == 0 {
		return APIKeyRecord{}, false, err
	}
	return recs[0], true, nil
}

func (w *wellAPIKeys) byPrefixOrID(ctx context.Context, s string) ([]APIKeyRecord, error) {
	if uuidRE.MatchString(s) {
		return w.query(ctx, `SELECT `+apiKeyColumns+` FROM api_keys WHERE id = $1::uuid`, s)
	}
	return w.query(ctx, `SELECT `+apiKeyColumns+` FROM api_keys WHERE prefix = $1 ORDER BY created_at, id`, s)
}

func (w *wellAPIKeys) all(ctx context.Context) ([]APIKeyRecord, error) {
	return w.query(ctx, `SELECT `+apiKeyColumns+` FROM api_keys ORDER BY created_at, id`)
}

func (w *wellAPIKeys) revoke(ctx context.Context, id string, at time.Time) (APIKeyRecord, error) {
	recs, err := w.query(ctx,
		`UPDATE api_keys SET revoked_at = coalesce(revoked_at, greatest($2, created_at)) WHERE id = $1::uuid RETURNING `+apiKeyColumns, id, at)
	if err != nil {
		return APIKeyRecord{}, fmt.Errorf("auth: API key store revoke: %w", err)
	}
	if len(recs) == 0 {
		return APIKeyRecord{}, fmt.Errorf("%w: id %q", ErrAPIKeyNotFound, id)
	}
	return recs[0], nil
}

func (w *wellAPIKeys) touch(ctx context.Context, id string, at time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, wellQueryTimeout)
	defer cancel()
	_, err := w.db.ExecContext(ctx, `UPDATE api_keys SET last_used_at = $2 WHERE id = $1::uuid`, id, at)
	return err
}
