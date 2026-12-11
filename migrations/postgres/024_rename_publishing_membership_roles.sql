DO $migration$
DECLARE
    snapshot jsonb;
    membership record;
    renamed jsonb;
    changed boolean := false;
    mapping jsonb := '{"app_ops_admin":"app_publish","api_ops_admin":"model_publish","skill_ops_admin":"skill_publish","asset_ops_admin":"asset_publish"}';
    source_roles text[];
    target_roles text[];
    role_format text := coalesce(current_setting('verdantflare.publishing_role_format', true), 'current');
BEGIN
    IF role_format = 'legacy' THEN
        SELECT jsonb_object_agg(value, key) INTO mapping FROM jsonb_each_text(mapping);
    ELSIF role_format <> 'current' THEN
        RAISE EXCEPTION 'Unknown publishing role format';
    END IF;
    SELECT array_agg(key), array_agg(value) INTO source_roles, target_roles FROM jsonb_each_text(mapping);
    SELECT state INTO snapshot FROM control_repository_state WHERE singleton FOR UPDATE;
    FOR membership IN
        SELECT u.key AS subject, (m.pos - 1)::text AS idx, m.item->'roles' AS roles
        FROM jsonb_each(snapshot->'users') u
        CROSS JOIN LATERAL jsonb_array_elements(
            CASE jsonb_typeof(u.value->'Memberships') WHEN 'array' THEN u.value->'Memberships' ELSE '[]' END
        ) WITH ORDINALITY m(item, pos)
        WHERE jsonb_typeof(m.item->'roles') = 'array'
          AND m.item->'roles' ?| source_roles
    LOOP
        SELECT jsonb_agg(role ORDER BY pos) INTO renamed FROM (
            SELECT role, min(pos) AS pos FROM (
                SELECT coalesce(mapping->(r.item #>> '{}'), r.item) AS role, r.pos
                FROM jsonb_array_elements(membership.roles) WITH ORDINALITY r(item, pos)
            ) mapped
            GROUP BY role, CASE WHEN (role #>> '{}') = ANY(target_roles) THEN 0 ELSE pos END
        ) deduplicated;
        snapshot := jsonb_set(snapshot, ARRAY['users',membership.subject,'Memberships',membership.idx,'roles'], renamed);
        changed := true;
    END LOOP;
    IF changed THEN
        IF (snapshot->>'assistantIdentityRevision')::numeric > 0 THEN
            IF (snapshot->>'assistantIdentityRevision')::numeric >= 18446744073709551615 THEN
                RAISE EXCEPTION 'assistant identity revision exhausted';
            END IF;
            snapshot := jsonb_set(snapshot, '{assistantIdentityRevision}', to_jsonb(((snapshot->>'assistantIdentityRevision')::numeric + 1)::text));
        END IF;
        UPDATE control_repository_state SET state = snapshot, updated_at = now() WHERE singleton;
    END IF;
END;
$migration$;
