BEGIN;
CREATE TABLE IF NOT EXISTS control_style (
 style_id text PRIMARY KEY, revision bigint NOT NULL, draft jsonb NOT NULL,
 published_revision bigint, status text NOT NULL CHECK(status IN ('draft','active','withdrawn'))
);
CREATE TABLE IF NOT EXISTS control_style_snapshot (
 style_id text NOT NULL REFERENCES control_style(style_id), revision bigint NOT NULL,
 definition jsonb NOT NULL, created_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(style_id,revision)
);
CREATE TABLE IF NOT EXISTS control_style_receipt (
 actor text NOT NULL, operation text NOT NULL, request_id text NOT NULL,
 style_id text NOT NULL REFERENCES control_style(style_id), digest text NOT NULL, response jsonb NOT NULL,
 reason text NOT NULL, created_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(actor,operation,request_id)
);

-- Deployment uses a maintenance role. Match the application's existing owner.
DO $$
DECLARE target_owner TEXT; tbl TEXT;
BEGIN
 SELECT pg_get_userbyid(relowner) INTO STRICT target_owner FROM pg_class WHERE oid='control_repository_state'::regclass;
 FOREACH tbl IN ARRAY ARRAY['control_style','control_style_snapshot','control_style_receipt'] LOOP
  IF EXISTS (SELECT 1 FROM pg_class WHERE oid=to_regclass(tbl) AND pg_get_userbyid(relowner)<>target_owner) THEN
   EXECUTE format('ALTER TABLE %I OWNER TO %I',tbl,target_owner);
  END IF;
 END LOOP;
END $$;
COMMIT;
