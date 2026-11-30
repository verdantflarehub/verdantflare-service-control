package store

import (
	"context"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func TestSkillCatalogRenameMigrationMatchesStartup(t *testing.T) {
	migration, err := os.ReadFile("../../migrations/postgres/016_skill_catalog_rename.sql")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(migration), skillCatalogRenameSQL) {
		t.Fatal("migration 016 differs from the startup rename")
	}
	for _, old := range []string{"verdantflare-music-mv", "verdantflare-character-face"} {
		if _, ok := defaultSkillEntries()[old]; ok {
			t.Fatalf("default catalog still seeds %s", old)
		}
	}
	for _, id := range []string{"verdantflare-director-mv", "verdantflare-crew-character"} {
		if entry, ok := defaultSkillEntries()[id]; !ok || entry.Kind != "skill" {
			t.Fatalf("default catalog lacks %s", id)
		}
	}
}

func TestSkillCatalogRenameFollowsSkillsRepository(t *testing.T) {
	databaseURL := os.Getenv("CONTROL_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("CONTROL_TEST_DATABASE_URL is not set")
	}
	parsed, err := url.Parse(databaseURL)
	if err != nil || !strings.HasSuffix(parsed.Path, "_test") {
		t.Fatal("database must be disposable *_test")
	}
	ctx := context.Background()
	repo, err := OpenPostgres(databaseURL, 2, 1, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{"verdantflare-music-mv", "verdantflare-director-mv", "verdantflare-character-face", "verdantflare-crew-character"}
	reset := func() {
		for _, id := range ids {
			if _, err := repo.db.ExecContext(ctx, `DELETE FROM control_skill_catalog_audit WHERE entry_id=$1`, id); err != nil {
				t.Fatal(err)
			}
			if _, err := repo.db.ExecContext(ctx, `DELETE FROM control_skill_catalog_entry WHERE entry_id=$1`, id); err != nil {
				t.Fatal(err)
			}
		}
	}
	reset()
	t.Cleanup(func() { reset(); _ = seedPostgresSkillCatalog(ctx, repo.db) })
	// As production holds them before this change: one untouched sample and
	// one an operator has edited and listed.
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := repo.db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO control_skill_catalog_entry (entry_id,kind,name,summary,description,category,sort_order,visibility,sample,revision)
		VALUES ('verdantflare-music-mv','skill','Music MV','基于已批准歌曲制作高潮 MV。','基于已批准歌曲制作高潮 MV。','视频创作',110,'draft',TRUE,1)`)
	exec(`INSERT INTO control_skill_catalog_entry (entry_id,kind,name,summary,description,category,sort_order,visibility,sample,revision)
		VALUES ('verdantflare-character-face','skill','角色锁脸（运营版）','运营写的简介','运营写的说明','角色制作',80,'listed',TRUE,2)`)
	exec(`INSERT INTO control_skill_catalog_audit (entry_id,action,actor_subject,organization_id,revision)
		VALUES ('verdantflare-character-face','update','ops-subject','org_verdantflare',2)`)

	for i := 0; i < 2; i++ {
		if err := seedPostgresSkillCatalog(ctx, repo.db); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}
	for _, old := range []string{"verdantflare-music-mv", "verdantflare-character-face"} {
		if _, err := repo.SkillEntry(ctx, old); err == nil {
			t.Fatalf("%s still present", old)
		}
	}
	mv, err := repo.SkillEntry(ctx, "verdantflare-director-mv")
	if err != nil {
		t.Fatal(err)
	}
	if mv.Name != "MV 导演" || mv.Revision != 2 || mv.SortOrder != 110 || mv.Visibility != "draft" || !mv.Sample {
		t.Fatalf("untouched sample not refreshed: %+v", mv)
	}
	character, err := repo.SkillEntry(ctx, "verdantflare-crew-character")
	if err != nil {
		t.Fatal(err)
	}
	if character.Name != "角色锁脸（运营版）" || character.Summary != "运营写的简介" || character.Revision != 2 || character.Visibility != "listed" || character.SortOrder != 80 {
		t.Fatalf("operator edits lost: %+v", character)
	}
	audit, err := repo.ListSkillAudit(ctx, "verdantflare-crew-character")
	if err != nil || len(audit) != 1 || audit[0].ActorSubject != "ops-subject" {
		t.Fatalf("audit not moved: %+v %v", audit, err)
	}
	audit, err = repo.ListSkillAudit(ctx, "verdantflare-director-mv")
	if err != nil || len(audit) != 1 || audit[0].ActorSubject != "system:skill-id-alignment" || audit[0].Revision != 2 {
		t.Fatalf("refresh audit: %+v %v", audit, err)
	}

	// A record an operator already created under the new ID wins.
	reset()
	exec(`INSERT INTO control_skill_catalog_entry (entry_id,kind,name,summary,description,category,sort_order,visibility,sample,revision)
		VALUES ('verdantflare-music-mv','skill','Music MV','旧','旧','视频创作',110,'draft',TRUE,1)`)
	exec(`INSERT INTO control_skill_catalog_entry (entry_id,kind,name,summary,description,category,sort_order,visibility,sample,revision)
		VALUES ('verdantflare-director-mv','skill','新建的 MV 导演','新','新','视频创作',900,'listed',FALSE,1)`)
	if err := seedPostgresSkillCatalog(ctx, repo.db); err != nil {
		t.Fatal(err)
	}
	if kept, err := repo.SkillEntry(ctx, "verdantflare-director-mv"); err != nil || kept.Name != "新建的 MV 导演" {
		t.Fatalf("operator record replaced: %+v %v", kept, err)
	}
	if _, err := repo.SkillEntry(ctx, "verdantflare-music-mv"); err != nil {
		t.Fatalf("old record should be left for operators: %v", err)
	}
}
