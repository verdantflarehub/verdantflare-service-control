package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"github.com/verdantflarehub/verdantflare-service-control/internal/store"
)

type resourceSkillStore struct {
	*store.Memory
	reads atomic.Int32
}

func (s *resourceSkillStore) SkillReleaseFile(ctx context.Context, id, name string) (domain.SkillReleaseFile, error) {
	s.reads.Add(1)
	if err := ctx.Err(); err != nil {
		return domain.SkillReleaseFile{}, err
	}
	return s.Memory.SkillReleaseFile(ctx, id, name)
}

type resourceSkillSource struct{}

func (resourceSkillSource) Repository() string { return "test/skills" }
func (resourceSkillSource) Fetch(context.Context, string, string) ([]byte, domain.SkillReleaseSource, error) {
	return nil, domain.SkillReleaseSource{}, errors.New("must not fetch")
}

type canceledResourceSource struct{ cancel context.CancelFunc }

func (canceledResourceSource) Repository() string { return "test/skills" }
func (s canceledResourceSource) Fetch(context.Context, string, string) ([]byte, domain.SkillReleaseSource, error) {
	s.cancel()
	return []byte("must not be parsed as invalid input"), domain.SkillReleaseSource{}, nil
}

func TestSkillRegistrationCancellationIsNotInvalidInput(t *testing.T) {
	s, _, digest := resourceSkillService(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.SetSkillSource(canceledResourceSource{cancel: cancel})
	_, _, err := s.RegisterSkillRelease(ctx, SkillActor{Subject: "logto_01vf9k2"}, "0.1.0-canceled", digest)
	if !errors.Is(err, context.Canceled) || len(s.skillByteSlots) != 0 {
		t.Fatalf("cancellation converted to invalid archive or leaked lease: %v", err)
	}
}

func resourceSkillService(t *testing.T) (*Service, *resourceSkillStore, string) {
	t.Helper()
	r := &resourceSkillStore{Memory: store.NewMemorySeeded(time.Now())}
	if _, _, err := r.GrantSkillOperator(context.Background(), "logto_01vf9k2", "org_verdantflare"); err != nil {
		t.Fatal(err)
	}
	data := []byte("verified package")
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	_, _, err := r.CreateSkillRelease(context.Background(), domain.SkillRelease{ReleaseID: "0.1.0-resource", ArchiveSHA256: digest,
		Source: &domain.SkillReleaseSource{Repository: "test/skills", SHA256: digest},
		Files:  []domain.SkillReleaseFile{{Name: "skill.zip", Kind: "package", Data: data, Size: int64(len(data)), SHA256: digest}}}, domain.SkillReleaseActor{Subject: "operator"})
	if err != nil {
		t.Fatal(err)
	}
	s := NewService(r)
	s.SetSkillSource(resourceSkillSource{})
	return s, r, digest
}

func TestSkillByteLeaseAdmissionAndResponseLifetime(t *testing.T) {
	s, r, digest := resourceSkillService(t)
	ctx, finish := s.WithSkillByteResponse(context.Background())
	defer finish()
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 55*time.Second || time.Until(deadline) < 54*time.Second {
		t.Fatalf("deadline=%v set=%v", deadline, ok)
	}
	if len(s.skillByteSlots) != 0 {
		t.Fatal("scope acquired before authorization")
	}
	if _, err := s.SkillReleaseReadinessFor(ctx, "unknown", "0.1.0-resource"); err == nil || len(s.skillByteSlots) != 0 {
		t.Fatal("unauthorized caller acquired lease")
	}
	ready, err := s.SkillReleaseReadinessFor(ctx, "logto_01vf9k2", "0.1.0-resource")
	if err != nil || !ready.Ready || len(s.skillByteSlots) != 1 {
		t.Fatalf("ready=%+v err=%v slots=%d", ready, err, len(s.skillByteSlots))
	}
	_, err = s.SkillReleaseReadinessFor(context.Background(), "logto_01vf9k2", "0.1.0-resource")
	var failure *domain.Error
	if !errors.As(err, &failure) || failure.Status != 429 {
		t.Fatalf("other operation not rejected: %v", err)
	}
	if _, err := s.ListManagedSkillReleases(context.Background(), "logto_01vf9k2"); err != nil {
		t.Fatal("metadata blocked:", err)
	}
	// The same response's publish reuses admission; post-write state never scans.
	if _, err := s.PublishSkillRelease(ctx, SkillActor{Subject: "logto_01vf9k2"}, "0.1.0-resource", digest); err != nil {
		t.Fatal(err)
	}
	reads := r.reads.Load()
	state, err := s.SkillReleaseStateFor(ctx, "logto_01vf9k2", "0.1.0-resource")
	if err != nil || state.Readiness.ContentVerified || r.reads.Load() != reads || state.Release.Status != "published" {
		t.Fatalf("state=%+v err=%v", state, err)
	}
	if _, err := s.WithdrawSkillRelease(context.Background(), SkillActor{Subject: "logto_01vf9k2"}, "0.1.0-resource", digest, "test withdrawal"); err != nil {
		t.Fatal("withdrawal blocked:", err)
	}
	state, err = s.SkillReleaseDetailFor(context.Background(), "logto_01vf9k2", "0.1.0-resource")
	if err != nil || state.Readiness.ContentVerified || state.Release.Status != "withdrawn" || r.reads.Load() != reads {
		t.Fatalf("withdrawn detail rechecked content: %+v %v", state, err)
	}
	finish()
	finish() // cleanup must be idempotent.
	if len(s.skillByteSlots) != 0 || ctx.Err() == nil {
		t.Fatal("finish did not release/cancel")
	}
}

func TestSkillByteDirectCallsAndCanceledScopesRelease(t *testing.T) {
	s, _, digest := resourceSkillService(t)
	if _, err := s.PublishSkillRelease(context.Background(), SkillActor{Subject: "logto_01vf9k2"}, "0.1.0-resource", digest); err != nil {
		t.Fatal("nested direct admission deadlocked:", err)
	}
	if len(s.skillByteSlots) != 0 {
		t.Fatal("direct call leaked lease")
	}
	parent, cancel := context.WithCancel(context.Background())
	ctx, finish := s.WithSkillByteResponse(parent)
	if _, err := s.SkillReleaseReadinessFor(ctx, "logto_01vf9k2", "0.1.0-resource"); err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, _, err := s.beginSkillBytes(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled request admitted: %v", err)
	}
	finish()
	if _, err := s.DownloadSkillReleaseFile(context.Background(), "logto_01vf9k2", "0.1.0-resource", "missing.zip"); err == nil {
		t.Fatal("missing file accepted")
	}
	if len(s.skillByteSlots) != 0 {
		t.Fatal("error leaked lease")
	}
	if _, err := s.DownloadSkillReleaseFile(context.Background(), "logto_01vf9k2", "0.1.0-resource", "skill.zip"); err != nil {
		t.Fatal("slot not reusable:", err)
	}
}
