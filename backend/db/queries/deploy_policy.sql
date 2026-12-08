-- The part of a stored service the deploy policy checks, with where it
-- belongs (deploypolicy.StoredService): its workspace (an org-shared
-- service's own, else its project's) and its server's name ("" is the
-- control-plane server).

-- name: GetPolicyService :one
SELECT s.id::text AS id, s.name, s.source_type, COALESCE(s.compose_content, '')::text AS compose_content,
       s.compose_repo_url, s.volumes, s.pre_deploy_commands,
       COALESCE(s.docker_image, '')::text AS docker_image, COALESCE(s.git_repo_url, '')::text AS git_repo_url,
       COALESCE(s.repository_id::text, '')::text AS repository_id,
       COALESCE(s.server_id::text, '')::text AS server_id, COALESCE(sv.name, '')::text AS server_name,
       COALESCE(o.id::text, '')::text AS org_id, COALESCE(o.name, '')::text AS org_name,
       COALESCE(p.id::text, '')::text AS project_id, COALESCE(p.name, '')::text AS project_name,
       COALESCE(e.name, '')::text AS environment_name,
       COALESCE((SELECT array_agg(d.hostname ORDER BY d.created_at) FROM domains d WHERE d.service_id = s.id), '{}')::text[] AS hostnames
FROM services s
LEFT JOIN environments e ON e.id = s.environment_id
LEFT JOIN projects p ON p.id = COALESCE(e.project_id, s.project_id)
LEFT JOIN organizations o ON o.id = CASE WHEN s.scope = 'org' THEN s.scoped_org_id ELSE p.org_id END
LEFT JOIN servers sv ON sv.id = s.server_id
WHERE s.id = $1;

-- name: ListPolicyServices :many
SELECT s.id::text AS id, s.name, s.source_type, COALESCE(s.compose_content, '')::text AS compose_content,
       s.compose_repo_url, s.volumes, s.pre_deploy_commands,
       COALESCE(s.docker_image, '')::text AS docker_image, COALESCE(s.git_repo_url, '')::text AS git_repo_url,
       COALESCE(s.repository_id::text, '')::text AS repository_id,
       COALESCE(s.server_id::text, '')::text AS server_id, COALESCE(sv.name, '')::text AS server_name,
       COALESCE(o.id::text, '')::text AS org_id, COALESCE(o.name, '')::text AS org_name,
       COALESCE(p.id::text, '')::text AS project_id, COALESCE(p.name, '')::text AS project_name,
       COALESCE(e.name, '')::text AS environment_name,
       COALESCE((SELECT array_agg(d.hostname ORDER BY d.created_at) FROM domains d WHERE d.service_id = s.id), '{}')::text[] AS hostnames
FROM services s
LEFT JOIN environments e ON e.id = s.environment_id
LEFT JOIN projects p ON p.id = COALESCE(e.project_id, s.project_id)
LEFT JOIN organizations o ON o.id = CASE WHEN s.scope = 'org' THEN s.scoped_org_id ELSE p.org_id END
LEFT JOIN servers sv ON sv.id = s.server_id
ORDER BY o.name NULLS LAST, p.name NULLS LAST, s.name;

-- A service's deploy policy exception, with who granted it. any_value
-- marks one granted before 0055, which covers by rule while its
-- allowed_values is NULL (0089).

-- name: GetPolicyException :one
SELECT x.service_id::text AS service_id, x.allowed_rules, x.reason, COALESCE(x.granted_by::text, '')::text AS granted_by,
       COALESCE(u.name, '')::text AS granted_by_name, COALESCE(u.email, '')::text AS granted_by_email,
       x.created_at, x.updated_at, x.allowed_values, x.any_value
FROM service_deploy_policy_exceptions x
LEFT JOIN users u ON u.id = x.granted_by
WHERE x.service_id = $1;

-- name: ListPolicyExceptions :many
SELECT x.service_id::text AS service_id, x.allowed_rules, x.reason, COALESCE(x.granted_by::text, '')::text AS granted_by,
       COALESCE(u.name, '')::text AS granted_by_name, COALESCE(u.email, '')::text AS granted_by_email,
       x.created_at, x.updated_at, x.allowed_values, x.any_value
FROM service_deploy_policy_exceptions x
LEFT JOIN users u ON u.id = x.granted_by;

-- name: GetPolicyExceptionForReplace :one
-- What a grant replaces, locked until it commits; its version is computed
-- from this. After LockServiceForReplace, which also holds off the first grant.
SELECT allowed_rules, updated_at FROM service_deploy_policy_exceptions
WHERE service_id = $1
FOR UPDATE;

-- name: UpsertPolicyException :exec
-- Granting again replaces the rules, the reason and the pinned values.
INSERT INTO service_deploy_policy_exceptions (service_id, allowed_rules, reason, granted_by, allowed_values)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (service_id) DO UPDATE
SET allowed_rules  = EXCLUDED.allowed_rules,
    reason         = EXCLUDED.reason,
    granted_by     = EXCLUDED.granted_by,
    allowed_values = EXCLUDED.allowed_values,
    any_value      = false,
    updated_at     = NOW();

-- name: RepinPolicyValues :execrows
-- Rewrites pinned fingerprints a deploy matched by their plain SHA-256 to
-- their HMAC (D-126): the values approved stay the same, so the rest of the
-- exception, its updated_at included, does too. Only a pin still holding
-- the old fingerprint changes.
UPDATE service_deploy_policy_exceptions e
SET allowed_values = (
    SELECT jsonb_agg(CASE WHEN m.new_fp IS NULL THEN a.v ELSE jsonb_set(a.v, '{fingerprint}', to_jsonb(m.new_fp)) END ORDER BY a.ord)
    FROM jsonb_array_elements(e.allowed_values) WITH ORDINALITY AS a(v, ord)
    LEFT JOIN (SELECT unnest(sqlc.arg(old_fps)::text[]) AS old_fp, unnest(sqlc.arg(new_fps)::text[]) AS new_fp) m
           ON m.old_fp = a.v->>'fingerprint'
)
WHERE e.service_id = sqlc.arg(service_id)
  AND EXISTS (SELECT 1 FROM jsonb_array_elements(e.allowed_values) AS x(v) WHERE x.v->>'fingerprint' = ANY(sqlc.arg(old_fps)::text[]));

-- name: GetPolicyCheck :one
-- The last check of a service's compose file: a deploy's or Check now's
-- for one from a repository, a save's for one stored in Toft.
SELECT c.commit_sha, c.checked_at, c.violations, c.unreviewed, c.source,
       COALESCE(c.checked_by::text, '')::text AS checked_by, COALESCE(u.name, '')::text AS checked_by_name,
       COALESCE(CASE WHEN c.findings_at = c.checked_at THEN c.allowlist_version END, '')::text AS allowlist_version
FROM service_deploy_policy_checks c LEFT JOIN users u ON u.id = c.checked_by
WHERE c.service_id = $1;

-- name: UpsertPolicyCheck :exec
-- checked_by is NULL but for Check now.
-- findings_at is checked_at as this release wrote it: a release before
-- 0093 rewrites checked_at and not the findings, which then read as not
-- checked (the version is read only while the two match).
INSERT INTO service_deploy_policy_checks (service_id, commit_sha, checked_at, violations, unreviewed, source, checked_by, allowlist_version, findings_at)
VALUES ($1, $2, NOW(), $3, $4, sqlc.arg(source), sqlc.narg(checked_by)::uuid, sqlc.arg(allowlist_version), NOW())
ON CONFLICT (service_id) DO UPDATE
SET commit_sha = EXCLUDED.commit_sha, checked_at = EXCLUDED.checked_at, violations = EXCLUDED.violations,
    unreviewed = EXCLUDED.unreviewed, source = EXCLUDED.source, checked_by = EXCLUDED.checked_by,
    allowlist_version = EXCLUDED.allowlist_version, findings_at = EXCLUDED.findings_at;

-- name: ListPolicyChecks :many
SELECT c.service_id::text AS service_id, c.commit_sha, c.checked_at, c.violations, c.unreviewed, c.source,
       COALESCE(c.checked_by::text, '')::text AS checked_by, COALESCE(u.name, '')::text AS checked_by_name,
       COALESCE(CASE WHEN c.findings_at = c.checked_at THEN c.allowlist_version END, '')::text AS allowlist_version
FROM service_deploy_policy_checks c LEFT JOIN users u ON u.id = c.checked_by;

-- name: ListInlineStacksToRecord :many
-- Compose stacks stored in Toft whose findings to record: those of an
-- environment (its variables changed), or every one whose row is missing,
-- from another allowlist or left from a repository (the panel's start).
-- Preview copies included: each deploys its own copy of the file.
SELECT s.id::text AS id
FROM services s
LEFT JOIN service_deploy_policy_checks c ON c.service_id = s.id
WHERE s.source_type = 'docker-compose' AND s.compose_repo_url = '' AND s.repository_id IS NULL
  AND (sqlc.narg(environment_id)::uuid IS NULL OR s.environment_id = sqlc.narg(environment_id)::uuid)
  AND (NOT sqlc.arg(only_stale)::bool OR c.unreviewed IS NULL OR c.source <> 'save' OR c.allowlist_version IS DISTINCT FROM sqlc.arg(allowlist_version)::text OR c.findings_at IS DISTINCT FROM c.checked_at)
ORDER BY s.id;

-- name: ListReviewStacks :many
-- Needs you's compose stacks: every compose service of the workspace (of
-- the instance when org_id is NULL) but preview copies, with its check
-- row's findings, allowlist version and source. unreviewed is NULL without
-- a row.
SELECT s.id::text AS id, s.name, (s.compose_repo_url <> '' OR s.repository_id IS NOT NULL)::bool AS from_repository,
       COALESCE(p.id::text, '')::text AS project_id, COALESCE(p.name, '')::text AS project_name,
       COALESCE(e.name, '')::text AS environment_name,
       COALESCE(o.id::text, '')::text AS org_id, COALESCE(o.name, '')::text AS org_name,
       c.unreviewed, COALESCE(CASE WHEN c.findings_at = c.checked_at THEN c.allowlist_version END, '')::text AS allowlist_version, c.checked_at,
       COALESCE(c.source, '')::text AS source
FROM services s
LEFT JOIN environments e ON e.id = s.environment_id
LEFT JOIN projects p ON p.id = COALESCE(e.project_id, s.project_id)
LEFT JOIN organizations o ON o.id = CASE WHEN s.scope = 'org' THEN s.scoped_org_id ELSE p.org_id END
LEFT JOIN service_deploy_policy_checks c ON c.service_id = s.id
WHERE s.source_type = 'docker-compose' AND s.preview_of IS NULL
  AND (sqlc.narg(org_id)::uuid IS NULL OR o.id = sqlc.narg(org_id)::uuid)
ORDER BY o.name, p.name NULLS LAST, s.name;

-- name: ListReviewGrants :many
-- The compose key grants Needs you matches the stacks' findings against:
-- the workspace's projects' (the instance's when org_id is NULL).
SELECT g.project_id::text AS project_id, g.key, g.fingerprint
FROM compose_key_grants g
JOIN projects p ON p.id = g.project_id
WHERE sqlc.narg(org_id)::uuid IS NULL OR p.org_id = sqlc.narg(org_id)::uuid;

-- name: ListServiceComposeKeyGrants :many
-- The grants of the project a service belongs to (a preview's copy is in
-- its original's project), with who granted each.
SELECT g.id::text AS id, g.key, g.fingerprint, g.value, g.reason, COALESCE(g.granted_by::text, '')::text AS granted_by,
       COALESCE(u.name, '')::text AS granted_by_name, COALESCE(u.email, '')::text AS granted_by_email, g.created_at
FROM compose_key_grants g
LEFT JOIN users u ON u.id = g.granted_by
WHERE g.project_id = (SELECT COALESCE(e.project_id, s.project_id) FROM services s
                      LEFT JOIN environments e ON e.id = s.environment_id WHERE s.id = sqlc.arg(service_id));

-- name: ListProjectComposeKeyGrants :many
-- A project's grants, newest first, a page at a time.
SELECT g.id::text AS id, g.key, g.fingerprint, g.value, g.reason, COALESCE(g.granted_by::text, '')::text AS granted_by,
       COALESCE(u.name, '')::text AS granted_by_name, COALESCE(u.email, '')::text AS granted_by_email, g.created_at
FROM compose_key_grants g
LEFT JOIN users u ON u.id = g.granted_by
WHERE g.project_id = sqlc.arg(project_id)
  AND (sqlc.narg(before_at)::timestamptz IS NULL
       OR (g.created_at, g.id) < (sqlc.narg(before_at)::timestamptz, sqlc.narg(before_id)::uuid))
ORDER BY g.created_at DESC, g.id DESC
LIMIT sqlc.arg(lim);

-- name: GetProjectOrg :one
-- '' when the project's workspace is gone (org_id is SET NULL).
SELECT COALESCE(org_id::text, '')::text AS org_id FROM projects WHERE id = $1;

-- name: InsertComposeKeyGrant :one
-- Nothing when the project already allows that value of the key.
WITH ins AS (
    INSERT INTO compose_key_grants (project_id, key, fingerprint, value, reason, granted_by)
    VALUES ($1, $2, $3, $4, $5, $6)
    ON CONFLICT ON CONSTRAINT compose_key_grants_project_key_value DO NOTHING
    RETURNING id, created_at, granted_by
)
SELECT ins.id::text AS id, ins.created_at,
       COALESCE(u.name, '')::text AS granted_by_name, COALESCE(u.email, '')::text AS granted_by_email
FROM ins LEFT JOIN users u ON u.id = ins.granted_by;

-- name: DeleteComposeKeyGrant :one
DELETE FROM compose_key_grants WHERE id = $1 AND project_id = $2
RETURNING key, value;
