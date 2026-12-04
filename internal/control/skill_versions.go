package control

import (
	"context"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"github.com/verdantflarehub/verdantflare-service-control/internal/skillrelease"
	"github.com/verdantflarehub/verdantflare-service-control/internal/store"
)

type skillVersionRepository interface {
	CheckSkillVersionStorage(context.Context) error
	SkillVersionState(context.Context) (store.SkillVersionState, error)
	RegisterSkillVersion(context.Context, domain.CatalogUpdateActor, domain.SkillVersion) (domain.SkillVersion, bool, error)
	SkillVersionByRelease(context.Context, string) (domain.SkillVersion, error)
	SkillVersionReady(context.Context, domain.CatalogUpdateActor, string) (domain.SkillVersion, error)
	SkillVersionPointers(context.Context) ([]domain.SkillVersionPointer, error)
	SkillVersionList(context.Context, string, bool) (domain.SkillVersionList, error)
	SkillVersionInstallPlan(context.Context, string, string, string, string) (domain.SkillInstallPlan, error)
	DownloadSkillVersionFile(context.Context, string, string, string, string) (domain.SkillReleaseFile, error)
	RunSkillVersionAction(context.Context, domain.CatalogUpdateActor, string) (domain.CatalogUpdate, error)
}

// ConfigureSkillVersions only enables contract recognition; persisted state is
// still authoritative for prepare/activate/pause. It never runs schema DDL.
func (s *Service) ConfigureSkillVersions(enabled bool) { s.skillVersionsEnabled = enabled }

func (s *Service) versionRepository() (skillVersionRepository, error) {
	repo, ok := s.repository.(skillVersionRepository)
	if !s.skillVersionsEnabled || !ok {
		return nil, domain.NewError(503, "skill_version_unavailable", "当前服务尚未启用独立技能契约")
	}
	return repo, nil
}

func (s *Service) SkillVersionContract(ctx context.Context) (store.SkillVersionState, error) {
	repo, err := s.versionRepository()
	if err != nil {
		return store.SkillVersionState{}, err
	}
	if err = repo.CheckSkillVersionStorage(ctx); err != nil {
		return store.SkillVersionState{}, err
	}
	return repo.SkillVersionState(ctx)
}

func skillVersionRelease(version domain.SkillVersion) domain.SkillRelease {
	return domain.SkillRelease{SchemaVersion: skillrelease.VersionSchema, Version: &version, ReleaseID: version.ReleaseID, Stage: "integration-candidate", Authentication: "unsigned", ManifestSHA256: version.ManifestSHA256, ArchiveSHA256: version.ArchiveSHA256, Status: version.Status, Source: version.Source, Files: version.Files, CreatedAt: version.CreatedAt, CreatedBy: version.CreatedBy, PublishedAt: version.PublishedAt, WithdrawnAt: version.WithdrawnAt}
}

func (s *Service) registerSkillVersion(ctx context.Context, actor domain.SkillReleaseActor, input skillrelease.Input, source domain.SkillReleaseSource) (domain.SkillRelease, bool, error) {
	repo, err := s.versionRepository()
	if err != nil {
		return domain.SkillRelease{}, false, err
	}
	v := input.Version
	version := domain.SkillVersion{Ref: domain.SkillVersionRef{SkillID: v.SkillID, PackageVersion: v.PackageVersion}, ReleaseID: input.ReleaseID, ManifestSHA256: input.ManifestSHA256, ArchiveSHA256: input.ArchiveSHA256, SourceLockSHA256: v.SourceLockSHA256, Source: &source, Dependencies: v.Dependencies}
	for _, file := range input.Files {
		if file.Kind == "package" {
			version.Ref.SHA256 = file.SHA256
		}
		version.Files = append(version.Files, domain.SkillReleaseFile{Name: file.Name, Kind: file.Kind, SkillID: file.SkillID, Requires: file.Requires, SHA256: file.SHA256, Size: file.Size, Data: file.Data})
	}
	created, fresh, err := repo.RegisterSkillVersion(ctx, domain.CatalogUpdateActor{Subject: actor.Subject, OrganizationID: actor.OrganizationID, TokenID: actor.TokenID, Purpose: MCPTokenPurposeSkill, Role: "skill_ops_admin", Environment: s.catalogUpdateEnvironment}, version)
	return skillVersionRelease(created), fresh, err
}

func (s *Service) SkillVersions(ctx context.Context, subject, id string, managed bool) (domain.SkillVersionList, error) {
	if managed {
		if _, err := s.requireSkillOperator(ctx, subject); err != nil {
			return domain.SkillVersionList{}, err
		}
	} else {
		if _, err := s.requireSkillDownloader(ctx, subject); err != nil {
			return domain.SkillVersionList{}, err
		}
		if _, err := s.PublicSkillEntry(ctx, subject, id); err != nil {
			return domain.SkillVersionList{}, err
		}
	}
	if !skillrelease.ValidSkillID(id) {
		return domain.SkillVersionList{}, domain.NewError(400, "skill_id_invalid", "技能 ID 无效")
	}
	repo, err := s.versionRepository()
	if err != nil {
		return domain.SkillVersionList{}, err
	}
	result, err := repo.SkillVersionList(ctx, id, managed)
	if !managed {
		for i := range result.Items {
			result.Items[i].Source = nil
			result.Items[i].CreatedBy = ""
		}
	}
	return result, err
}

func (s *Service) SkillVersionInstallPlan(ctx context.Context, subject, id, version, legacy string) (domain.SkillInstallPlan, error) {
	if _, err := s.requireSkillDownloader(ctx, subject); err != nil {
		return domain.SkillInstallPlan{}, err
	}
	repo, err := s.versionRepository()
	if err != nil {
		return domain.SkillInstallPlan{}, err
	}
	return repo.SkillVersionInstallPlan(ctx, subject, id, version, legacy)
}

func (s *Service) DownloadSkillVersionFile(ctx context.Context, subject, id, version, name string) (domain.SkillReleaseFile, error) {
	if _, err := s.requireSkillDownloader(ctx, subject); err != nil {
		return domain.SkillReleaseFile{}, err
	}
	if !skillrelease.ValidSkillID(id) || !skillrelease.ValidPackageVersion(version) {
		return domain.SkillReleaseFile{}, domain.NewError(400, "skill_version_invalid", "技能版本无效")
	}
	repo, err := s.versionRepository()
	if err != nil {
		return domain.SkillReleaseFile{}, err
	}
	plan, err := repo.SkillVersionInstallPlan(ctx, subject, id, version, "")
	if err != nil {
		return domain.SkillReleaseFile{}, err
	}
	if !plan.Available || plan.Root == nil {
		return domain.SkillReleaseFile{}, domain.NewError(404, "skill_version_not_found", "该版本没有可下载文件")
	}
	fileFound := false
	for _, pkg := range plan.Packages {
		if pkg.Ref == *plan.Root {
			for _, file := range pkg.Files {
				if file.Name == name {
					fileFound = true
					break
				}
			}
		}
	}
	if !fileFound {
		return domain.SkillReleaseFile{}, domain.NewError(404, "skill_file_not_found", "版本内没有此固定文件")
	}
	ctx, finish, err := s.beginSkillBytes(ctx)
	if err != nil {
		return domain.SkillReleaseFile{}, err
	}
	defer finish()
	return repo.DownloadSkillVersionFile(ctx, subject, id, version, name)
}

type SkillVersionSummary struct {
	VersioningState string                       `json:"versioningState"`
	Items           []domain.SkillVersionPointer `json:"items"`
}

func (s *Service) SkillVersionSummaries(ctx context.Context, subject string) (SkillVersionSummary, error) {
	if _, err := s.requireSkillDownloader(ctx, subject); err != nil {
		return SkillVersionSummary{}, err
	}
	if !s.skillVersionsEnabled {
		state := store.SkillVersionState{Mode: "legacy"}
		if optional, ok := s.repository.(interface {
			OptionalSkillVersionState(context.Context) (store.SkillVersionState, bool, error)
		}); ok {
			var err error
			state, _, err = optional.OptionalSkillVersionState(ctx)
			if err != nil {
				return SkillVersionSummary{}, err
			}
		}
		if state.Mode == "active" {
			return SkillVersionSummary{}, domain.NewError(503, "skill_version_unavailable", "独立版本已激活，当前副本未启用契约，不允许降级")
		}
		return SkillVersionSummary{VersioningState: state.Mode, Items: []domain.SkillVersionPointer{}}, nil
	}
	repo, err := s.versionRepository()
	if err != nil {
		return SkillVersionSummary{}, err
	}
	state, err := repo.SkillVersionState(ctx)
	if err != nil {
		return SkillVersionSummary{}, err
	}
	result := SkillVersionSummary{VersioningState: state.Mode, Items: []domain.SkillVersionPointer{}}
	result.Items, err = repo.SkillVersionPointers(ctx)
	return result, err
}

func (s *Service) skillVersionDetail(ctx context.Context, subject, releaseID string) (SkillReleaseDetail, error) {
	organization, err := s.requireSkillOperator(ctx, subject)
	if err != nil {
		return SkillReleaseDetail{}, err
	}
	repo, err := s.versionRepository()
	if err != nil {
		return SkillReleaseDetail{}, err
	}
	version, readyErr := repo.SkillVersionReady(ctx, domain.CatalogUpdateActor{Subject: subject, OrganizationID: organization.OrganizationID, Role: "skill_ops_admin", Purpose: MCPTokenPurposeSkill}, releaseID)
	if readyErr != nil {
		failure, ok := readyErr.(*domain.Error)
		if !ok || failure.Status >= 500 || version.Ref.SkillID == "" {
			return SkillReleaseDetail{}, readyErr
		}
	}
	sourceVerified := version.Source != nil && s.skillSource != nil && version.Source.Repository == s.skillSource.Repository() && version.Source.SHA256 == version.ArchiveSHA256
	readiness := SkillReleaseReadiness{ReleaseID: releaseID, Status: version.Status, ArchiveSHA256: version.ArchiveSHA256, ContentVerified: true, SourceVerified: sourceVerified, Missing: []string{}}
	if !sourceVerified {
		readiness.Missing = append(readiness.Missing, "source_receipt_invalid")
	}
	if readyErr != nil {
		readiness.Missing = append(readiness.Missing, readyErr.(*domain.Error).Code)
	}
	if version.Status != "candidate" {
		readiness.Missing = append(readiness.Missing, "status_"+version.Status)
	}
	readiness.Ready = len(readiness.Missing) == 0
	return SkillReleaseDetail{Release: skillVersionRelease(version), Readiness: readiness, Audit: []domain.SkillReleaseAuditEvent{}}, nil
}

func (s *Service) rejectActiveLegacyPublish(ctx context.Context) error {
	if !s.skillVersionsEnabled {
		return nil
	}
	repo, err := s.versionRepository()
	if err != nil {
		return err
	}
	state, err := repo.SkillVersionState(ctx)
	if err != nil {
		return err
	}
	if state.Mode == "active" {
		return domain.NewError(409, "skill_legacy_write_disabled", "独立版本已激活，禁止旧整批发布；历史撤回需受管指针处置")
	}
	return nil
}
