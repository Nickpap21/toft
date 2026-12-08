-- 0093: every compose stack's allowlist findings on its check row
-- (private/plans/2026-12-02-compose-allowlist.md section 7 step 5).
-- schema.sql is the source of truth; Atlas applies it. This file records
-- the change and how to undo it.
--
-- service_deploy_policy_checks:
--   - unreviewed is nullable with no default: NULL is a stack no release
--     with the allowlist has checked. Production upgrades from v1.2.8,
--     which predates 0091, so Atlas adds the column NULL on every existing
--     row, and only a check by this release fills it.
--   - allowlist_version: composespec.AllowlistVersion of the release that
--     checked it. A row of another version reads as not checked since the
--     upgrade.
--   - findings_at: checked_at as this release wrote the findings. The
--     queries read the version only while the two match.
--   - source may be 'save': a compose file stored in Toft has a row too,
--     written when it or its variables are saved and at the panel's start.
--
-- Forward-only (D-63): the previous release (v1.2.8) knows none of the
-- four. A row it inserts after a rollback has a NULL unreviewed and
-- allowlist_version; a row it updates keeps this release's findings but
-- gets a new checked_at, so findings_at no longer matches. Either way this
-- release reads it as not checked, which it is. v1.2.8 reads rows only for
-- stacks from a repository, so it ignores those of stored files.
--
-- Locks: dropping NOT NULL and a default, and ADD COLUMN without a default,
-- rewrite nothing. Replacing the source CHECK reads every row once under
-- ACCESS EXCLUSIVE: one row per compose stack, a few hundred at most.

ALTER TABLE service_deploy_policy_checks
    ALTER COLUMN unreviewed DROP NOT NULL,
    ALTER COLUMN unreviewed DROP DEFAULT,
    ADD COLUMN IF NOT EXISTS allowlist_version TEXT,
    ADD COLUMN IF NOT EXISTS findings_at TIMESTAMPTZ,
    DROP CONSTRAINT IF EXISTS service_deploy_policy_checks_source_check,
    ADD CONSTRAINT service_deploy_policy_checks_source_check CHECK (source IN ('deploy', 'check', 'save'));

-- Rollback: none needed to run the previous release (above). To undo it by
-- hand, once no release writes 'save' or reads the version:
--   DELETE FROM service_deploy_policy_checks WHERE source = 'save';
--   UPDATE service_deploy_policy_checks SET unreviewed = '[]' WHERE unreviewed IS NULL;
--   ALTER TABLE service_deploy_policy_checks
--       ALTER COLUMN unreviewed SET DEFAULT '[]',
--       ALTER COLUMN unreviewed SET NOT NULL,
--       DROP COLUMN IF EXISTS allowlist_version,
--       DROP COLUMN IF EXISTS findings_at,
--       DROP CONSTRAINT IF EXISTS service_deploy_policy_checks_source_check,
--       ADD CONSTRAINT service_deploy_policy_checks_source_check CHECK (source IN ('deploy', 'check'));
