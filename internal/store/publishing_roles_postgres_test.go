//go:build integration

package store

import (
	"context"
	"database/sql"
	"os"
	"testing"
)

func TestPostgresPublishingRoleMigration(t *testing.T) {
	connection := os.Getenv("ASSISTANT_TEST_DATABASE_URL")
	if connection == "" {
		t.Fatal("test database connection required")
	}
	db, err := sql.Open("pgx", connection)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	migration, err := os.ReadFile("../../migrations/postgres/024_rename_publishing_membership_roles.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []string{publishingRoleFixture, string(migration), publishingRoleAssertion, string(migration), publishingRoleAssertion} {
		if _, err := tx.Exec(step); err != nil {
			t.Fatal(err)
		}
	}
}

const publishingRoleFixture = `
SET LOCAL search_path TO pg_temp;
CREATE TEMP TABLE control_repository_state (singleton boolean, state jsonb, updated_at timestamptz);
INSERT INTO control_repository_state VALUES (true, '{
  "assistantIdentityRevision":"12","other":42,"users":{
    "a":{"Memberships":[{"organizationId":"one","roles":["member","api_ops_admin","model_publish","member","app_ops_admin"]},
                        {"organizationId":"two","status":"disabled","roles":["asset_publish","asset_ops_admin"]}]},
    "b":{"Memberships":[{"organizationId":"one","roles":["skill_ops_admin"]}]},
    "c":{"Memberships":null}
  }
}', now());
`

const publishingRoleAssertion = `
DO $check$
BEGIN
  IF (SELECT state FROM control_repository_state WHERE singleton) IS DISTINCT FROM '{
    "assistantIdentityRevision":"13","other":42,"users":{
      "a":{"Memberships":[{"organizationId":"one","roles":["member","model_publish","member","app_publish"]},
                          {"organizationId":"two","status":"disabled","roles":["asset_publish"]}]},
      "b":{"Memberships":[{"organizationId":"one","roles":["skill_publish"]}]},
      "c":{"Memberships":null}
    }
  }'::jsonb THEN
    RAISE EXCEPTION 'membership migration changed unexpected fields or revision';
  END IF;
END;
$check$;
`
