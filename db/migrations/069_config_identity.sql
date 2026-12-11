-- SPDX-License-Identifier: GPL-3.0-or-later
-- Copyright (c) 2026 Stevie Bellis.
-- The Well: people who sign in with an adopter's own identity provider
-- (ADR-158, S-FEDERATE Phase 4), in unheaded_config; its roles are 068's.
-- Run as the superuser (MANIFEST flag): the database's owner cannot give
-- objects to identity_owner. Local users stay in the issuer's users file.
--
-- Shape:
--   schema identity   owned by the NOLOGIN role identity_owner. No grant to
--                     PUBLIC or any reader: the issuer is the only way in.
--   users             one row per person (external_id and user_name are
--                     SCIM's, unique per provider): (provider, subject) is who they
--                     are; name is '<provider>:<subject>', so it can never be
--                     a local user's name (local names hold no ':').
--                     display_name and email are for display only, never a
--                     key. Never deleted by the service: disabled.
--   user_roles        the Kingdom roles of a user. A public or OAuth-only
--                     user may hold observer or guest only (ADR-158 2a):
--                     a trigger refuses more, whoever asks.
--   user_keys         a federated admin's security keys (ADR-157): the
--                     credential and its algorithm, never a counter (the
--                     counters stay in the issuer's state directory). A
--                     credential id belongs to one user only.
--   provider_state    one row per provider: the SCIM token's SHA-256 and the
--                     pause of its writes (Phase 6).
--   events            append-only: what happened, to whom (a SHA-256 of the
--                     subject, never the subject), from where, and why.
--                     The caps on new accounts count its 'created' rows.
--
-- Lock plan: a new schema and new tables; nothing existing is touched.
-- Rollback, as a superuser: DROP SCHEMA identity CASCADE; then 068's.

CREATE SCHEMA IF NOT EXISTS identity AUTHORIZATION identity_owner;
REVOKE ALL ON SCHEMA identity FROM PUBLIC;

CREATE TABLE IF NOT EXISTS identity.users (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    provider      text        NOT NULL CHECK (provider ~ '^[a-z0-9][a-z0-9_-]{0,31}$'),
    subject       text        NOT NULL CHECK (char_length(subject) BETWEEN 1 AND 255),
    name          text        NOT NULL CHECK (name = provider || ':' || subject),
    display_name  text        NOT NULL DEFAULT '' CHECK (char_length(display_name) <= 255),
    email         text        NOT NULL DEFAULT '' CHECK (char_length(email) <= 320),
    status        text        NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    assurance     text        NOT NULL DEFAULT 'oidc' CHECK (assurance IN ('oidc', 'oauth')),
    public        boolean     NOT NULL DEFAULT false,
    external_id   text        CHECK (external_id IS NULL OR char_length(external_id) BETWEEN 1 AND 255),
    user_name     text        CHECK (user_name IS NULL OR char_length(user_name) BETWEEN 1 AND 255),
    created_at    timestamptz NOT NULL DEFAULT now(),
    last_login_at timestamptz,
    disabled_at   timestamptz,
    CHECK ((status = 'disabled') = (disabled_at IS NOT NULL)),
    UNIQUE (provider, subject),
    UNIQUE (name)
);
-- SCIM finds a user by its externalId within one provider (Phase 6).
CREATE UNIQUE INDEX IF NOT EXISTS users_provider_external_id ON identity.users (provider, external_id) WHERE external_id IS NOT NULL;
-- SCIM's userName (display and lookup only, never who a person is).
CREATE UNIQUE INDEX IF NOT EXISTS users_provider_user_name ON identity.users (provider, user_name) WHERE user_name IS NOT NULL;

CREATE TABLE IF NOT EXISTS identity.user_roles (
    user_id bigint NOT NULL REFERENCES identity.users(id) ON DELETE CASCADE,
    role    text   NOT NULL CHECK (role IN ('admin', 'operator', 'viewer', 'observer', 'guest')),
    PRIMARY KEY (user_id, role)
);

CREATE TABLE IF NOT EXISTS identity.user_keys (
    user_id     bigint      NOT NULL REFERENCES identity.users(id) ON DELETE CASCADE,
    cred_id     bytea       NOT NULL UNIQUE CHECK (octet_length(cred_id) BETWEEN 16 AND 1023),
    cose_key    bytea       NOT NULL CHECK (octet_length(cose_key) BETWEEN 32 AND 1024),
    alg         integer     NOT NULL CHECK (alg IN (-7, -8)),
    uv_required boolean     NOT NULL DEFAULT false,
    name        text        NOT NULL CHECK (char_length(name) BETWEEN 1 AND 64),
    added_at    timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, name)
);

CREATE TABLE IF NOT EXISTS identity.provider_state (
    provider          text PRIMARY KEY CHECK (provider ~ '^[a-z0-9][a-z0-9_-]{0,31}$'), -- well:ignore text-surrogate-pk the provider id from the host's providers file is the natural key; users and events name it
    scim_token_sha256 bytea CHECK (scim_token_sha256 IS NULL OR octet_length(scim_token_sha256) = 32),
    scim_token_set_at timestamptz,
    scim_paused_at    timestamptz,
    updated_at        timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS identity.events (
    id             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    at             timestamptz NOT NULL DEFAULT now(),
    provider       text        NOT NULL CHECK (char_length(provider) BETWEEN 1 AND 32),
    subject_sha256 bytea       NOT NULL CHECK (octet_length(subject_sha256) = 32),
    kind           text        NOT NULL CHECK (kind IN ('login', 'created', 'role', 'scim', 'refused', 'disabled', 'enabled', 'deleted', 'logout')), -- well:ignore open-vocabulary-check a closed audit vocabulary: pkg/identity checks the same nine, and a new kind comes with its own migration, never silently
    reason         text        NOT NULL DEFAULT '' CHECK (char_length(reason) <= 200),
    source         text        NOT NULL DEFAULT '' CHECK (char_length(source) <= 100)
);
-- The caps count a provider's 'created' rows in the last hour.
CREATE INDEX IF NOT EXISTS events_provider_kind_at ON identity.events (provider, kind, at);

-- A public or OAuth-only user holds observer or guest at most (ADR-158 2a):
-- refused on the role row, and on a user turned public or OAuth-only while
-- holding more.
CREATE OR REPLACE FUNCTION identity.user_roles_bounded() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path = pg_catalog
AS $$
BEGIN
    IF NEW.role NOT IN ('observer', 'guest') AND EXISTS (
        SELECT 1 FROM identity.users u WHERE u.id = NEW.user_id AND (u.public OR u.assurance = 'oauth')
    ) THEN
        RAISE EXCEPTION 'identity: a public or OAuth-only user may hold observer or guest only, not %', NEW.role
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END
$$;

CREATE OR REPLACE FUNCTION identity.users_bounded() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path = pg_catalog
AS $$
BEGIN
    IF (NEW.public OR NEW.assurance = 'oauth') AND EXISTS (
        SELECT 1 FROM identity.user_roles r WHERE r.user_id = NEW.id AND r.role NOT IN ('observer', 'guest')
    ) THEN
        RAISE EXCEPTION 'identity: a user holding more than observer cannot become public or OAuth-only'
            USING ERRCODE = 'check_violation';
    END IF;
    IF NEW.provider <> OLD.provider OR NEW.subject <> OLD.subject OR NEW.name <> OLD.name THEN
        RAISE EXCEPTION 'identity: who a user is never changes'
            USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NEW;
END
$$;

-- Public sign-in (ADR-158 2a): an account idle past its provider's
-- public.expire_after is deleted, with its roles and keys; its events stay.
-- The only delete identity_svc can cause, and only of public accounts: it
-- has no DELETE on users. Returns who went, for their sessions and events.
CREATE OR REPLACE FUNCTION identity.delete_idle_public(p_provider text, p_before timestamptz)
    RETURNS TABLE (provider text, subject text)
    LANGUAGE sql
    SECURITY DEFINER
    SET search_path = pg_catalog
AS $$
    DELETE FROM identity.users u
        WHERE u.public AND u.provider = p_provider AND coalesce(u.last_login_at, u.created_at) < p_before
        RETURNING u.provider, u.subject
$$;

CREATE OR REPLACE FUNCTION identity.events_append_only() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path = pg_catalog
AS $$
BEGIN
    RAISE EXCEPTION 'identity.events is append-only: % refused', TG_OP
        USING ERRCODE = 'restrict_violation';
END
$$;

DROP TRIGGER IF EXISTS user_roles_bounded ON identity.user_roles;
CREATE TRIGGER user_roles_bounded
    BEFORE INSERT OR UPDATE ON identity.user_roles
    FOR EACH ROW EXECUTE FUNCTION identity.user_roles_bounded();
DROP TRIGGER IF EXISTS users_bounded ON identity.users;
CREATE TRIGGER users_bounded
    BEFORE UPDATE ON identity.users
    FOR EACH ROW EXECUTE FUNCTION identity.users_bounded();
DROP TRIGGER IF EXISTS events_no_update_delete ON identity.events;
CREATE TRIGGER events_no_update_delete
    BEFORE UPDATE OR DELETE ON identity.events
    FOR EACH ROW EXECUTE FUNCTION identity.events_append_only();
DROP TRIGGER IF EXISTS events_no_truncate ON identity.events;
CREATE TRIGGER events_no_truncate
    BEFORE TRUNCATE ON identity.events
    FOR EACH STATEMENT EXECUTE FUNCTION identity.events_append_only();

ALTER TABLE identity.users OWNER TO identity_owner;
ALTER TABLE identity.user_roles OWNER TO identity_owner;
ALTER TABLE identity.user_keys OWNER TO identity_owner;
ALTER TABLE identity.provider_state OWNER TO identity_owner;
ALTER TABLE identity.events OWNER TO identity_owner;
ALTER FUNCTION identity.user_roles_bounded() OWNER TO identity_owner;
ALTER FUNCTION identity.users_bounded() OWNER TO identity_owner;
ALTER FUNCTION identity.events_append_only() OWNER TO identity_owner;
ALTER FUNCTION identity.delete_idle_public(text, timestamptz) OWNER TO identity_owner;
REVOKE ALL ON ALL TABLES IN SCHEMA identity FROM PUBLIC;
REVOKE ALL ON FUNCTION identity.user_roles_bounded() FROM PUBLIC;
REVOKE ALL ON FUNCTION identity.users_bounded() FROM PUBLIC;
REVOKE ALL ON FUNCTION identity.events_append_only() FROM PUBLIC;
REVOKE ALL ON FUNCTION identity.delete_idle_public(text, timestamptz) FROM PUBLIC;

GRANT USAGE ON SCHEMA identity TO identity_svc;
GRANT SELECT, INSERT, UPDATE ON identity.users TO identity_svc;
GRANT SELECT, INSERT, DELETE ON identity.user_roles TO identity_svc;
GRANT SELECT, INSERT, DELETE ON identity.user_keys TO identity_svc;
GRANT SELECT, INSERT, UPDATE ON identity.provider_state TO identity_svc;
GRANT SELECT, INSERT ON identity.events TO identity_svc;
GRANT EXECUTE ON FUNCTION identity.delete_idle_public(text, timestamptz) TO identity_svc;
