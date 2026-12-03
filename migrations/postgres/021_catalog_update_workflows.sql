BEGIN;

CREATE TABLE IF NOT EXISTS control_catalog_update (
    task_id TEXT PRIMARY KEY,
    organization_id TEXT NOT NULL,
    subject TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('app', 'model', 'skill')),
    request_id TEXT NOT NULL,
    environment TEXT NOT NULL CHECK (environment IN ('development', 'test', 'production')),
    state JSONB NOT NULL,
    UNIQUE (environment, organization_id, subject, kind, request_id)
);

DO $$
DECLARE target_owner TEXT;
BEGIN
    SELECT pg_get_userbyid(relowner) INTO target_owner
    FROM pg_class WHERE oid='control_repository_state'::regclass;
    IF (SELECT pg_get_userbyid(relowner) FROM pg_class WHERE oid='control_catalog_update'::regclass) <> target_owner THEN
        EXECUTE format('ALTER TABLE control_catalog_update OWNER TO %I', target_owner);
    END IF;
END $$;

COMMIT;
