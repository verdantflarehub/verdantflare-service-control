-- Only counts and aggregate fingerprints leave the database.
BEGIN READ ONLY;
WITH snapshot AS (
    SELECT state, coalesce(to_jsonb(s)->'scoped_mcp_tokens', '{}'::jsonb) AS scoped
    FROM control_repository_state s WHERE singleton
), tokens AS (
    SELECT t.key, t.value, CASE
        WHEN t.value->>'revokedAt' IS NOT NULL THEN 'revoked'
        WHEN (t.value->>'expiresAt')::timestamptz <= now() THEN 'expired'
        ELSE 'active' END AS status
    FROM snapshot, jsonb_each(coalesce(state->'mcpTokens', '{}'::jsonb) || scoped) t
), memberships AS (
    SELECT u.key AS subject, m->>'organizationId' AS org, m->>'status' AS status,
           ARRAY(SELECT DISTINCT CASE role
               WHEN 'app_ops_admin' THEN 'app_publish'
               WHEN 'api_ops_admin' THEN 'model_publish'
               WHEN 'skill_ops_admin' THEN 'skill_publish'
               WHEN 'asset_ops_admin' THEN 'asset_publish'
               ELSE role END AS effective_role
               FROM jsonb_array_elements_text(CASE jsonb_typeof(m->'roles')
                   WHEN 'array' THEN m->'roles' ELSE '[]' END) role
               ORDER BY effective_role) AS roles
    FROM snapshot, jsonb_each(state->'users') u,
         jsonb_array_elements(CASE jsonb_typeof(u.value->'Memberships')
             WHEN 'array' THEN u.value->'Memberships' ELSE '[]' END) m
)
SELECT jsonb_build_object(
    'tokenCount',(SELECT count(*) FROM tokens),
    'tokenStates',(SELECT coalesce(jsonb_object_agg(status, n), '{}'::jsonb)
        FROM (SELECT status, count(*) AS n FROM tokens GROUP BY status) counts),
    'tokenGrantSHA256',(SELECT encode(sha256(convert_to(coalesce(jsonb_agg(jsonb_build_array(
        key, value->>'loginSubject', value->>'organizationId',
        coalesce(value->'scopes', jsonb_build_array(coalesce(nullif(value->>'purpose',''),'app_publish'))),
        value->>'expiresAt', value->>'revokedAt') ORDER BY key)::text,'[]'),'UTF8')), 'hex') FROM tokens),
    'membershipCount',(SELECT count(*) FROM memberships),
    'effectiveMembershipSHA256',(SELECT encode(sha256(convert_to(coalesce(jsonb_agg(
        jsonb_build_array(subject, org, status, roles) ORDER BY subject, org, status, roles)::text,'[]'),'UTF8')),'hex')
        FROM memberships)
);
ROLLBACK;
