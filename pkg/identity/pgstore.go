// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package identity

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lib/pq"
)

// WellStore is the Store in the Well: schema identity in unheaded_config,
// as identity_svc (migrations 068, 069, 073). Parameterized queries only; every
// call has the caller's deadline.
type WellStore struct {
	db *sql.DB
}

// NewWellStore wraps an open database handle (identity_svc on
// unheaded_config).
func NewWellStore(db *sql.DB) *WellStore { return &WellStore{db: db} }

// classify turns a driver error into the package's: a server that is not
// there (connection, startup, shutdown, out of connections) is ErrWellDown;
// a unique violation ErrExists; a CHECK or a trigger's refusal, and text no
// column can hold (a NUL), ErrInvalid.
func classify(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	var pe *pq.Error
	if errors.As(err, &pe) {
		switch {
		case pe.Code == "23505":
			return fmt.Errorf("%w: %s", ErrExists, pe.Constraint)
		case pe.Code == "23514" || pe.Code == "23001" || pe.Code == "23502" || pe.Code == "22001" || pe.Code == "22021" || pe.Code == "23503":
			return fmt.Errorf("%w: %s", ErrInvalid, pe.Message)
		case strings.HasPrefix(string(pe.Code), "08"), strings.HasPrefix(string(pe.Code), "53"), strings.HasPrefix(string(pe.Code), "57"):
			return fmt.Errorf("%w: %s", ErrWellDown, pe.Code)
		}
		return fmt.Errorf("identity: %s (%s)", pe.Message, pe.Code)
	}
	// Anything that is not the server's answer: a refused or dropped
	// connection, a timeout, a closed pool.
	return fmt.Errorf("%w: %v", ErrWellDown, err)
}

const userCols = `u.id, u.provider, u.subject, coalesce(u.issuer, ''), u.name, u.display_name, u.email, u.status, u.assurance, u.public,
	coalesce(u.external_id, ''), coalesce(u.user_name, ''), u.created_at, coalesce(u.last_login_at, 'epoch'::timestamptz),
	coalesce((SELECT array_agg(r.role ORDER BY r.role) FROM identity.user_roles r WHERE r.user_id = u.id), '{}')`

func scanUser(row interface{ Scan(...any) error }) (User, error) {
	var u User
	var roles pq.StringArray
	err := row.Scan(&u.ID, &u.Provider, &u.Subject, &u.Issuer, &u.Name, &u.DisplayName, &u.Email, &u.Status, &u.Assurance, &u.Public,
		&u.ExternalID, &u.UserName, &u.CreatedAt, &u.LastLoginAt, &roles)
	if err != nil {
		return User{}, classify(err)
	}
	if u.LastLoginAt.Unix() == 0 {
		u.LastLoginAt = time.Time{}
	}
	u.Roles = []string(roles)
	return u, nil
}

// withKeys fills u.Keys.
func (w *WellStore) withKeys(ctx context.Context, u User, err error) (User, error) {
	if err != nil {
		return u, err
	}
	rows, err := w.db.QueryContext(ctx, `SELECT cred_id, cose_key, alg, uv_required, name, added_at FROM identity.user_keys WHERE user_id = $1 ORDER BY added_at, name`, u.ID)
	if err != nil {
		return User{}, classify(err)
	}
	defer rows.Close()
	for rows.Next() {
		var k Key
		if err := rows.Scan(&k.CredID, &k.COSEKey, &k.Alg, &k.UVRequired, &k.Name, &k.Added); err != nil {
			return User{}, classify(err)
		}
		u.Keys = append(u.Keys, k)
	}
	return u, classify(rows.Err())
}

// AddKey implements Store.
func (w *WellStore) AddKey(ctx context.Context, id int64, k Key) error {
	if err := checkKey(k); err != nil {
		return err
	}
	tx, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		return classify(err)
	}
	defer func() { _ = tx.Rollback() }()
	var n int
	// The user's row is locked so two enrolments cannot pass eight together.
	if err := tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM identity.user_keys WHERE user_id = $1) FROM identity.users WHERE id = $1 FOR UPDATE`, id).Scan(&n); err != nil {
		return classify(err)
	}
	if n >= maxKeys {
		return fmt.Errorf("%w: eight keys already", ErrInvalid)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO identity.user_keys (user_id, cred_id, cose_key, alg, uv_required, name) VALUES ($1, $2, $3, $4, $5, $6)`,
		id, k.CredID, k.COSEKey, k.Alg, k.UVRequired, k.Name); err != nil {
		return classify(err)
	}
	return classify(tx.Commit())
}

// Lookup implements Store.
func (w *WellStore) Lookup(ctx context.Context, provider, subject string) (User, error) {
	u, err := scanUser(w.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM identity.users u WHERE u.provider = $1 AND u.subject = $2`, provider, subject))
	return w.withKeys(ctx, u, err)
}

// ByName implements Store.
func (w *WellStore) ByName(ctx context.Context, name string) (User, error) {
	u, err := scanUser(w.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM identity.users u WHERE u.name = $1`, name))
	return w.withKeys(ctx, u, err)
}

// List implements Store.
func (w *WellStore) List(ctx context.Context, provider string) ([]User, error) {
	rows, err := w.db.QueryContext(ctx, `SELECT `+userCols+` FROM identity.users u WHERE $1 = '' OR u.provider = $1 ORDER BY u.id`, provider)
	if err != nil {
		return nil, classify(err)
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, classify(rows.Err())
}

// Create implements Store: the user, its roles and a "created" event in one
// transaction.
func (w *WellStore) Create(ctx context.Context, nu NewUser, reason, source string) (User, error) {
	nu, err := checkNew(nu)
	if err != nil {
		return User{}, err
	}
	tx, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		return User{}, classify(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := insertUser(ctx, tx, nu, reason, source); err != nil {
		return User{}, err
	}
	if err := tx.Commit(); err != nil {
		return User{}, classify(err)
	}
	return w.ByName(ctx, Name(nu.Provider, nu.Subject))
}

// An hour's events are counted up to the Well's own clock, which stamps them:
// one written while that clock was ahead would else count until its time comes.

// CreateCapped implements Store: the provider's provider_state row is
// locked, the caps counted under the lock, and the user created in the
// same transaction.
func (w *WellStore) CreateCapped(ctx context.Context, nu NewUser, reason, source string, maxHour, maxTotal int, now time.Time) (User, error) {
	nu, err := checkNew(nu)
	if err != nil {
		return User{}, err
	}
	tx, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		return User{}, classify(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO identity.provider_state (provider) VALUES ($1) ON CONFLICT (provider) DO NOTHING`, nu.Provider); err != nil {
		return User{}, classify(err)
	}
	var one int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM identity.provider_state WHERE provider = $1 FOR UPDATE`, nu.Provider).Scan(&one); err != nil {
		return User{}, classify(err)
	}
	var hour, total int
	if err := tx.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM identity.events WHERE provider = $1 AND kind = 'created' AND at >= $2 AND at <= clock_timestamp()),
		(SELECT count(*) FROM identity.users WHERE provider = $1)`, nu.Provider, now.Add(-time.Hour)).Scan(&hour, &total); err != nil {
		return User{}, classify(err)
	}
	if hour >= maxHour {
		return User{}, ErrCapHour
	}
	if total >= maxTotal {
		return User{}, ErrCapTotal
	}
	if err := insertUser(ctx, tx, nu, reason, source); err != nil {
		return User{}, err
	}
	if err := tx.Commit(); err != nil {
		return User{}, classify(err)
	}
	return w.ByName(ctx, Name(nu.Provider, nu.Subject))
}

// CreatePublic implements Store: the shared "public" row of provider_state
// is locked first (every public creation takes it, in the same order),
// then the provider's; all three caps are counted under the locks.
func (w *WellStore) CreatePublic(ctx context.Context, nu NewUser, reason, source string, maxHour, maxTotal, maxPublic int, now time.Time) (User, error) {
	nu.Public = true
	nu, err := checkNew(nu)
	if err != nil {
		return User{}, err
	}
	tx, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		return User{}, classify(err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, p := range []string{"public", nu.Provider} {
		if _, err := tx.ExecContext(ctx, `INSERT INTO identity.provider_state (provider) VALUES ($1) ON CONFLICT (provider) DO NOTHING`, p); err != nil {
			return User{}, classify(err)
		}
		var one int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM identity.provider_state WHERE provider = $1 FOR UPDATE`, p).Scan(&one); err != nil {
			return User{}, classify(err)
		}
	}
	var public, hour, total int
	if err := tx.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM identity.users WHERE public),
		(SELECT count(*) FROM identity.events WHERE provider = $1 AND kind = 'created' AND at >= $2 AND at <= clock_timestamp()),
		(SELECT count(*) FROM identity.users WHERE provider = $1)`, nu.Provider, now.Add(-time.Hour)).Scan(&public, &hour, &total); err != nil {
		return User{}, classify(err)
	}
	switch {
	case public >= maxPublic:
		return User{}, ErrCapPublic
	case hour >= maxHour:
		return User{}, ErrCapHour
	case total >= maxTotal:
		return User{}, ErrCapTotal
	}
	if err := insertUser(ctx, tx, nu, reason, source); err != nil {
		return User{}, err
	}
	if err := tx.Commit(); err != nil {
		return User{}, classify(err)
	}
	return w.ByName(ctx, Name(nu.Provider, nu.Subject))
}

// DisableCapped implements Store: the provider's provider_state row is
// locked, the hour's disables counted under the lock, and the disable and
// its event written in the same transaction.
func (w *WellStore) DisableCapped(ctx context.Context, id int64, provider, reason, source string, max int, since, now time.Time) error {
	tx, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		return classify(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO identity.provider_state (provider) VALUES ($1) ON CONFLICT (provider) DO NOTHING`, provider); err != nil {
		return classify(err)
	}
	var one int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM identity.provider_state WHERE provider = $1 FOR UPDATE`, provider).Scan(&one); err != nil {
		return classify(err)
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM identity.events WHERE provider = $1 AND kind = 'disabled' AND reason = $2 AND at >= $3 AND at <= clock_timestamp()`, provider, reason, since).Scan(&n); err != nil {
		return classify(err)
	}
	if n >= max {
		return ErrCapDisable
	}
	var subject string
	err = tx.QueryRowContext(ctx, `UPDATE identity.users SET status = 'disabled', disabled_at = coalesce(disabled_at, $2) WHERE id = $1 RETURNING subject`, id, now).Scan(&subject)
	if err != nil {
		return classify(err)
	}
	if err := appendEvent(ctx, tx, Event{Provider: provider, Subject: subject, Kind: EventDisabled, Reason: reason, Source: source}); err != nil {
		return err
	}
	return classify(tx.Commit())
}

// DeleteIdlePublic implements Store through identity.delete_idle_public,
// the one delete identity_svc can cause.
func (w *WellStore) DeleteIdlePublic(ctx context.Context, provider string, before time.Time) ([]User, error) {
	rows, err := w.db.QueryContext(ctx, `SELECT provider, subject FROM identity.delete_idle_public($1, $2)`, provider, before)
	if err != nil {
		return nil, classify(err)
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.Provider, &u.Subject); err != nil {
			return nil, classify(err)
		}
		u.Name = Name(u.Provider, u.Subject)
		out = append(out, u)
	}
	return out, classify(rows.Err())
}

// SetRoles implements Store: the user's roles become exactly roles.
func (w *WellStore) SetRoles(ctx context.Context, id int64, roles []string) error {
	r, err := checkRoles(roles, false) // the bound for public users is the Well's trigger
	if err != nil {
		return err
	}
	tx, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		return classify(err)
	}
	defer func() { _ = tx.Rollback() }()
	var one int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM identity.users WHERE id = $1`, id).Scan(&one); err != nil {
		return classify(err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM identity.user_roles WHERE user_id = $1`, id); err != nil {
		return classify(err)
	}
	for _, role := range r {
		if _, err := tx.ExecContext(ctx, `INSERT INTO identity.user_roles (user_id, role) VALUES ($1, $2)`, id, role); err != nil {
			return classify(err)
		}
	}
	return classify(tx.Commit())
}

func (w *WellStore) update(ctx context.Context, q string, args ...any) error {
	res, err := w.db.ExecContext(ctx, q, args...)
	if err != nil {
		return classify(err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return classify(err)
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}

// Disable implements Store.
func (w *WellStore) Disable(ctx context.Context, id int64, at time.Time) error {
	return w.update(ctx, `UPDATE identity.users SET status = 'disabled', disabled_at = $2 WHERE id = $1`, id, at)
}

// Enable implements Store.
func (w *WellStore) Enable(ctx context.Context, id int64) error {
	return w.update(ctx, `UPDATE identity.users SET status = 'active', disabled_at = NULL WHERE id = $1`, id)
}

// RecordLogin implements Store in one statement: the row is changed only
// while it has no issuer or this one, so two issuers racing for an unbound
// row cannot both have it, and a bound row is never re-bound.
func (w *WellStore) RecordLogin(ctx context.Context, id int64, issuer string, at time.Time) error {
	if err := checkIssuer(issuer); err != nil {
		return err
	}
	err := w.update(ctx, `UPDATE identity.users SET last_login_at = $2, issuer = coalesce(issuer, $3) WHERE id = $1 AND (issuer IS NULL OR issuer = $3)`, id, at, issuer)
	if !errors.Is(err, ErrNotFound) {
		return err
	}
	// No row changed: nobody, or a person bound to another issuer.
	var one int
	qerr := classify(w.db.QueryRowContext(ctx, `SELECT 1 FROM identity.users WHERE id = $1`, id).Scan(&one))
	if errors.Is(qerr, ErrNotFound) {
		return qerr
	}
	if qerr != nil {
		// The write matched nothing and the Well will not say why. The
		// caller lets a login through when the Well merely does not
		// answer, so this must read as the refusal it most likely is.
		return fmt.Errorf("%w: no row changed and the account could not be read: %v", ErrIssuer, qerr)
	}
	return ErrIssuer
}

// CountCreatedSince implements Store.
func (w *WellStore) CountCreatedSince(ctx context.Context, provider string, since time.Time) (int, error) {
	var n int
	err := w.db.QueryRowContext(ctx, `SELECT count(*) FROM identity.events WHERE provider = $1 AND kind = 'created' AND at >= $2 AND at <= clock_timestamp()`, provider, since).Scan(&n)
	return n, classify(err)
}

// CountUsers implements Store.
func (w *WellStore) CountUsers(ctx context.Context, provider string) (int, error) {
	var n int
	err := w.db.QueryRowContext(ctx, `SELECT count(*) FROM identity.users WHERE provider = $1`, provider).Scan(&n)
	return n, classify(err)
}

// AppendEvent implements Store.
func (w *WellStore) AppendEvent(ctx context.Context, e Event) error {
	return appendEvent(ctx, w.db, e)
}

// insertUser writes a checked user, its roles and its created event.
func insertUser(ctx context.Context, tx *sql.Tx, nu NewUser, reason, source string) error {
	var id int64
	err := tx.QueryRowContext(ctx, `INSERT INTO identity.users (provider, subject, name, display_name, email, assurance, public, external_id, user_name, issuer, status, disabled_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11::text, CASE WHEN $11::text = 'disabled' THEN now() END) RETURNING id`,
		nu.Provider, nu.Subject, Name(nu.Provider, nu.Subject), nu.DisplayName, nu.Email, nu.Assurance, nu.Public, nullable(nu.ExternalID), nullable(nu.UserName), nullable(nu.Issuer), nu.status()).Scan(&id)
	if err != nil {
		return classify(err)
	}
	for _, r := range nu.Roles {
		if _, err := tx.ExecContext(ctx, `INSERT INTO identity.user_roles (user_id, role) VALUES ($1, $2)`, id, r); err != nil {
			return classify(err)
		}
	}
	return appendEvent(ctx, tx, Event{Provider: nu.Provider, Subject: nu.Subject, Kind: EventCreated, Reason: reason, Source: source})
}

// nullable is NULL for "".
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// ByID implements Store.
func (w *WellStore) ByID(ctx context.Context, id int64) (User, error) {
	u, err := scanUser(w.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM identity.users u WHERE u.id = $1`, id))
	return w.withKeys(ctx, u, err)
}

// FindSCIM implements Store: the attribute picks one of two fixed
// queries; the value is only ever a parameter.
func (w *WellStore) FindSCIM(ctx context.Context, provider, attr, value string) ([]User, error) {
	var q string
	switch attr {
	case AttrUserName:
		q = `SELECT ` + userCols + ` FROM identity.users u WHERE u.provider = $1 AND u.user_name = $2 ORDER BY u.id`
	case AttrExternalID:
		q = `SELECT ` + userCols + ` FROM identity.users u WHERE u.provider = $1 AND u.external_id = $2 ORDER BY u.id`
	default:
		return nil, fmt.Errorf("%w: attribute %q", ErrInvalid, attr)
	}
	rows, err := w.db.QueryContext(ctx, q, provider, value)
	if err != nil {
		return nil, classify(err)
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, classify(rows.Err())
}

// UpdateProfile implements Store.
func (w *WellStore) UpdateProfile(ctx context.Context, id int64, displayName, email, userName string) error {
	return w.update(ctx, `UPDATE identity.users SET display_name = $2, email = $3, user_name = $4 WHERE id = $1`, id, displayName, email, nullable(userName))
}

// Adopt implements Store. The row is changed only while it has no
// externalId (or this one already); the unique index on (provider,
// external_id) refuses another person's.
func (w *WellStore) Adopt(ctx context.Context, id int64, externalID string) error {
	if externalID == "" || len(externalID) > 255 {
		return fmt.Errorf("%w: an externalId is 1 to 255 bytes", ErrInvalid)
	}
	err := w.update(ctx, `UPDATE identity.users SET external_id = $2 WHERE id = $1 AND (external_id IS NULL OR external_id = $2)`, id, externalID)
	if !errors.Is(err, ErrNotFound) {
		return err
	}
	// No row changed: nobody, or a person who holds another externalId.
	if _, berr := w.ByID(ctx, id); berr != nil {
		return berr
	}
	return ErrExists
}

// ProviderState implements Store; a provider without a row has the zero
// state.
func (w *WellStore) ProviderState(ctx context.Context, provider string) (ProviderState, error) {
	var st ProviderState
	var set, paused sql.NullTime
	err := w.db.QueryRowContext(ctx, `SELECT scim_token_sha256, scim_token_set_at, scim_paused_at FROM identity.provider_state WHERE provider = $1`, provider).
		Scan(&st.TokenSHA256, &set, &paused)
	if errors.Is(err, sql.ErrNoRows) {
		return ProviderState{}, nil
	}
	if err != nil {
		return ProviderState{}, classify(err)
	}
	st.TokenSetAt, st.PausedAt = set.Time, paused.Time
	return st, nil
}

// SetSCIMToken implements Store.
func (w *WellStore) SetSCIMToken(ctx context.Context, provider string, sum []byte, at time.Time) error {
	if len(sum) != 32 {
		return fmt.Errorf("%w: a token hash is 32 bytes", ErrInvalid)
	}
	_, err := w.db.ExecContext(ctx, `INSERT INTO identity.provider_state (provider, scim_token_sha256, scim_token_set_at, updated_at) VALUES ($1, $2, $3, now())
		ON CONFLICT (provider) DO UPDATE SET scim_token_sha256 = EXCLUDED.scim_token_sha256, scim_token_set_at = EXCLUDED.scim_token_set_at, updated_at = now()`,
		provider, sum, at)
	return classify(err)
}

// SetPaused implements Store.
func (w *WellStore) SetPaused(ctx context.Context, provider string, at time.Time) error {
	var v any
	if !at.IsZero() {
		v = at
	}
	_, err := w.db.ExecContext(ctx, `INSERT INTO identity.provider_state (provider, scim_paused_at, updated_at) VALUES ($1, $2, now())
		ON CONFLICT (provider) DO UPDATE SET scim_paused_at = EXCLUDED.scim_paused_at, updated_at = now()`, provider, v)
	return classify(err)
}

// CountEvents implements Store.
func (w *WellStore) CountEvents(ctx context.Context, provider, kind, reason string, since time.Time) (int, error) {
	var n int
	err := w.db.QueryRowContext(ctx, `SELECT count(*) FROM identity.events WHERE provider = $1 AND kind = $2 AND reason = $3 AND at >= $4 AND at <= clock_timestamp()`, provider, kind, reason, since).Scan(&n)
	return n, classify(err)
}

type execer interface {
	ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error)
}

func appendEvent(ctx context.Context, x execer, e Event) error {
	if err := checkEvent(e); err != nil {
		return err
	}
	_, err := x.ExecContext(ctx, `INSERT INTO identity.events (provider, subject_sha256, kind, reason, source) VALUES ($1, $2, $3, $4, $5)`,
		e.Provider, SubjectHash(e.Provider, e.Subject), e.Kind, e.Reason, e.Source)
	return classify(err)
}
