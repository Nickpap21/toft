-- 0089: an exception covers any value only when marked as granted before
-- values were kept. schema.sql is the source of truth; Atlas applies it.
-- This file records the change and how to undo it.
--
-- service_deploy_policy_exceptions.allowed_values NULL was read as "granted
-- before 0055: covers its rules at any value". Any row written without
-- values read the same way. any_value now carries that meaning, and NULL
-- alone approves nothing. Additive (D-63): the previous release never reads
-- the column and goes on reading NULL as any value.
--
-- The data step is premigrate.sql's: preview copies without values take
-- their original's (on every run: the previous release, back after a
-- rollback, copies without them), then, once, while the column is missing,
-- every row still without values is marked, a preview's copy never. It
-- adds the column itself, so Atlas finds it there.
--
-- Locks: ADD COLUMN with a constant default rewrites nothing; its ACCESS
-- EXCLUSIVE, taken under a 5 s lock_timeout, is held until the step's
-- updates commit. The table has a row per excepted service.

ALTER TABLE service_deploy_policy_exceptions ADD COLUMN IF NOT EXISTS any_value BOOLEAN NOT NULL DEFAULT false;

-- Rollback: none needed to run the previous release, which ignores the
-- column. The data step is not undone: the values the copies took are the
-- ones their originals had, and the marks say nothing to that release.
-- To drop the column (contract.sql, once no release reads it):
--   ALTER TABLE service_deploy_policy_exceptions DROP COLUMN IF EXISTS any_value;
