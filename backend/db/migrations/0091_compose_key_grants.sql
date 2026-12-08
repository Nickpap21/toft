-- 0091: compose key grants (private/plans/2026-12-02-compose-allowlist.md
-- section 3.6, step 3). schema.sql is the source of truth; Atlas applies it.
-- This file records the change and how to undo it.
--
-- compose_key_grants: an instance operator's allowance for a project to use
-- a compose key the allowlist hasn't reviewed, at one value. One row per
-- project, key and value (by fingerprint); the project's delete cascades.
-- service_deploy_policy_checks.unreviewed: what the last deploy of a
-- compose file from a repository found that a grant can allow, so an
-- operator can allow it without the file.
--
-- Additive (D-63): the previous release ignores both.
--
-- Locks: CREATE TABLE takes none on existing tables but the SHARE ROW
-- EXCLUSIVE its foreign keys take on projects and users, briefly. ADD COLUMN
-- with a constant default rewrites nothing; its CHECK reads every row once,
-- under ACCESS EXCLUSIVE: the table has a row per compose service that
-- deploys from a repository.

CREATE TABLE IF NOT EXISTS compose_key_grants (
    id          UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id  UUID        NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    key         TEXT        NOT NULL CHECK (char_length(key) BETWEEN 1 AND 200),
    fingerprint TEXT        NOT NULL CHECK (fingerprint ~ '^[0-9a-f]{64}$'),
    value       TEXT        NOT NULL CHECK (char_length(value) <= 65536),
    reason      TEXT        NOT NULL CHECK (char_length(btrim(reason)) BETWEEN 1 AND 1000),
    granted_by  UUID        REFERENCES users(id) ON DELETE SET NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT compose_key_grants_project_key_value UNIQUE (project_id, key, fingerprint)
);
ALTER TABLE service_deploy_policy_checks
    ADD COLUMN IF NOT EXISTS unreviewed JSONB NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(unreviewed) = 'array');

-- Rollback: none needed to run the previous release, which ignores both.
-- To drop them (contract.sql, once no release reads them):
--   DROP TABLE IF EXISTS compose_key_grants;
--   ALTER TABLE service_deploy_policy_checks DROP COLUMN IF EXISTS unreviewed;
