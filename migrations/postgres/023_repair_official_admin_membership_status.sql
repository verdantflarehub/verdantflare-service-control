BEGIN;

-- Backfill explicit active status on the verified pre-672dcf1 official
-- organization administrator membership so member listing, identity projection,
-- and controlled operator role grants observe consistent status facts.
-- Scoped strictly to the single verified CenterUser/LoginSubject record; reruns
-- after status is present match zero rows.
WITH repaired AS (
    SELECT
        jsonb_set(
            CASE
                WHEN (state ? 'assistantIdentityRevision')
                 AND (state->>'assistantIdentityRevision') ~ '^[1-9][0-9]*$'
                THEN jsonb_set(
                    state,
                    '{assistantIdentityRevision}',
                    to_jsonb(((state->>'assistantIdentityRevision')::numeric + 1)::text)
                )
                ELSE state
            END,
            '{users,00000000-0000-4000-8000-000000000001,Memberships}',
            (
                SELECT jsonb_agg(
                    CASE
                        WHEN m.val->>'organizationId' = 'org_verdantflare'
                         AND NOT (m.val ? 'status')
                        THEN m.val || '{"status":"正常"}'::jsonb
                        ELSE m.val
                    END
                    ORDER BY m.ord
                )
                FROM jsonb_array_elements(
                    state #> '{users,00000000-0000-4000-8000-000000000001,Memberships}'
                ) WITH ORDINALITY AS m(val, ord)
            )
        ) AS next_state
    FROM control_repository_state
    WHERE singleton = TRUE
      AND state #>> '{users,00000000-0000-4000-8000-000000000001,LoginSubject}' = '00000000-0000-4000-8000-000000000001'
      AND state #>> '{users,00000000-0000-4000-8000-000000000001,CenterUserID}' = 'cu_01HUB7C9Q'
      AND state #>> '{users,00000000-0000-4000-8000-000000000001,ActiveOrganizationID}' = 'org_verdantflare'
      AND (
          SELECT count(*)
          FROM jsonb_each(coalesce(state->'users', '{}'::jsonb)) AS u
          WHERE u.value->>'CenterUserID' = 'cu_01HUB7C9Q'
      ) = 1
      AND (
          SELECT count(*)
          FROM jsonb_array_elements(
              coalesce(state #> '{users,00000000-0000-4000-8000-000000000001,Memberships}', '[]'::jsonb)
          ) AS m
          WHERE m->>'organizationId' = 'org_verdantflare'
      ) = 1
      AND EXISTS (
          SELECT 1
          FROM jsonb_array_elements(
              coalesce(state #> '{users,00000000-0000-4000-8000-000000000001,Memberships}', '[]'::jsonb)
          ) AS m
          WHERE m->>'organizationId' = 'org_verdantflare'
            AND NOT (m ? 'status')
            AND coalesce(m->'roles', '[]'::jsonb) ? 'organization_admin'
      )
    FOR UPDATE
)
UPDATE control_repository_state AS s
SET state = repaired.next_state,
    updated_at = NOW()
FROM repaired
WHERE s.singleton = TRUE;

COMMIT;
