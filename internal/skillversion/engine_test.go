package skillversion

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"github.com/verdantflarehub/verdantflare-service-control/internal/skillrelease"
)

type fixture struct {
	versions map[string]domain.SkillVersion
	entries  map[string]domain.SkillCatalogEntry
}

func newFixture() *fixture {
	return &fixture{map[string]domain.SkillVersion{}, map[string]domain.SkillCatalogEntry{}}
}
func (f *fixture) get(ref domain.SkillVersionRef) (domain.SkillVersion, error) {
	v, ok := f.versions[Key(ref)]
	if !ok {
		return v, Missing()
	}
	return v, nil
}
func (f *fixture) catalog(id string) (domain.SkillCatalogEntry, error) {
	entry, ok := f.entries[id]
	if !ok {
		return entry, domain.NewError(404, "skill_not_found", "missing")
	}
	return entry, nil
}
func (f *fixture) add(t *testing.T, id, version string, deps ...domain.SkillVersionRef) domain.SkillVersion {
	t.Helper()
	f.entries[id] = domain.SkillCatalogEntry{EntryID: id, Kind: "skill", Visibility: "listed"}
	v := domain.SkillVersion{Ref: domain.SkillVersionRef{SkillID: id, PackageVersion: version, SHA256: Digest([]string{id, version})}, ReleaseID: skillrelease.VersionReleaseID(id, version), ArchiveSHA256: strings.Repeat("a", 64), ManifestSHA256: strings.Repeat("b", 64), SourceLockSHA256: strings.Repeat("c", 64), Dependencies: deps, Status: "candidate", StatusRevision: 1,
		Files: []domain.SkillReleaseFile{{Name: id + ".zip", SHA256: Digest(id), Kind: "package"}}}
	v, err := Register(v, f.catalog, f.get)
	if err != nil {
		t.Fatal(err)
	}
	f.versions[Key(v.Ref)] = v
	return v
}
func code(t *testing.T, err error, want string) {
	t.Helper()
	failure, ok := err.(*domain.Error)
	if !ok || failure.Code != want {
		t.Fatalf("want %s, got %v", want, err)
	}
}
func operation(v domain.SkillVersion, rev int64) domain.SkillVersionOperation {
	return domain.SkillVersionOperation{PackageVersion: v.Ref.PackageVersion, LegacyReleaseID: v.Ref.LegacyReleaseID, ContentSHA256: v.ContentSHA256, ExpectedRevision: &rev}
}
func publish(f *fixture, t *testing.T, v domain.SkillVersion, ptr domain.SkillVersionPointer, sequence int64) Change {
	t.Helper()
	input := operation(v, ptr.Revision)
	input.ReleaseID, input.ArchiveSHA256 = v.ReleaseID, v.ArchiveSHA256
	task := domain.CatalogUpdate{ID: fmt.Sprintf("task-%d", sequence), RequestID: fmt.Sprintf("request-%d", sequence), ObjectID: v.Ref.SkillID, Operation: "skill.version.publish", CandidateSHA256: "bound"}
	change, err := Apply(task, input, ptr, f.catalog, f.get, sequence, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	f.versions[Key(v.Ref)] = change.Version
	return change
}

func TestIndependentPointersFixedClosureAndRollback(t *testing.T) {
	f := newFixture()
	dep := f.add(t, "vf-child", "1.0.0")
	depPub := publish(f, t, dep, domain.SkillVersionPointer{SkillID: dep.Ref.SkillID}, 1)
	root := f.add(t, "vf-root", "1.0.0", dep.Ref)
	rootPub := publish(f, t, root, domain.SkillVersionPointer{SkillID: root.Ref.SkillID}, 2)
	newDep := f.add(t, "vf-child", "2.0.0")
	publish(f, t, newDep, depPub.Pointer, 3)
	packages, err := Available(root, f.catalog, f.get, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(packages) != 2 || packages[0].Ref != dep.Ref {
		t.Fatal("dependency floated to current version")
	}
	root2 := f.add(t, "vf-root", "2.0.0", newDep.Ref)
	root2Pub := publish(f, t, root2, rootPub.Pointer, 4)
	input := operation(f.versions[Key(root.Ref)], root2Pub.Pointer.Revision)
	change, err := Apply(domain.CatalogUpdate{ObjectID: "vf-root", Operation: "skill.version.rollback"}, input, root2Pub.Pointer, f.catalog, f.get, 5, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if change.Pointer.Current == nil || *change.Pointer.Current != root.Ref || change.Pointer.Revision != 3 {
		t.Fatal("rollback failed")
	}
	if rootPub.Pointer.Current == nil || *rootPub.Pointer.Current != root.Ref {
		t.Fatal("earlier receipt pointer mutated")
	}
}

func TestWithdrawDispositionsAndStateTransitions(t *testing.T) {
	f := newFixture()
	old := f.add(t, "vf-root", "1.0.0")
	oldPub := publish(f, t, old, domain.SkillVersionPointer{SkillID: "vf-root"}, 1)
	next := f.add(t, "vf-root", "2.0.0")
	nextPub := publish(f, t, next, oldPub.Pointer, 2)
	task := domain.CatalogUpdate{ObjectID: "vf-root", Operation: "skill.version.withdraw"}
	input := operation(old, nextPub.Pointer.Revision)
	input.Reason = "unsafe old version"
	stop := true
	input.StopPublishing = &stop
	_, err := Apply(task, input, nextPub.Pointer, f.catalog, f.get, 3, time.Now())
	code(t, err, "skill_withdraw_disposition_invalid")
	input.StopPublishing = nil
	withdrawn, err := Apply(task, input, nextPub.Pointer, f.catalog, f.get, 3, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if withdrawn.Pointer.Revision != nextPub.Pointer.Revision || withdrawn.Version.Status != "withdrawn" {
		t.Fatal("noncurrent withdrawal changed pointer")
	}
	f.versions[Key(old.Ref)] = withdrawn.Version
	_, err = Available(withdrawn.Version, f.catalog, f.get, false)
	code(t, err, "skill_version_withdrawn")
	input = operation(next, nextPub.Pointer.Revision)
	input.Reason = "withdraw current"
	_, err = Apply(task, input, nextPub.Pointer, f.catalog, f.get, 4, time.Now())
	code(t, err, "skill_withdraw_disposition_invalid")
	input.FallbackVersion = old.Ref.PackageVersion
	_, err = Apply(task, input, nextPub.Pointer, f.catalog, f.get, 4, time.Now())
	code(t, err, "skill_fallback_unavailable")
	input.FallbackVersion = ""
	input.StopPublishing = &stop
	withdrawn, err = Apply(task, input, nextPub.Pointer, f.catalog, f.get, 4, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if withdrawn.Pointer.Current != nil || withdrawn.Pointer.Revision != nextPub.Pointer.Revision+1 {
		t.Fatal("stop did not clear current")
	}
	f.versions[Key(next.Ref)] = withdrawn.Version
	input = operation(next, withdrawn.Pointer.Revision)
	input.ReleaseID, input.ArchiveSHA256 = next.ReleaseID, next.ArchiveSHA256
	_, err = Apply(domain.CatalogUpdate{ObjectID: "vf-root", Operation: "skill.version.publish"}, input, withdrawn.Pointer, f.catalog, f.get, 5, time.Now())
	code(t, err, "skill_version_withdrawn")
}

func TestDependencyFailureAndPermissionDoNotCollapseToNotFound(t *testing.T) {
	f := newFixture()
	child := f.add(t, "vf-child", "1.0.0")
	publish(f, t, child, domain.SkillVersionPointer{SkillID: "vf-child"}, 1)
	root := f.add(t, "vf-root", "1.0.0", child.Ref)
	publish(f, t, root, domain.SkillVersionPointer{SkillID: "vf-root"}, 2)
	root = f.versions[Key(root.Ref)]
	entry := f.entries["vf-child"]
	entry.Visibility = "hidden"
	f.entries["vf-child"] = entry
	_, err := Available(root, f.catalog, f.get, false)
	code(t, err, "skill_download_forbidden")
	entry.Visibility = "listed"
	f.entries["vf-child"] = entry
	child = f.versions[Key(child.Ref)]
	child.Status = "withdrawn"
	f.versions[Key(child.Ref)] = child
	_, err = Available(root, f.catalog, f.get, false)
	code(t, err, "skill_dependency_withdrawn")
	child.Status = "candidate"
	f.versions[Key(child.Ref)] = child
	_, err = Available(root, f.catalog, f.get, false)
	code(t, err, "skill_dependency_unavailable")
	_, err = Available(root, f.catalog, func(domain.SkillVersionRef) (domain.SkillVersion, error) {
		return domain.SkillVersion{}, fmt.Errorf("storage failed")
	}, false)
	if err == nil || err.Error() != "storage failed" {
		t.Fatal("database failure disguised")
	}
}

func TestClosureRejectsMissingCyclesAndConflictingVersions(t *testing.T) {
	f := newFixture()
	child := f.add(t, "vf-child", "1.0.0")
	root := f.add(t, "vf-root", "1.0.0", child.Ref)
	bad := root
	bad.Dependencies = append([]domain.SkillVersionRef{}, root.Dependencies...)
	bad.Dependencies[0].SHA256 = strings.Repeat("d", 64)
	_, err := Closure(bad, f.get)
	code(t, err, "skill_dependency_invalid")
	bad.Dependencies = []domain.SkillVersionRef{root.Ref}
	_, err = Closure(bad, f.get)
	code(t, err, "skill_dependency_invalid")
	newChild := f.add(t, "vf-child", "2.0.0")
	branch := f.add(t, "vf-branch", "1.0.0", newChild.Ref)
	bad.Dependencies = []domain.SkillVersionRef{child.Ref, branch.Ref}
	_, err = Closure(bad, f.get)
	code(t, err, "skill_dependency_invalid")
}

func TestContentIdentityAndImmutableReceiptNotCurrentPointer(t *testing.T) {
	f := newFixture()
	v := f.add(t, "vf-root", "1.0.0")
	baseline, _ := json.Marshal(map[string]any{"pointer": domain.SkillVersionPointer{SkillID: "vf-root"}, "closure": v.ClosureSHA256})
	task := domain.CatalogUpdate{ID: "task-one", RequestID: "request-one", ObjectID: "vf-root", Operation: "skill.version.publish", Candidate: json.RawMessage(`{"packageVersion":"1.0.0"}`), Baseline: baseline}
	task.CandidateSHA256, _ = TaskDigest(task)
	receipt := domain.SkillVersionReceipt{TaskID: task.ID, RequestID: task.RequestID, SkillID: task.ObjectID, Operation: task.Operation, CandidateSHA256: task.CandidateSHA256, Sequence: 4, ContentSHA256: v.ContentSHA256, After: domain.SkillVersionPointer{SkillID: "vf-root", Revision: 4, Current: &v.Ref}}
	if err := VerifyReceipt(task, receipt, receipt); err != nil {
		t.Fatal(err)
	}
	task.Candidate = json.RawMessage(`{"packageVersion":"2.0.0"}`)
	code(t, VerifyReceipt(task, receipt, receipt), "skill_receipt_invalid")
	copy := v
	copy.Status = "withdrawn"
	copy.CreatedAt = time.Now()
	if ContentIdentity(copy) != v.ContentSHA256 {
		t.Fatal("mutable status changed content identity")
	}
	copy.Files = append([]domain.SkillReleaseFile{}, v.Files...)
	copy.Files = append(copy.Files, domain.SkillReleaseFile{Name: "Install.md", Kind: "guide", SHA256: strings.Repeat("f", 64)})
	if ContentIdentity(copy) == v.ContentSHA256 {
		t.Fatal("guide change not bound")
	}
}

func TestOperationStrictPreconditionsAndCandidateRollback(t *testing.T) {
	f := newFixture()
	v := f.add(t, "vf-root", "1.0.0")
	input := operation(v, 0)
	_, err := Apply(domain.CatalogUpdate{Operation: "skill.version.rollback", ObjectID: "vf-root"}, input, domain.SkillVersionPointer{SkillID: "vf-root"}, f.catalog, f.get, 1, time.Now())
	code(t, err, "skill_version_not_published")
	input.ReleaseID, input.ArchiveSHA256 = v.ReleaseID, v.ArchiveSHA256
	revision := int64(1)
	input.ExpectedRevision = &revision
	_, err = Apply(domain.CatalogUpdate{Operation: "skill.version.publish", ObjectID: "vf-root"}, input, domain.SkillVersionPointer{SkillID: "vf-root"}, f.catalog, f.get, 1, time.Now())
	code(t, err, "skill_revision_changed")
	input.ExpectedRevision = nil
	code(t, ValidateOperation("skill.version.publish", input), "skill_version_operation_invalid")
}
