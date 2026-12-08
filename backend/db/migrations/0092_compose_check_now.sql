-- 0092: Check now (private/plans/2026-12-02-compose-allowlist.md section 6
-- point 3, step 4). schema.sql is the source of truth; Atlas applies it.
-- This file records the change and how to undo it.
--
-- service_deploy_policy_checks.source and checked_by: whether the last
-- check of a compose file from a repository was a deploy's or Check now's,
-- and who ran Check now.
--
-- Additive (D-63): the previous release ignores both. A deploy on it
-- leaves a check's source and checked_by beside its own commit until the
-- next deploy on this release.
--
-- Locks: ADD COLUMN with a constant default rewrites nothing; the CHECK
-- reads every row once and the foreign key takes SHARE ROW EXCLUSIVE on
-- users, both briefly: the table has a row per compose service that deploys
-- from a repository.

ALTER TABLE service_deploy_policy_checks
    ADD COLUMN IF NOT EXISTS source TEXT NOT NULL DEFAULT 'deploy' CHECK (source IN ('deploy', 'check')),
    ADD COLUMN IF NOT EXISTS checked_by UUID REFERENCES users(id) ON DELETE SET NULL;

-- Rollback: none needed to run the previous release, which ignores both.
-- To drop them (contract.sql, once no release reads them):
--   ALTER TABLE service_deploy_policy_checks DROP COLUMN IF EXISTS checked_by, DROP COLUMN IF EXISTS source;
