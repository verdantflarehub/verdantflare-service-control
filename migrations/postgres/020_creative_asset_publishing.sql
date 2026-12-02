BEGIN;
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';
-- Additive migration: do not relabel legacy authorship or rewrite media.
ALTER TABLE control_creative_resource ALTER COLUMN image_data DROP NOT NULL;
DO $$
BEGIN
 IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='control_creative_resource'::regclass AND conname='control_creative_resource_status_check' AND position('draft' IN pg_get_constraintdef(oid))>0) THEN
  ALTER TABLE control_creative_resource DROP CONSTRAINT IF EXISTS control_creative_resource_status_check;
  ALTER TABLE control_creative_resource ADD CONSTRAINT control_creative_resource_status_check CHECK (status IN ('draft','active','withdrawn'));
 END IF;
END $$;
ALTER TABLE control_creative_resource
 ADD COLUMN IF NOT EXISTS publication_kind TEXT NOT NULL DEFAULT 'legacy_unclassified',
 ADD COLUMN IF NOT EXISTS rights_statement TEXT NOT NULL DEFAULT '',
 ADD COLUMN IF NOT EXISTS rights_evidence_url TEXT NOT NULL DEFAULT '',
 ADD COLUMN IF NOT EXISTS audience TEXT NOT NULL DEFAULT 'vf_org',
 ADD COLUMN IF NOT EXISTS current_publication_id TEXT NOT NULL DEFAULT '',
 ADD COLUMN IF NOT EXISTS cover_item_id TEXT NOT NULL DEFAULT '',
 ADD COLUMN IF NOT EXISTS video_item_id TEXT NOT NULL DEFAULT '';
ALTER TABLE control_creative_resource_item ADD COLUMN IF NOT EXISTS media_role TEXT NOT NULL DEFAULT 'image_item', ADD COLUMN IF NOT EXISTS removed_at TIMESTAMPTZ, ADD COLUMN IF NOT EXISTS upload_id TEXT NOT NULL DEFAULT '';
CREATE TABLE IF NOT EXISTS control_creative_publication (
 publication_id TEXT PRIMARY KEY,
 resource_id TEXT NOT NULL REFERENCES control_creative_resource(resource_id),
 revision INTEGER NOT NULL,
 snapshot JSONB NOT NULL,
 created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
 UNIQUE(resource_id,revision)
);
CREATE TABLE IF NOT EXISTS control_creative_asset_request (
 subject TEXT NOT NULL, organization_id TEXT NOT NULL, operation TEXT NOT NULL,
 request_id TEXT NOT NULL, payload_hash TEXT NOT NULL, response JSONB NOT NULL,
 PRIMARY KEY(subject,organization_id,operation,request_id)
);
CREATE TABLE IF NOT EXISTS control_creative_asset_audit (
 id BIGSERIAL PRIMARY KEY, resource_id TEXT NOT NULL REFERENCES control_creative_resource(resource_id),
 operation TEXT NOT NULL, subject TEXT NOT NULL, token_id TEXT NOT NULL DEFAULT '',
 request_id TEXT NOT NULL, revision INTEGER NOT NULL, reason TEXT NOT NULL DEFAULT '',
 created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE TABLE IF NOT EXISTS control_creative_asset_upload (
 upload_id TEXT PRIMARY KEY, resource_id TEXT NOT NULL REFERENCES control_creative_resource(resource_id),
 subject TEXT NOT NULL, organization_id TEXT NOT NULL, media_role TEXT NOT NULL,
 mime TEXT NOT NULL, size_bytes BIGINT NOT NULL CHECK(size_bytes > 0 AND size_bytes <= 33554432),
 sha256 TEXT NOT NULL, status TEXT NOT NULL CHECK(status IN ('prepared','uploading','verified','consumed','expired','failed')),
 expires_at TIMESTAMPTZ NOT NULL, lease_until TIMESTAMPTZ, data BYTEA,
 created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS control_creative_asset_upload_quota ON control_creative_asset_upload(organization_id,status,expires_at);
CREATE INDEX IF NOT EXISTS control_creative_asset_audit_resource ON control_creative_asset_audit(resource_id,id DESC);
CREATE INDEX IF NOT EXISTS control_creative_asset_ops ON control_creative_resource(organization_id,media_type,created_at DESC,resource_id DESC);

DO $$
DECLARE target_owner TEXT; tbl TEXT;
BEGIN
 SELECT pg_get_userbyid(relowner) INTO target_owner FROM pg_class WHERE oid='control_repository_state'::regclass;
 FOREACH tbl IN ARRAY ARRAY['control_creative_publication','control_creative_asset_request','control_creative_asset_audit','control_creative_asset_upload'] LOOP
  IF EXISTS (SELECT 1 FROM pg_class WHERE oid=to_regclass(tbl) AND pg_get_userbyid(relowner)<>target_owner) THEN
   EXECUTE format('ALTER TABLE %I OWNER TO %I',tbl,target_owner);
  END IF;
 END LOOP;
END $$;
COMMIT;
