package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"github.com/verdantflarehub/verdantflare-service-control/internal/store"
)

// Production's operator history is bounded. Fail if member paths consult it.
type boundedSkillHistory struct{ *store.Memory }

func (r boundedSkillHistory) ListSkillReleases(context.Context) ([]domain.SkillRelease, error) {
	return nil, errors.New("bounded operator history must not select member releases")
}

type operatorSkillHistory struct{ *store.Memory }

type unavailableSkillAudit struct{ *store.Memory }

func (r unavailableSkillAudit) RecordSkillReleaseEvent(context.Context, domain.SkillReleaseAuditEvent) error {
	return errors.New("audit storage unavailable")
}

func (r operatorSkillHistory) ListSkillReleases(ctx context.Context) ([]domain.SkillRelease, error) {
	items, err := r.Memory.ListSkillReleases(ctx)
	// Model a bounded history that omits the old current release even when the
	// platform clock assigns identical timestamps to this fast in-memory fixture.
	candidates := items[:0]
	for _, item := range items {
		if item.ReleaseID != "old-published" {
			candidates = append(candidates, item)
		}
	}
	items = candidates
	if len(items) > 50 {
		items = items[:50]
	}
	return items, err
}

func TestMemberSkillReleaseSelectionIgnoresBoundedHistory(t *testing.T) {
	ctx := context.Background()
	repo := store.NewMemorySeeded(time.Now())
	data := []byte("verified package")
	digest := sha256.Sum256(data)
	actor := domain.SkillReleaseActor{Subject: "operator", OrganizationID: "org_verdantflare"}
	create := func(id string) {
		t.Helper()
		_, _, err := repo.CreateSkillRelease(ctx, domain.SkillRelease{ReleaseID: id, ManifestSHA256: id,
			Files: []domain.SkillReleaseFile{{Name: "skill.zip", Kind: "package", SkillID: "artifact", Data: data,
				Size: int64(len(data)), SHA256: hex.EncodeToString(digest[:])}}}, actor)
		if err != nil {
			t.Fatal(err)
		}
	}
	create("old-published")
	if _, err := repo.SetSkillReleaseStatus(ctx, "old-published", "published", "", actor); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 60; i++ {
		create(fmt.Sprintf("new-candidate-%d", i))
	}
	if _, _, err := repo.GrantSkillOperator(ctx, "logto_01vf9k2", "org_verdantflare"); err != nil {
		t.Fatal(err)
	}
	management, err := NewService(operatorSkillHistory{repo}).ListManagedSkillReleases(ctx, "logto_01vf9k2")
	if err != nil || len(management.Items) != 51 || management.CurrentReleaseID != "old-published" || management.Items[50].ReleaseID != "old-published" {
		t.Fatalf("operator current absent from bounded history: %+v err=%v", management, err)
	}
	s := NewService(boundedSkillHistory{repo})
	view, err := s.CurrentSkillRelease(ctx, "logto_01vf9k2")
	if err != nil || !view.Available || view.Release.ReleaseID != "old-published" {
		t.Fatalf("current=%+v err=%v", view, err)
	}
	file, err := s.DownloadSkillReleaseFile(ctx, "logto_01vf9k2", "old-published", "skill.zip")
	if err != nil || string(file.Data) != string(data) {
		t.Fatalf("download err=%v", err)
	}
	blocked, auditErr := NewService(unavailableSkillAudit{repo}).DownloadSkillReleaseFile(ctx, "logto_01vf9k2", "old-published", "skill.zip")
	var auditFailure *domain.Error
	if !errors.As(auditErr, &auditFailure) || auditFailure.Status != 503 || len(blocked.Data) != 0 {
		t.Fatalf("audit failure returned bytes=%d err=%v", len(blocked.Data), auditErr)
	}
	if _, err := repo.SetSkillReleaseStatus(ctx, "old-published", "withdrawn", "test cleanup", actor); err != nil {
		t.Fatal(err)
	}
	view, err = s.CurrentSkillRelease(ctx, "logto_01vf9k2")
	if err != nil || view.Available {
		t.Fatalf("withdrawn current=%+v err=%v", view, err)
	}
	_, err = s.DownloadSkillReleaseFile(ctx, "logto_01vf9k2", "old-published", "skill.zip")
	var failure *domain.Error
	if !errors.As(err, &failure) || failure.Status != 410 {
		t.Fatalf("withdrawn download err=%v", err)
	}
}
