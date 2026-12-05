// Package storetest provisions disposable databases for integration tests.
package storetest

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// PrepareSkillVersions initializes a fresh loopback database and returns
// the maintenance connection and the restricted runtime DSN.
func PrepareSkillVersions(t *testing.T, ctx context.Context) (*sql.DB, string) {
	t.Helper()
	dsn := os.Getenv("CONTROL_SKILL_VERSION_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("remote disposable skill version database required")
	}
	const expectedDSN = "postgres://postgres@127.0.0.1:5432/control_skill_versions_test?sslmode=disable"
	if dsn != expectedDSN || os.Getenv("CONTROL_ALLOW_SKILL_VERSION_TEST_SCHEMA") != "true" {
		t.Fatal("explicit disposable schema permission required")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal("open disposable database failed")
	}
	t.Cleanup(func() { _ = db.Close() })
	var table sql.NullString
	if err = db.QueryRowContext(ctx, `SELECT to_regclass('public.control_repository_state')::text`).Scan(&table); err != nil {
		t.Fatal("probe disposable database failed")
	}
	if table.Valid {
		t.Fatal("refusing to mutate an already initialized database; supply a new disposable database")
	}
	migrationDirectory := os.Getenv("CONTROL_SKILL_VERSION_TEST_MIGRATIONS")
	if migrationDirectory == "" {
		migrationDirectory = "../../migrations/postgres"
	}
	files, err := filepath.Glob(filepath.Join(migrationDirectory, "*.sql"))
	if err != nil || len(files) < 22 {
		t.Fatal("source-bound migrations are required")
	}
	for _, name := range files {
		if strings.HasPrefix(filepath.Base(name), "022_") {
			// The disposable PostgreSQL sidecar owns this role. Existing legacy
			// tables belong to the non-superuser runtime; maintenance applies 022.
			if _, err = db.ExecContext(ctx, `CREATE ROLE vf_skill_version_runtime_fixture NOLOGIN; GRANT USAGE,CREATE ON SCHEMA public TO vf_skill_version_runtime_fixture;
DO $$ DECLARE r RECORD; BEGIN FOR r IN SELECT tablename FROM pg_tables WHERE schemaname='public' AND tablename LIKE 'control_%' LOOP EXECUTE format('ALTER TABLE public.%I OWNER TO vf_skill_version_runtime_fixture',r.tablename); END LOOP; END $$;`); err != nil {
				t.Fatal("disposable runtime role setup failed; refusing existing role collisions")
			}
		}
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal("read migration failed")
		}
		if _, err = db.ExecContext(ctx, string(raw)); err != nil {
			t.Fatalf("migration %s failed (%T)", filepath.Base(name), err)
		}
	}
	runtimeURL, err := url.Parse(expectedDSN)
	if err != nil {
		t.Fatal("invalid fixed disposable database URL")
	}
	query := runtimeURL.Query()
	query.Set("options", "-c role=vf_skill_version_runtime_fixture")
	runtimeURL.RawQuery = query.Encode()
	return db, runtimeURL.String()
}
