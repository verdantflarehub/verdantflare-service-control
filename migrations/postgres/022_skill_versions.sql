-- Explicit additive operator migration. OpenPostgres must not execute this DDL.
BEGIN;
CREATE TABLE IF NOT EXISTS control_skill_version_state (
    singleton BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (singleton),
    mode TEXT NOT NULL CHECK (mode IN ('legacy','prepared','active')),
    writes_paused BOOLEAN NOT NULL DEFAULT FALSE,
    sequence BIGINT NOT NULL DEFAULT 0,
    baseline_sha256 TEXT NOT NULL DEFAULT ''
);
INSERT INTO control_skill_version_state(singleton,mode) VALUES (TRUE,'legacy') ON CONFLICT DO NOTHING;
CREATE TABLE IF NOT EXISTS control_skill_version (
    version_key TEXT PRIMARY KEY,
    skill_id TEXT NOT NULL,
    package_version TEXT NOT NULL DEFAULT '',
    legacy_release_id TEXT NOT NULL DEFAULT '',
    release_id TEXT NOT NULL,
    metadata JSONB NOT NULL,
    CHECK ((package_version <> '') <> (legacy_release_id <> '')),
    UNIQUE(skill_id,package_version,legacy_release_id)
);
CREATE UNIQUE INDEX IF NOT EXISTS control_skill_version_source ON control_skill_version(release_id) WHERE package_version <> '';
CREATE TABLE IF NOT EXISTS control_skill_version_file (
    version_key TEXT NOT NULL REFERENCES control_skill_version(version_key),
    name TEXT NOT NULL,
    data BYTEA NOT NULL,
    PRIMARY KEY(version_key,name)
);
CREATE TABLE IF NOT EXISTS control_skill_version_status (
    version_key TEXT PRIMARY KEY REFERENCES control_skill_version(version_key),
    status TEXT NOT NULL CHECK (status IN ('candidate','published','withdrawn')),
    revision BIGINT NOT NULL,
    published_at TIMESTAMPTZ,
    withdrawn_at TIMESTAMPTZ
);
CREATE TABLE IF NOT EXISTS control_skill_version_pointer (
    skill_id TEXT PRIMARY KEY,
    state JSONB NOT NULL
);
CREATE TABLE IF NOT EXISTS control_skill_bundle_baseline (
    entry_id TEXT PRIMARY KEY,
    roots JSONB NOT NULL
);
CREATE TABLE IF NOT EXISTS control_skill_version_snapshot (
    sequence BIGINT PRIMARY KEY,
    receipt JSONB NOT NULL,
    pointers JSONB NOT NULL
);
CREATE TABLE IF NOT EXISTS control_skill_version_receipt (
    task_id TEXT PRIMARY KEY REFERENCES control_catalog_update(task_id),
    sequence BIGINT NOT NULL UNIQUE REFERENCES control_skill_version_snapshot(sequence),
    receipt JSONB NOT NULL
);
CREATE TABLE IF NOT EXISTS control_skill_version_audit (
    event_id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    action TEXT NOT NULL,
    actor_subject TEXT NOT NULL,
    organization_id TEXT NOT NULL,
    token_id TEXT NOT NULL DEFAULT '',
    object_id TEXT NOT NULL,
    evidence JSONB NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE OR REPLACE FUNCTION control_skill_version_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'immutable skill version evidence' USING ERRCODE='55000'; END;
$$;
DO $$ DECLARE name TEXT; BEGIN
    FOREACH name IN ARRAY ARRAY['control_skill_version','control_skill_version_file','control_skill_version_receipt','control_skill_version_snapshot'] LOOP
        IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname=name || '_immutable') THEN
            EXECUTE format('CREATE TRIGGER %I BEFORE UPDATE OR DELETE ON %I FOR EACH ROW EXECUTE FUNCTION control_skill_version_immutable()',name || '_immutable',name);
        END IF;
    END LOOP;
END $$;
-- This prevents accidental old-image writes, NOT a database owner security
-- boundary. The historical runtime role still owns these tables.
CREATE OR REPLACE FUNCTION control_skill_legacy_write_gate() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE mode TEXT; BEGIN
    SELECT s.mode INTO mode FROM control_skill_version_state s WHERE singleton=TRUE FOR SHARE;
    IF mode='active' AND current_setting('vf.skill_version_writer',TRUE) IS DISTINCT FROM 'v1' THEN
        RAISE EXCEPTION 'active skill version contract requires managed writer' USING ERRCODE='55000';
    END IF;
    IF TG_OP='DELETE' THEN RETURN OLD; ELSE RETURN NEW; END IF;
END $$;
DROP TRIGGER IF EXISTS control_skill_release_write_gate ON control_skill_release;
CREATE TRIGGER control_skill_release_write_gate BEFORE INSERT OR UPDATE OR DELETE ON control_skill_release
    FOR EACH ROW EXECUTE FUNCTION control_skill_legacy_write_gate();
DO $$
DECLARE target_owner TEXT; table_name TEXT; audit_sequence TEXT;
BEGIN
    SELECT pg_get_userbyid(relowner) INTO target_owner
      FROM pg_class WHERE oid='public.control_repository_state'::regclass;
    FOREACH table_name IN ARRAY ARRAY[
        'control_skill_version_state','control_skill_version','control_skill_version_file',
        'control_skill_version_status','control_skill_version_pointer','control_skill_bundle_baseline',
        'control_skill_version_snapshot','control_skill_version_receipt','control_skill_version_audit'
    ] LOOP
        EXECUTE format('ALTER TABLE public.%I OWNER TO %I',table_name,target_owner);
    END LOOP;
    audit_sequence:=pg_get_serial_sequence('public.control_skill_version_audit','event_id');
    IF audit_sequence IS NOT NULL THEN
        EXECUTE format('ALTER SEQUENCE %s OWNER TO %I',audit_sequence,target_owner);
    END IF;
END $$;
COMMIT;
