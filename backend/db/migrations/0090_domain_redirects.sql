-- 0090: domain redirects (www alias). schema.sql is the source of truth;
-- Atlas applies it. This file records the change and how to undo it.
--
-- A domain may send its visitors to another domain of the same service
-- (redirect_to), permanently or temporarily (redirect_permanent). The
-- composite foreign key keeps the target in the same service and refuses
-- deleting a target others redirect to (NO ACTION, checked at the end of
-- the statement, so a service's delete still removes source and target
-- together).
--
-- No chains or loops is the foreign key's third column: serves is whether
-- the row serves the app, redirect_to_serves is always true, and the key
-- pairs the two, so a target must serve, and a name others redirect to
-- can't start redirecting (its key would change under them). The
-- application checks the same first, for its error codes.
--
-- Locks: the first two ADD COLUMNs are metadata only (NULL, and a constant
-- default). The two stored generated columns rewrite the table, the UNIQUE
-- builds an index and the foreign key and CHECK scan it, under ACCESS
-- EXCLUSIVE and SHARE ROW EXCLUSIVE, on a table with a row per domain on
-- the instance: no CONCURRENTLY needed.

ALTER TABLE domains ADD COLUMN IF NOT EXISTS redirect_to UUID;
ALTER TABLE domains ADD COLUMN IF NOT EXISTS redirect_permanent BOOLEAN NOT NULL DEFAULT TRUE;
ALTER TABLE domains ADD COLUMN IF NOT EXISTS serves BOOLEAN GENERATED ALWAYS AS (redirect_to IS NULL) STORED;
ALTER TABLE domains ADD COLUMN IF NOT EXISTS redirect_to_serves BOOLEAN GENERATED ALWAYS AS (TRUE) STORED;
ALTER TABLE domains ADD CONSTRAINT domains_id_service_id_serves_key UNIQUE (id, service_id, serves);
ALTER TABLE domains ADD CONSTRAINT domains_redirect_to_fkey
    FOREIGN KEY (redirect_to, service_id, redirect_to_serves) REFERENCES domains (id, service_id, serves);
ALTER TABLE domains ADD CONSTRAINT domains_redirect_not_self CHECK (redirect_to <> id);

-- Rollback: none needed to run the previous release, which ignores all
-- four columns: a redirecting domain serves the app until this release is back,
-- and deleting a target answers 500 (the foreign key) instead of 409.
-- Applying an older schema.sql (a forced downgrade) needs
--   ALTER TABLE domains DROP CONSTRAINT domains_redirect_to_fkey;
-- first: atlas.hcl keeps foreign keys, and this one depends on the unique
-- key Atlas would drop.
-- To drop it all (contract.sql, once no release reads it):
--   ALTER TABLE domains DROP CONSTRAINT IF EXISTS domains_redirect_not_self;
--   ALTER TABLE domains DROP CONSTRAINT IF EXISTS domains_redirect_to_fkey;
--   ALTER TABLE domains DROP CONSTRAINT IF EXISTS domains_id_service_id_serves_key;
--   ALTER TABLE domains DROP COLUMN IF EXISTS redirect_to_serves;
--   ALTER TABLE domains DROP COLUMN IF EXISTS serves;
--   ALTER TABLE domains DROP COLUMN IF EXISTS redirect_permanent;
--   ALTER TABLE domains DROP COLUMN IF EXISTS redirect_to;
