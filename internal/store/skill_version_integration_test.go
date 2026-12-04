package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"github.com/verdantflarehub/verdantflare-service-control/internal/skillrelease"
)

// This suite is opt-in and requires a NEW disposable database. It is not run
// by local lightweight checks and must never point at a customer database.
func TestSkillVersionTransactionsPostgres(t *testing.T) {
	dsn := os.Getenv("CONTROL_SKILL_VERSION_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("remote disposable skill version database required")
	}
	parsed, err := url.Parse(dsn)
	if err != nil || !strings.HasSuffix(parsed.Path, "_skill_versions_test") || os.Getenv("CONTROL_ALLOW_SKILL_VERSION_TEST_SCHEMA") != "true" {
		t.Fatal("explicit disposable schema permission required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal("open disposable database failed")
	}
	defer db.Close()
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
	runtimeURL := *parsed
	query := runtimeURL.Query()
	query.Set("options", "-c role=vf_skill_version_runtime_fixture")
	runtimeURL.RawQuery = query.Encode()
	repo, err := OpenPostgres(runtimeURL.String(), 5, 2, time.Now())
	if err != nil {
		t.Fatal("initialize disposable repository failed")
	}
	defer repo.Close()
	if err = repo.CheckSkillVersionStorage(ctx); err != nil {
		t.Fatal("non-superuser version schema access failed")
	}
	var superuser bool
	if err = repo.db.QueryRowContext(ctx, `SELECT rolsuper FROM pg_roles WHERE rolname=current_user`).Scan(&superuser); err != nil || superuser {
		t.Fatal("validation is not using a non-superuser runtime role")
	}
	const subject = "00000000-0000-4000-8000-000000000001"
	actor := domain.CatalogUpdateActor{Subject: subject, OrganizationID: "org_verdantflare", Role: "skill_ops_admin", Purpose: "skill_publish", Environment: "test"}
	if _, _, err = repo.GrantSkillOperator(ctx, subject, actor.OrganizationID); err != nil {
		t.Fatal(err)
	}
	const memberSubject = "00000000-0000-4000-8000-000000000002"
	memberOrg, err := repo.CreateManagedOrganization(ctx, domain.Organization{OrganizationID: "org_skill_version_members", Name: "Disposable member fixture"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = repo.BindLoginUser(ctx, memberOrg.Organization.OrganizationID, memberSubject, "member@skill-version.example.invalid", "成员"); err != nil {
		t.Fatal(err)
	}
	assertStatus := func(err error, status int) {
		t.Helper()
		var failure *domain.Error
		if !errors.As(err, &failure) || failure.Status != status {
			t.Fatalf("expected typed status %d, got %T", status, err)
		}
	}
	for _, id := range []string{"vf-version-child", "vf-version-root", "vf-version-other"} {
		if _, err = repo.CreateSkillEntry(ctx, domain.SkillCatalogEntry{EntryID: id, Kind: "skill", Visibility: "listed", Name: id, Summary: "fixture", Description: "fixture", Category: "test"}, subject, actor.OrganizationID); err != nil {
			t.Fatal(err)
		}
	}
	file := func(id string) domain.SkillReleaseFile {
		data := []byte("synthetic-store-file:" + id)
		return domain.SkillReleaseFile{Name: id + ".zip", Kind: "package", SkillID: id, Data: data, Size: int64(len(data)), SHA256: sha256Bytes(data)}
	}
	legacy := domain.SkillRelease{ReleaseID: "fixture-legacy", Stage: "integration-candidate", Authentication: "unsigned", ArchiveSHA256: strings.Repeat("a", 64), ManifestSHA256: strings.Repeat("b", 64), Files: []domain.SkillReleaseFile{file("vf-version-child"), file("vf-version-root"), file("vf-version-other")}}
	for _, name := range []string{"Install.md", "USER-SKILLS.md"} {
		data := []byte(name)
		legacy.Files = append(legacy.Files, domain.SkillReleaseFile{Name: name, Kind: "guide", Data: data, Size: int64(len(data)), SHA256: sha256Bytes(data)})
	}
	legacyActor := domain.SkillReleaseActor{Subject: subject, OrganizationID: actor.OrganizationID}
	if _, _, err = repo.CreateSkillRelease(ctx, legacy, legacyActor); err != nil {
		t.Fatal(err)
	}
	if _, err = repo.SetSkillReleaseStatus(ctx, legacy.ReleaseID, "published", "", legacyActor); err != nil {
		t.Fatal(err)
	}
	prepared, err := repo.PrepareSkillVersions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// A failed baseline is NOT silently ignored. Operator-only audited abort
	// supplies a genuine terminal state before the zero-in-flight cutover.
	abortCandidate := json.RawMessage(`{"expectedRevision":999,"patch":{"summary":"invalid fixture"}}`)
	failedTask, err := repo.CreateCatalogUpdate(ctx, actor, domain.CatalogUpdate{ID: "cupt_ffffffffffffffffffffffffffffffff", RequestID: "fixture-failed-baseline", Kind: "skill", ObjectID: "vf-version-root", Operation: "skill.editorial", Candidate: abortCandidate, Environment: "test", Stage: domain.CatalogUpdateBaseline, CreatedAt: time.Now(), UpdatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = repo.ActivateSkillVersions(ctx, prepared.BaselineSHA256, true); err == nil {
		t.Fatal("nonterminal baseline was silently ignored")
	}
	if _, err = repo.AbortUnappliedSkillUpdate(ctx, failedTask.ID, failedTask.RequestID, "fixture admission failure", false); err == nil {
		t.Fatal("task abort did not require operator drain assertion")
	}
	if _, err = repo.AbortUnappliedSkillUpdate(ctx, failedTask.ID, failedTask.RequestID, "fixture admission failure", true); err != nil {
		t.Fatal(err)
	}
	if _, err = repo.RunCatalogAction(ctx, actor, "skill", failedTask.ID, func(context.Context, *domain.CatalogUpdate) error {
		t.Fatal("aborted task reached a write callback")
		return nil
	}); err == nil {
		t.Fatal("aborted task resumed")
	}
	if _, err = repo.ActivateSkillVersions(ctx, prepared.BaselineSHA256, false); err == nil {
		t.Fatal("activation did not require old-writer drain")
	}
	if _, err = repo.ActivateSkillVersions(ctx, prepared.BaselineSHA256, true); err != nil {
		t.Fatal(err)
	}
	if _, err = repo.db.ExecContext(ctx, `UPDATE control_skill_release SET status='withdrawn' WHERE release_id=$1`, legacy.ReleaseID); err == nil {
		t.Fatal("old code bypassed active database write gate")
	}
	legacyChild, err := versionLookup(ctx, repo.db)(domain.SkillVersionRef{SkillID: "vf-version-child", LegacyReleaseID: legacy.ReleaseID})
	if err != nil {
		t.Fatal(err)
	}
	newVersion := func(id, version string, deps ...domain.SkillVersionRef) domain.SkillVersion {
		pkg := file(id)
		f := []domain.SkillReleaseFile{pkg}
		for _, guide := range legacy.Files {
			if guide.Kind == "guide" {
				f = append(f, guide)
			}
		}
		return domain.SkillVersion{Ref: domain.SkillVersionRef{SkillID: id, PackageVersion: version, SHA256: pkg.SHA256}, ReleaseID: skillrelease.VersionReleaseID(id, version), ArchiveSHA256: strings.Repeat("c", 64), ManifestSHA256: strings.Repeat("d", 64), SourceLockSHA256: strings.Repeat("e", 64), Dependencies: deps, Files: f}
	}
	register := func(v domain.SkillVersion) domain.SkillVersion {
		t.Helper()
		saved, _, err := repo.RegisterSkillVersion(ctx, actor, v)
		if err != nil {
			t.Fatal(err)
		}
		return saved
	}
	child := register(newVersion("vf-version-child", "1.0.0"))
	root := register(newVersion("vf-version-root", "1.0.0", legacyChild.Ref))
	if same, created, err := repo.RegisterSkillVersion(ctx, actor, newVersion("vf-version-root", "1.0.0", legacyChild.Ref)); err != nil || created || same.ContentSHA256 != root.ContentSHA256 {
		t.Fatal("registration idempotency failed")
	}
	changed := newVersion("vf-version-root", "1.0.0", legacyChild.Ref)
	changed.ArchiveSHA256 = strings.Repeat("f", 64)
	if _, _, err = repo.RegisterSkillVersion(ctx, actor, changed); err == nil {
		t.Fatal("same identity different archive accepted")
	}
	serial := 0
	createTask := func(v domain.SkillVersion, revision int64, operation string, mutate func(*domain.SkillVersionOperation)) domain.CatalogUpdate {
		t.Helper()
		serial++
		input := domain.SkillVersionOperation{PackageVersion: v.Ref.PackageVersion, ExpectedRevision: &revision, ContentSHA256: v.ContentSHA256}
		if operation == "skill.version.publish" {
			input.ReleaseID, input.ArchiveSHA256 = v.ReleaseID, v.ArchiveSHA256
		}
		if mutate != nil {
			mutate(&input)
		}
		raw, _ := json.Marshal(input)
		task, err := repo.CreateCatalogUpdate(ctx, actor, domain.CatalogUpdate{ID: fmt.Sprintf("cupt_%032x", serial), RequestID: fmt.Sprintf("fixture-request-%032x", serial), Kind: "skill", ObjectID: v.Ref.SkillID, Operation: operation, Candidate: raw, Environment: "test", Stage: domain.CatalogUpdateBaseline, CreatedAt: time.Now(), UpdatedAt: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	run := func(task domain.CatalogUpdate) (domain.CatalogUpdate, error) {
		var err error
		for range 3 {
			task, err = repo.RunSkillVersionAction(ctx, actor, task.ID)
			if err != nil || task.Stage == domain.CatalogUpdateVerified {
				return task, err
			}
		}
		return task, fmt.Errorf("not verified")
	}
	// Two independent skills use the same global sequence without 429/503
	// try-lock failures. Permission checks and all writes share one connection.
	childTask, rootTask := createTask(child, 1, "skill.version.publish", nil), createTask(root, 1, "skill.version.publish", nil)
	var wg sync.WaitGroup
	failures := make(chan error, 2)
	for _, task := range []domain.CatalogUpdate{childTask, rootTask} {
		wg.Add(1)
		go func(task domain.CatalogUpdate) { defer wg.Done(); _, err := run(task); failures <- err }(task)
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		if err != nil {
			t.Fatal(err)
		}
	}
	install, err := repo.SkillVersionInstallPlan(ctx, subject, "vf-version-root", "1.0.0", "")
	if err != nil {
		t.Fatal(err)
	}
	if !install.Available || len(install.Packages) != 2 || install.Packages[0].Ref != legacyChild.Ref {
		t.Fatal("fixed legacy dependency floated")
	}
	download, err := repo.DownloadSkillVersionFile(ctx, subject, "vf-version-root", "1.0.0", "vf-version-root.zip")
	if err != nil || sha256Bytes(download.Data) != root.Ref.SHA256 {
		t.Fatal("fixed byte download failed")
	}
	var downloadOrganization string
	if err = repo.db.QueryRowContext(ctx, `SELECT organization_id FROM control_skill_version_audit WHERE action='download' ORDER BY event_id DESC LIMIT 1`).Scan(&downloadOrganization); err != nil || downloadOrganization != actor.OrganizationID {
		t.Fatal("download audit lost the authenticated organization")
	}
	if _, err = repo.SkillVersionInstallPlan(ctx, memberSubject, "vf-version-root", "1.0.0", ""); err != nil {
		t.Fatal("ordinary member cannot read a published fixed plan")
	}
	if f, err := repo.DownloadSkillVersionFile(ctx, memberSubject, "vf-version-root", "1.0.0", "vf-version-root.zip"); err != nil || sha256Bytes(f.Data) != root.Ref.SHA256 {
		t.Fatal("ordinary member fixed bytes differ")
	}
	if err = repo.db.QueryRowContext(ctx, `SELECT organization_id FROM control_skill_version_audit WHERE action='download' ORDER BY event_id DESC LIMIT 1`).Scan(&downloadOrganization); err != nil || downloadOrganization != memberOrg.Organization.OrganizationID {
		t.Fatal("ordinary member download audit used the operator organization")
	}
	beforeDenied, err := repo.SkillVersionState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	forged := actor
	forged.Subject, forged.OrganizationID = memberSubject, memberOrg.Organization.OrganizationID
	_, _, err = repo.RegisterSkillVersion(ctx, forged, newVersion("vf-version-root", "9.0.0"))
	assertStatus(err, 403)
	wrongScope := actor
	wrongScope.OrganizationID = memberOrg.Organization.OrganizationID
	_, _, err = repo.RegisterSkillVersion(ctx, wrongScope, newVersion("vf-version-root", "9.0.0"))
	assertStatus(err, 403)
	invalidToken := actor
	invalidToken.TokenID = "fixture-nonexistent-token"
	_, _, err = repo.RegisterSkillVersion(ctx, invalidToken, newVersion("vf-version-root", "9.0.0"))
	assertStatus(err, 401)
	_, err = repo.SkillVersionInstallPlan(ctx, "fixture-unbound", "vf-version-root", "1.0.0", "")
	assertStatus(err, 403)
	frozen := memberOrg.Organization
	frozen.Status = "冻结"
	memberOrg, err = repo.UpdateManagedOrganization(ctx, frozen.OrganizationID, frozen, nil, frozen.EntitlementVersion)
	if err != nil {
		t.Fatal(err)
	}
	_, err = repo.SkillVersionInstallPlan(ctx, memberSubject, "vf-version-root", "1.0.0", "")
	assertStatus(err, 403)
	_, err = repo.DownloadSkillVersionFile(ctx, memberSubject, "vf-version-root", "1.0.0", "vf-version-root.zip")
	assertStatus(err, 403)
	unfrozen := memberOrg.Organization
	unfrozen.Status = "正常"
	if _, err = repo.UpdateManagedOrganization(ctx, unfrozen.OrganizationID, unfrozen, nil, unfrozen.EntitlementVersion); err != nil {
		t.Fatal(err)
	}
	dependencyEntry, err := repo.SkillEntry(ctx, "vf-version-child")
	if err != nil {
		t.Fatal(err)
	}
	for _, visibility := range []string{"draft", "hidden", "paused"} {
		dependencyEntry.Visibility = visibility
		dependencyEntry, err = repo.UpdateSkillEntryCAS(ctx, dependencyEntry.EntryID, dependencyEntry.Revision, dependencyEntry, subject, actor.OrganizationID)
		if err != nil {
			t.Fatal(err)
		}
		_, err = repo.SkillVersionInstallPlan(ctx, memberSubject, "vf-version-root", "1.0.0", "")
		assertStatus(err, 403)
		_, err = repo.DownloadSkillVersionFile(ctx, memberSubject, "vf-version-root", "1.0.0", "vf-version-root.zip")
		assertStatus(err, 403)
	}
	dependencyEntry.Visibility = "listed"
	if _, err = repo.UpdateSkillEntryCAS(ctx, dependencyEntry.EntryID, dependencyEntry.Revision, dependencyEntry, subject, actor.OrganizationID); err != nil {
		t.Fatal(err)
	}
	afterDenied, err := repo.SkillVersionState(ctx)
	if err != nil || beforeDenied.Sequence != afterDenied.Sequence {
		t.Fatal("permission rejection changed the publication sequence")
	}
	_, err = repo.SkillVersionByRelease(ctx, skillrelease.VersionReleaseID("vf-version-root", "9.0.0"))
	assertStatus(err, 404)
	t.Log("ordinary member fixed bytes; forged role/scope/token, unbound/frozen member and hidden dependency fail closed")
	// Crash/retry after apply: reset only the task phase, preserving the durable
	// business receipt, then move the live pointer using a different task.
	root2 := register(newVersion("vf-version-root", "2.0.0", legacyChild.Ref))
	root2Task := createTask(root2, 2, "skill.version.publish", nil)
	if _, err = run(root2Task); err != nil {
		t.Fatal(err)
	}
	var taskRaw []byte
	if err = db.QueryRowContext(ctx, `SELECT state FROM control_catalog_update WHERE task_id=$1`, rootTask.ID).Scan(&taskRaw); err != nil {
		t.Fatal(err)
	}
	var original domain.CatalogUpdate
	if err = json.Unmarshal(taskRaw, &original); err != nil {
		t.Fatal(err)
	}
	original.Stage = domain.CatalogUpdateReady
	taskRaw, _ = json.Marshal(original)
	if _, err = db.ExecContext(ctx, `UPDATE control_catalog_update SET state=$2 WHERE task_id=$1`, original.ID, taskRaw); err != nil {
		t.Fatal(err)
	}
	beforeRetry, err := repo.SkillVersionState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = run(original); err != nil {
		t.Fatal("receipt recovery checked the later current pointer")
	}
	afterRetry, err := repo.SkillVersionState(ctx)
	if err != nil || beforeRetry.Sequence != afterRetry.Sequence {
		t.Fatal("recovery replayed a business side effect")
	}
	legacyRoot, err := versionLookup(ctx, repo.db)(domain.SkillVersionRef{SkillID: "vf-version-root", LegacyReleaseID: legacy.ReleaseID})
	if err != nil {
		t.Fatal(err)
	}
	for index, target := range []domain.SkillVersion{root, root2, legacyRoot, root2} {
		rollback := createTask(target, int64(3+index), "skill.version.rollback", func(input *domain.SkillVersionOperation) {
			if target.Ref.LegacyReleaseID != "" {
				input.LegacyReleaseID = target.Ref.LegacyReleaseID
			}
		})
		if _, err = run(rollback); err != nil {
			t.Fatal("fixed v4 or legacy rollback failed")
		}
		pointer, err := readVersionPointer(ctx, repo.db, "vf-version-root")
		if err != nil || pointer.Current == nil || *pointer.Current != target.Ref || pointer.Revision != int64(4+index) {
			t.Fatal("rollback did not select exactly the requested fixed target")
		}
	}
	beforeStale, err := repo.SkillVersionState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, err = run(createTask(root, 3, "skill.version.rollback", nil))
	assertStatus(err, 409)
	afterStale, err := repo.SkillVersionState(ctx)
	if err != nil || beforeStale.Sequence != afterStale.Sequence {
		t.Fatal("stale CAS committed a snapshot")
	}
	t.Log("fixed v4/legacy rollback and stale CAS checked in PostgreSQL")
	withdraw := createTask(root, 7, "skill.version.withdraw", func(input *domain.SkillVersionOperation) { input.Reason = "withdraw historical version" })
	if _, err = run(withdraw); err != nil {
		t.Fatal(err)
	}
	ptr, err := readVersionPointer(ctx, repo.db, "vf-version-root")
	if err != nil || ptr.Revision != 7 || ptr.Current.PackageVersion != "2.0.0" {
		t.Fatal("noncurrent withdrawal changed pointer")
	}
	if _, err = repo.SkillVersionInstallPlan(ctx, subject, "vf-version-root", "1.0.0", ""); err == nil {
		t.Fatal("withdrawn version stayed downloadable")
	}
	if _, err = repo.PauseSkillVersionWrites(ctx, true); err != nil {
		t.Fatal(err)
	}
	if _, err = repo.SkillVersionInstallPlan(ctx, subject, "vf-version-root", "2.0.0", ""); err != nil {
		t.Fatal("write pause blocked authorized reads")
	}
	if _, _, err = repo.RegisterSkillVersion(ctx, actor, newVersion("vf-version-root", "3.0.0")); err == nil {
		t.Fatal("write pause did not gate registration")
	}
	if _, err = repo.PauseSkillVersionWrites(ctx, false); err != nil {
		t.Fatal(err)
	}
	// Withdrawing the legacy batch requires the EXACT set of direct pointers.
	affected := []domain.SkillPointerExpectation{{SkillID: "vf-version-other", Revision: 1}}
	stop := true
	legacyInput := domain.LegacySkillReleaseOperation{ArchiveSHA256: legacy.ArchiveSHA256, CurrentReleaseID: &legacy.ReleaseID, Reason: "withdraw historical dependency", StopAffected: &stop, ExpectedAffectedPointers: affected}
	raw, _ := json.Marshal(legacyInput)
	serial++
	legacyTask, err := repo.CreateCatalogUpdate(ctx, actor, domain.CatalogUpdate{ID: fmt.Sprintf("cupt_%032x", serial), RequestID: fmt.Sprintf("fixture-request-%032x", serial), Kind: "skill", ObjectID: legacy.ReleaseID, Operation: "skill.withdraw", Candidate: raw, Environment: "test", Stage: domain.CatalogUpdateBaseline, CreatedAt: time.Now(), UpdatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = run(legacyTask); err != nil {
		t.Fatal(err)
	}
	if _, err = repo.SkillVersionInstallPlan(ctx, subject, "vf-version-root", "2.0.0", ""); err == nil {
		t.Fatal("withdrawn legacy dependency stayed available")
	}
	ptr, err = readVersionPointer(ctx, repo.db, "vf-version-other")
	if err != nil || ptr.Current != nil || ptr.Revision != 2 {
		t.Fatal("legacy direct pointer did not stop atomically")
	}
	var receipts, snapshots int
	if err = db.QueryRowContext(ctx, `SELECT count(*) FROM control_skill_version_receipt`).Scan(&receipts); err != nil {
		t.Fatal(err)
	}
	if err = db.QueryRowContext(ctx, `SELECT count(*) FROM control_skill_version_snapshot`).Scan(&snapshots); err != nil {
		t.Fatal(err)
	}
	if snapshots != receipts+1 {
		t.Fatal("receipt and snapshot transaction counts diverged")
	}
}

func sha256Bytes(data []byte) string { hash := sha256.Sum256(data); return hex.EncodeToString(hash[:]) }
