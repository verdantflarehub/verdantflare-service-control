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
