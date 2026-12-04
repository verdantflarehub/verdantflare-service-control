// Package skillversion contains deterministic metadata checks. It never fetches
// source archives, executes package contents or infers dependencies from pointers.
package skillversion

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"github.com/verdantflarehub/verdantflare-service-control/internal/skillrelease"
)

type Lookup func(domain.SkillVersionRef) (domain.SkillVersion, error)
type Catalog func(string) (domain.SkillCatalogEntry, error)

func Digest(value any) string {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err)
	} // all callers pass concrete JSON metadata
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:])
}

func Key(ref domain.SkillVersionRef) string {
	if ref.PackageVersion != "" {
		return ref.SkillID + "\x00version\x00" + ref.PackageVersion
	}
	return ref.SkillID + "\x00legacy\x00" + ref.LegacyReleaseID
}

func ValidRef(ref domain.SkillVersionRef) bool {
	if !skillrelease.ValidSkillID(ref.SkillID) || len(ref.SHA256) != 64 {
		return false
	}
	decoded, err := hex.DecodeString(ref.SHA256)
	if err != nil || hex.EncodeToString(decoded) != ref.SHA256 {
		return false
	}
	return (ref.PackageVersion != "" && ref.LegacyReleaseID == "" && skillrelease.ValidPackageVersion(ref.PackageVersion)) ||
		(ref.PackageVersion == "" && skillrelease.ValidReleaseID(ref.LegacyReleaseID))
}

func Conflict() error {
	return domain.NewError(409, "skill_version_conflict", "同一技能版本已绑定不同内容，不能覆盖")
}
func Missing() error {
	return domain.NewError(404, "skill_version_not_found", "未找到该固定技能版本")
}

// Closure is dependency-first and includes the root last. No current pointers
// participate. Legacy Lookup must resolve its children in the original batch.
func Closure(root domain.SkillVersion, get Lookup) ([]domain.SkillVersionRef, error) {
	seen, active := map[string]domain.SkillVersionRef{}, map[string]bool{}
	result := []domain.SkillVersionRef{}
	var visit func(domain.SkillVersion) error
	visit = func(version domain.SkillVersion) error {
		ref := version.Ref
		if !ValidRef(ref) || active[ref.SkillID] {
			return domain.NewError(422, "skill_dependency_invalid", "依赖身份无效或存在循环")
		}
		if previous, ok := seen[ref.SkillID]; ok {
			if previous != ref {
				failure := domain.NewError(422, "skill_dependency_invalid", "依赖闭包中同一技能存在不同固定版本")
				failure.Details = map[string]any{"conflicts": []domain.SkillVersionRef{previous, ref}}
				return failure
			}
			return nil
		}
		if len(seen) >= 32 {
			return domain.NewError(422, "skill_dependency_invalid", "固定依赖闭包超过 32 项")
		}
		seen[ref.SkillID], active[ref.SkillID] = ref, true
		deps := append([]domain.SkillVersionRef{}, version.Dependencies...)
		sort.Slice(deps, func(i, j int) bool { return deps[i].SkillID < deps[j].SkillID })
		direct := map[string]bool{}
		for _, dependency := range deps {
			if !ValidRef(dependency) || direct[dependency.SkillID] {
				return domain.NewError(422, "skill_dependency_invalid", "直接依赖重复或未固定")
			}
			direct[dependency.SkillID] = true
			child, err := get(dependency)
			if err != nil {
				if failure, ok := err.(*domain.Error); ok && failure.Status == 404 {
					return domain.NewError(422, "skill_dependency_invalid", "固定依赖尚未登记")
				}
				return err
			}
			if child.Ref != dependency {
				return domain.NewError(422, "skill_dependency_invalid", "固定依赖摘要不一致")
			}
			if err := visit(child); err != nil {
				return err
			}
		}
		delete(active, ref.SkillID)
		result = append(result, ref)
		return nil
	}
	if err := visit(root); err != nil {
		return nil, err
	}
	return result, nil
}

// ContentIdentity excludes mutable status, audit times and fetch time, while
// binding every source identity and file/guide digest and the fixed closure.
func ContentIdentity(version domain.SkillVersion) string {
	files := append([]domain.SkillReleaseFile{}, version.Files...)
	for i := range files {
		files[i].Data = nil
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	var source any
	if s := version.Source; s != nil {
		source = []any{s.Repository, s.Tag, s.Commit, s.GitHubReleaseID, s.AssetID, s.Uploader, s.Size, s.SHA256}
	}
	return Digest([]any{"vf-skill-content-v1", version.Ref, version.ReleaseID, version.ManifestSHA256,
		version.ArchiveSHA256, version.SourceLockSHA256, source, version.Dependencies, version.Closure, files})
}

func Register(version domain.SkillVersion, catalog Catalog, get Lookup) (domain.SkillVersion, error) {
	if !ValidRef(version.Ref) || version.Ref.PackageVersion == "" || version.ReleaseID != skillrelease.VersionReleaseID(version.Ref.SkillID, version.Ref.PackageVersion) {
		return version, domain.NewError(422, "skill_version_invalid", "单技能版本身份不一致")
	}
	entry, err := catalog(version.Ref.SkillID)
	if err != nil {
		return version, err
	}
	if entry.Kind != "skill" {
		return version, domain.NewError(422, "skill_release_catalog_invalid", "独立版本只接受已登记的单技能")
	}
	version.Closure, err = Closure(version, get)
	if err != nil {
		return version, err
	}
	version.ClosureSHA256 = Digest(version.Closure)
	version.ContentSHA256 = ContentIdentity(version)
	return version, nil
}

// Available checks live state for every fixed package on every plan/download.
func Available(root domain.SkillVersion, catalog Catalog, get Lookup, candidateRoot bool) ([]domain.SkillVersion, error) {
	if root.Status == "withdrawn" {
		return nil, domain.NewError(410, "skill_version_withdrawn", "该固定版本已撤回，不能继续下载")
	}
	closure, err := Closure(root, get)
	if err != nil {
		if failure, ok := err.(*domain.Error); ok && failure.Code == "skill_dependency_invalid" {
			result := domain.NewError(409, "skill_dependency_unavailable", "固定依赖不可用")
			result.Details = failure.Details
			return nil, result
		}
		return nil, err
	}
	if root.Ref.PackageVersion != "" && (!slices.Equal(closure, root.Closure) || Digest(closure) != root.ClosureSHA256) {
		return nil, domain.NewError(409, "skill_dependency_unavailable", "已登记依赖闭包与当前固定元数据不一致")
	}
	versions := make([]domain.SkillVersion, 0, len(closure))
	for _, ref := range closure {
		version := root
		if ref != root.Ref {
			version, err = get(ref)
			if err != nil {
				return nil, err
			}
		}
		entry, err := catalog(ref.SkillID)
		if err != nil {
			return nil, err
		}
		if entry.Visibility != "listed" {
			return nil, domain.NewError(403, "skill_download_forbidden", "技能或固定依赖没有下载权限")
		}
		if version.Status == "withdrawn" {
			code := "skill_dependency_withdrawn"
			if ref == root.Ref {
				code = "skill_version_withdrawn"
			}
			return nil, domain.NewError(410, code, "该固定版本已撤回，不能继续下载")
		}
		if version.Status != "published" && !(candidateRoot && ref == root.Ref && version.Status == "candidate") {
			return nil, domain.NewError(409, "skill_dependency_unavailable", "技能或固定依赖尚未发布")
		}
		versions = append(versions, version)
	}
	return versions, nil
}

func ValidateOperation(operation string, input domain.SkillVersionOperation) error {
	if input.ExpectedRevision == nil || *input.ExpectedRevision < 0 || len(input.ContentSHA256) != 64 {
		return domain.NewError(400, "skill_version_operation_invalid", "须绑定当前修订和内容 SHA-256")
	}
	ref := domain.SkillVersionRef{SkillID: "target", PackageVersion: input.PackageVersion, LegacyReleaseID: input.LegacyReleaseID, SHA256: input.ContentSHA256}
	if !ValidRef(ref) {
		return domain.NewError(400, "skill_version_operation_invalid", "须指定唯一的固定版本")
	}
	disposition := input.FallbackVersion != "" || input.FallbackLegacyReleaseID != "" || input.StopPublishing != nil
	if operation != "skill.version.withdraw" && (disposition || input.Reason != "") {
		return domain.NewError(400, "skill_version_operation_invalid", "发布或回退不接受撤回处置字段")
	}
	if input.FallbackVersion != "" && !skillrelease.ValidPackageVersion(input.FallbackVersion) ||
		input.FallbackLegacyReleaseID != "" && !skillrelease.ValidReleaseID(input.FallbackLegacyReleaseID) {
		return domain.NewError(400, "skill_version_operation_invalid", "回退引用无效")
	}
	switch operation {
	case "skill.version.publish":
		if input.LegacyReleaseID != "" || !skillrelease.ValidReleaseID(input.ReleaseID) || !ValidRef(domain.SkillVersionRef{SkillID: "target", PackageVersion: "1.0.0", SHA256: input.ArchiveSHA256}) {
			return domain.NewError(400, "skill_version_operation_invalid", "发布须绑定可信 v4 来源及外层摘要")
		}
	case "skill.version.rollback":
		if input.ReleaseID != "" || input.ArchiveSHA256 != "" {
			return domain.NewError(400, "skill_version_operation_invalid", "回退不能重新绑定来源")
		}
	case "skill.version.withdraw":
		if input.PackageVersion == "" || input.ReleaseID != "" || input.ArchiveSHA256 != "" || input.Reason == "" || len(input.Reason) > 1024 {
			return domain.NewError(400, "skill_version_operation_invalid", "撤回须指定 v4 版本和原因")
		}
	default:
		return domain.NewError(400, "skill_version_operation_invalid", "不支持的独立版本操作")
	}
	return nil
}

// Change is a validated transaction proposal. Storage must commit target status,
// pointer, snapshot, audit and task receipt together under the publication lock.
type Change struct {
	Version domain.SkillVersion
	Pointer domain.SkillVersionPointer
	Receipt domain.SkillVersionReceipt
}

func Apply(task domain.CatalogUpdate, input domain.SkillVersionOperation, pointer domain.SkillVersionPointer, catalog Catalog, get Lookup, sequence int64, now time.Time) (Change, error) {
	var change Change
	if err := ValidateOperation(task.Operation, input); err != nil {
		return change, err
	}
	if pointer.Revision != *input.ExpectedRevision {
		return change, domain.NewError(409, "skill_revision_changed", "当前版本指针已变化，请回读后创建新请求")
	}
	ref := domain.SkillVersionRef{SkillID: task.ObjectID, PackageVersion: input.PackageVersion, LegacyReleaseID: input.LegacyReleaseID}
	version, err := get(ref)
	if err != nil {
		return change, err
	}
	if version.ContentSHA256 != input.ContentSHA256 {
		return change, Conflict()
	}
	if version.Status == "withdrawn" {
		return change, domain.NewError(410, "skill_version_withdrawn", "撤回是不可逆终态")
	}
	before := pointer
	current := pointer.Current != nil && Key(*pointer.Current) == Key(version.Ref)
	switch task.Operation {
	case "skill.version.publish", "skill.version.rollback":
		if task.Operation == "skill.version.publish" && version.Status != "candidate" {
			return change, domain.NewError(409, "skill_version_not_candidate", "已发布版本须使用回退操作；原任务用持久回执恢复")
		}
		if task.Operation == "skill.version.rollback" && (version.Status != "published" || version.PublishedAt == nil) {
			return change, domain.NewError(409, "skill_version_not_published", "只能回退到曾发布且未撤回的固定版本")
		}
		if task.Operation == "skill.version.publish" && (version.ReleaseID != input.ReleaseID || version.ArchiveSHA256 != input.ArchiveSHA256) {
			return change, Conflict()
		}
		if _, err := Available(version, catalog, get, task.Operation == "skill.version.publish"); err != nil {
			return change, err
		}
		if version.Status != "published" {
			version.Status, version.StatusRevision, version.PublishedAt = "published", version.StatusRevision+1, &now
		}
		pointer.Current = &version.Ref
		pointer.Revision++
	case "skill.version.withdraw":
		count := 0
		if input.FallbackVersion != "" {
			count++
		}
		if input.FallbackLegacyReleaseID != "" {
			count++
		}
		if input.StopPublishing != nil && *input.StopPublishing {
			count++
		}
		if (current && count != 1) || (!current && (count != 0 || input.StopPublishing != nil)) || (input.StopPublishing != nil && !*input.StopPublishing) {
			return change, domain.NewError(400, "skill_withdraw_disposition_invalid", "当前版本须明确回退或停发；非当前版本不得携带处置字段")
		}
		if current {
			pointer.Current = nil
			if input.FallbackVersion != "" || input.FallbackLegacyReleaseID != "" {
				fallback, err := get(domain.SkillVersionRef{SkillID: task.ObjectID, PackageVersion: input.FallbackVersion, LegacyReleaseID: input.FallbackLegacyReleaseID})
				if err != nil {
					return change, err
				}
				if Key(fallback.Ref) == Key(version.Ref) || fallback.PublishedAt == nil || fallback.Status != "published" {
					return change, domain.NewError(409, "skill_fallback_unavailable", "回退基线必须曾发布且仍可下载")
				}
				if _, err := Available(fallback, catalog, get, false); err != nil {
					return change, err
				}
				pointer.Current = &fallback.Ref
			}
			pointer.Revision++
		}
		version.Status, version.StatusRevision, version.WithdrawnAt = "withdrawn", version.StatusRevision+1, &now
	}
	change.Version, change.Pointer = version, pointer
	change.Receipt = domain.SkillVersionReceipt{TaskID: task.ID, RequestID: task.RequestID, Operation: task.Operation, SkillID: task.ObjectID,
		CandidateSHA256: task.CandidateSHA256, Before: before, After: pointer, Sequence: sequence, ContentSHA256: version.ContentSHA256,
		ClosureSHA256: version.ClosureSHA256, CreatedAt: now}
	return change, nil
}

func TaskDigest(task domain.CatalogUpdate) (string, error) {
	var candidate, baseline any
	if err := json.Unmarshal(task.Candidate, &candidate); err != nil {
		return "", err
	}
	if err := json.Unmarshal(task.Baseline, &baseline); err != nil {
		return "", err
	}
	return Digest([]any{"skill-version-task-v1", task.Environment, task.Operation, task.ObjectID, candidate, baseline}), nil
}

func VerifyReceipt(task domain.CatalogUpdate, receipt domain.SkillVersionReceipt, snapshot domain.SkillVersionReceipt) error {
	digest, err := TaskDigest(task)
	if err != nil || task.ID != receipt.TaskID || task.RequestID != receipt.RequestID || task.ObjectID != receipt.SkillID || task.Operation != receipt.Operation || digest != receipt.CandidateSHA256 || task.CandidateSHA256 != digest || Digest(receipt) != Digest(snapshot) {
		return domain.NewError(409, "skill_receipt_invalid", fmt.Sprintf("任务 %s 的不可变回执或快照不一致", task.ID))
	}
	return nil
}
