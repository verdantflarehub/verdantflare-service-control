BEGIN;

ALTER TABLE control_repository_state
    ADD COLUMN IF NOT EXISTS scoped_mcp_tokens jsonb NOT NULL DEFAULT '{}';

-- Protect tokens already issued by a preview build, before an old writer
-- can see or re-encode them. The column and snapshot change atomically.
WITH existing AS (
    SELECT key, value
    FROM control_repository_state, jsonb_each(state->'mcpTokens')
    WHERE singleton AND (
        coalesce(value->>'organizationId', '') <> ''
        OR coalesce((value->>'revision')::numeric, 0) > 1
        OR coalesce(value->>'sealedSecret', '') <> ''
    )
)
UPDATE control_repository_state
SET scoped_mcp_tokens = (SELECT jsonb_object_agg(key, value) FROM existing) || scoped_mcp_tokens,
    state = jsonb_set(state, '{mcpTokens}', (state->'mcpTokens') - ARRAY(SELECT key FROM existing))
WHERE singleton AND EXISTS (SELECT FROM existing);

COMMIT;
