package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

func (s *Service) runCatalogActionPhase(ctx context.Context, identity MCPIdentity, task *domain.CatalogUpdate, candidate any) (any, error) {
	switch task.Kind {
	case "skill":
		return s.runCatalogSkill(ctx, identity, task, candidate)
	case "app":
		return s.runCatalogApp(ctx, identity.Subject, task, candidate)
	case "model":
		return s.runCatalogModel(ctx, identity.Subject, task, candidate)
	default:
		return nil, domain.NewError(400, "update_operation_invalid", "操作不属于当前领域")
	}
}

func catalogStateMismatch() error {
	return domain.NewError(409, "update_readback_changed", "实际业务状态和候选或执行回执不一致")
}

func catalogRevisionMatches(expected, current int, stage domain.CatalogUpdateStage, desired bool) error {
	if expected < 0 || (current != expected && !(stage != domain.CatalogUpdateBaseline && current == expected+1 && desired)) {
		return domain.NewError(409, "update_revision_changed", "当前修订已变化，请回读原任务及业务状态")
	}
	return nil
}

func (s *Service) runCatalogSkill(ctx context.Context, identity MCPIdentity, task *domain.CatalogUpdate, candidate any) (any, error) {
	subject, id := identity.Subject, task.ObjectID
	if edit, ok := candidate.(catalogSkillEditorialCandidate); ok {
		entry, err := s.repository.SkillEntry(ctx, id)
		if err != nil {
			return nil, err
		}
		desired := entry.Name == strings.TrimSpace(edit.Patch.Name) && entry.Summary == strings.TrimSpace(edit.Patch.Summary) &&
			entry.Description == strings.TrimSpace(edit.Patch.Description) && entry.Visibility == edit.Patch.Visibility &&
			entry.Category == strings.TrimSpace(edit.Patch.Category) && entry.SortOrder == edit.Patch.SortOrder
		if err := catalogRevisionMatches(edit.Revision, entry.Revision, task.Stage, desired); err != nil {
			return nil, err
		}
		switch task.Stage {
		case domain.CatalogUpdateBaseline:
			return entry, validateSkillEntryInput(edit.Patch)
		case domain.CatalogUpdateReady:
			if desired && entry.Revision == edit.Revision+1 {
				return entry, nil
			}
			return s.PatchManagedSkillEntry(ctx, subject, id, fmt.Sprintf(`"skill:%s:%d"`, id, edit.Revision), edit.Patch)
		default:
			if !desired || entry.Revision != edit.Revision+1 {
				return nil, catalogStateMismatch()
			}
			return entry, nil
		}
	}
	input := candidate.(catalogSkillReleaseCandidate)
	release, err := s.managedSkillRelease(ctx, id, input.ArchiveSHA256, true)
	if err != nil {
		return nil, err
	}
	current, err := s.currentSkillRelease(ctx)
	if err != nil {
		return nil, err
	}
	currentID := currentReleaseID(current)
	status := "published"
	if task.Operation == "skill.withdraw" {
		status = "withdrawn"
	}
	state := func() map[string]any {
		return map[string]any{"releaseId": id, "status": release.Status, "archiveSha256": release.ArchiveSHA256, "currentReleaseId": currentID}
	}
	if input.CurrentReleaseID == nil {
		return nil, domain.NewError(400, "update_candidate_invalid", "须提供回读的当前发行 ID，无发行时用空字符串")
	}
	if task.Stage != domain.CatalogUpdateBaseline && release.Status == status {
		if (status == "published" && currentID != id) || (status == "withdrawn" && currentID == id) {
			return nil, catalogStateMismatch()
		}
		if task.Stage == domain.CatalogUpdateApplied && status == "published" {
			checked, err := s.readiness(ctx, release, true)
			if err != nil {
				return nil, err
			}
			if !checked.SourceVerified || !checked.ContentVerified {
				return nil, catalogStateMismatch()
			}
		}
		if task.Stage == domain.CatalogUpdateApplied {
			var receipt struct {
				CurrentReleaseID string `json:"currentReleaseId"`
			}
			if json.Unmarshal(task.Receipt, &receipt) != nil || receipt.CurrentReleaseID != currentID {
				return nil, catalogStateMismatch()
			}
		}
		return state(), nil
	}
	if task.Stage == domain.CatalogUpdateApplied {
		return nil, catalogStateMismatch()
	}
	if currentID != *input.CurrentReleaseID {
		return nil, domain.NewError(409, "update_revision_changed", "当前技能发行已变化")
	}
	if status == "published" {
		if release.Status != "candidate" {
			return nil, domain.NewError(409, "skill_release_not_candidate", "只可发布候选发行")
		}
		if current != nil {
			previous, err := s.repository.GetSkillRelease(ctx, currentID)
			if err != nil {
				return nil, err
			}
			if err := verifySkillSnapshotRetention(previous, release, input.RemovedSkillIDs); err != nil {
				return nil, err
			}
		}
		if task.Stage == domain.CatalogUpdateBaseline {
			ready, err := s.readiness(ctx, release, true)
			if err != nil {
				return nil, err
			}
			if !ready.Ready {
				return nil, domain.NewError(422, "skill_release_not_ready", "发行未通过验证："+strings.Join(ready.Missing, ", "))
			}
			return state(), nil
		}
	} else {
		if release.Status != "published" || utf8.RuneCountInString(strings.TrimSpace(input.Reason)) < 2 || utf8.RuneCountInString(strings.TrimSpace(input.Reason)) > 200 {
			return nil, domain.NewError(422, "skill_release_withdrawal_invalid", "须选择已发布发行并提供 2–200 字原因")
		}
		if task.Stage == domain.CatalogUpdateBaseline {
			return state(), nil
		}
	}
	caller := SkillActor{Subject: subject, TokenID: identity.TokenID, Tool: "update_specialist.run"}
	if status == "published" {
		release, err = s.PublishSkillRelease(ctx, caller, id, input.ArchiveSHA256)
	} else {
		release, err = s.WithdrawSkillRelease(ctx, caller, id, input.ArchiveSHA256, input.Reason)
	}
	if err != nil {
		return nil, err
	}
	current, err = s.currentSkillRelease(ctx)
	currentID = currentReleaseID(current)
	return state(), err
}

func verifySkillSnapshotRetention(previous, candidate domain.SkillRelease, removed []string) error {
	missing := make(map[string]bool)
	next := make(map[string]bool)
	for _, f := range candidate.Files {
		if f.SkillID != "" {
			next[f.SkillID] = true
		}
	}
	for _, f := range previous.Files {
		if f.SkillID != "" && !next[f.SkillID] {
			missing[f.SkillID] = true
		}
	}
	for _, id := range removed {
		if !missing[id] {
			return domain.NewError(422, "skill_release_removal_mismatch", "明确移除的技能与发行差异不一致")
		}
		delete(missing, id)
	}
	if len(missing) > 0 {
		return domain.NewError(422, "skill_release_omission", "候选遗漏现有技能，请补齐或列明移除项")
	}
	return nil
}

func (s *Service) runCatalogApp(ctx context.Context, subject string, task *domain.CatalogUpdate, candidate any) (any, error) {
	id := task.ObjectID
	managed, err := s.repository.ManagedApp(ctx, id)
	if err != nil {
		return nil, err
	}
	app := managed.App
	switch in := candidate.(type) {
	case catalogAppVersionCandidate:
		return s.runCatalogAppRelease(ctx, subject, task, app, in)
	case catalogAppRegisterCandidate:
		version, found := domain.AppVersion{}, false
		existing, err := s.repository.AppVersion(ctx, id, in.Version.Version)
		if err == nil {
			version, found = existing, true
		} else {
			var failure *domain.Error
			if !errors.As(err, &failure) || failure.Status != 404 {
				return nil, err
			}
		}
		if app.Revision != in.Revision {
			return nil, domain.NewError(409, "update_revision_changed", "应用修订已变化")
		}
		chart := in.Version.Chart
		if chart == nil || chart.PackageDigest == "" || chart.ManifestDigest == "" || in.Version.SourceRevision == "" {
			return nil, domain.NewError(422, "update_candidate_invalid", "须提供固定 Chart 双摘要和源码修订")
		}
		if found && (version.Chart == nil || version.Chart.ManifestDigest != chart.ManifestDigest || version.Chart.PackageDigest != chart.PackageDigest || version.Chart.OCIRef != chart.OCIRef || version.Chart.Version != chart.Version || version.SourceRevision != in.Version.SourceRevision) {
			return nil, catalogStateMismatch()
		}
		switch task.Stage {
		case domain.CatalogUpdateBaseline:
			return map[string]any{"appRevision": app.Revision, "versionExists": found}, nil
		case domain.CatalogUpdateReady:
			if found {
				return s.refreshOCIStudio(ctx, app, version), nil
			}
			result, _, err := s.CreateOCIAppVersion(ctx, subject, id, in.Version)
			return result, err
		default:
			if !found {
				return nil, catalogStateMismatch()
			}
			return version, nil
		}
	case catalogAppLegacyEditorialCandidate:
		switch task.Stage {
		case domain.CatalogUpdateBaseline:
			return app, catalogRevisionMatches(in.Revision, app.Revision, task.Stage, false)
		case domain.CatalogUpdateReady:
			return s.updateManagedApp(ctx, subject, id, in.Patch, &in.Revision)
		default:
			var receipt domain.ManagedApp
			if json.Unmarshal(task.Receipt, &receipt) != nil || app.Revision != in.Revision+1 || !sameCatalogReadback(app, receipt.App) {
				return nil, catalogStateMismatch()
			}
			return managed, nil
		}
	case catalogAppLegacyCandidate:
		if in.Version.Chart != nil || app.Revision != in.Revision {
			return nil, catalogStateMismatch()
		}
		manifest, _, err := validateCandidateManifest(in.Version.Manifest, id, in.Version.Version, in.Version.Dependencies)
		if err != nil {
			return nil, err
		}
		if task.Stage == domain.CatalogUpdateBaseline {
			return map[string]any{"appRevision": app.Revision, "version": in.Version.Version}, nil
		}
		version, err := s.repository.AppVersion(ctx, id, in.Version.Version)
		if err != nil {
			var failure *domain.Error
			if task.Stage != domain.CatalogUpdateReady || !errors.As(err, &failure) || failure.Status != 404 {
				return nil, err
			}
			return s.CreateAppVersion(ctx, subject, id, in.Version)
		}
		raw, _ := json.Marshal(manifest)
		if version.SourceRevision != in.Version.SourceRevision || string(raw) != string(version.Manifest) {
			return nil, catalogStateMismatch()
		}
		return version, nil
	case catalogAppStationCandidate:
		return s.runCatalogAppStation(ctx, subject, task, app, in)
	case catalogAppEntitlementCandidate:
		return s.runCatalogAppEntitlement(ctx, task, app, in)
	case catalogAppEnabledCandidate:
		if in.Enabled == nil {
			return nil, domain.NewError(400, "update_candidate_invalid", "须提供目标分发状态")
		}
		reason := strings.TrimSpace(in.Reason)
		desired := app.Enabled == *in.Enabled && (*in.Enabled || app.DisabledReason == reason)
		if err := catalogRevisionMatches(in.Revision, app.Revision, task.Stage, desired); err != nil {
			return nil, err
		}
		switch task.Stage {
		case domain.CatalogUpdateBaseline:
			if desired {
				return nil, domain.NewError(422, "update_no_change", "分发状态未变化")
			}
			return app, nil
		case domain.CatalogUpdateReady:
			if desired {
				return app, nil
			}
			action := PublicationStateInput{AppID: id, ExpectedRevision: in.Revision, Reason: reason}
			if *in.Enabled {
				return s.EnablePublishedApp(ctx, subject, action)
			}
			return s.DisablePublishedApp(ctx, subject, action)
		default:
			return s.verifyCatalogAppDistribution(ctx, app, desired && app.Revision == in.Revision+1)
		}
	case catalogAppEditorialCandidate:
		// The existing PATCH owns field validation and CAS. Readback must match
		// the exact returned record, including its persisted revision.
		switch task.Stage {
		case domain.CatalogUpdateBaseline:
			return app, catalogRevisionMatches(in.Revision, app.Revision, task.Stage, false)
		case domain.CatalogUpdateReady:
			return s.PatchManagedAppV2(ctx, subject, id, fmt.Sprintf("app:%s:%d", id, in.Revision), in.Patch)
		default:
			var receipt domain.App
			if json.Unmarshal(task.Receipt, &receipt) != nil || app.Revision != in.Revision+1 || !sameCatalogReadback(app, receipt) {
				return nil, catalogStateMismatch()
			}
			return app, nil
		}
	default:
		return nil, domain.NewError(400, "update_operation_invalid", "应用候选类型无效")
	}
}

func sameCatalogReadback(a, b any) bool {
	left, le := json.Marshal(a)
	right, re := json.Marshal(b)
	return le == nil && re == nil && string(left) == string(right)
}

func (s *Service) runCatalogAppRelease(ctx context.Context, subject string, task *domain.CatalogUpdate, app domain.App, candidate catalogAppVersionCandidate) (any, error) {
	version := candidate.Version
	desired := app.PublishedVersion == version && app.Enabled == (version != "")
	if err := catalogRevisionMatches(candidate.Revision, app.Revision, task.Stage, desired); err != nil {
		return nil, err
	}
	if version != "" {
		record, err := s.repository.AppVersion(ctx, app.ID, version)
		if err != nil {
			return nil, err
		}
		if record.Chart == nil || candidate.ManifestDigest == "" || candidate.PackageDigest == "" ||
			record.Chart.ManifestDigest != candidate.ManifestDigest || record.Chart.PackageDigest != candidate.PackageDigest {
			return nil, catalogStateMismatch()
		}
	}
	switch task.Stage {
	case domain.CatalogUpdateBaseline:
		if desired {
			return nil, domain.NewError(422, "update_no_change", "目录已经使用该发行状态")
		}
		return app, nil
	case domain.CatalogUpdateReady:
		if desired && app.Revision == candidate.Revision+1 {
			return app, nil
		}
		return s.SelectAppReleaseV2(ctx, subject, app.ID, fmt.Sprintf("app:%s:%d", app.ID, candidate.Revision), &version)
	default:
		return s.verifyCatalogAppDistribution(ctx, app, desired && app.Revision == candidate.Revision+1)
	}
}

func (s *Service) verifyCatalogAppDistribution(ctx context.Context, app domain.App, desired bool) (any, error) {
	if !desired {
		return nil, catalogStateMismatch()
	}
	catalog, _, etag, err := s.MarketAppsYAML(ctx, "hub-mcp", true)
	if err != nil {
		return nil, err
	}
	visible := slices.ContainsFunc(catalog.Apps, func(item domain.MarketCatalogItem) bool {
		return item.AppID == app.ID && item.Version == app.PublishedVersion
	})
	if visible != (app.Enabled && app.PublishedVersion != "") {
		return nil, catalogStateMismatch()
	}
	return map[string]any{"appId": app.ID, "revision": app.Revision, "publishedVersion": app.PublishedVersion, "stationCatalogVisible": visible, "catalogETag": etag}, nil
}

type CatalogEntitlementBaseline struct {
	AppID              string `json:"appId"`
	OrganizationID     string `json:"organizationId"`
	AppRevision        int    `json:"expectedRevision"`
	EntitlementVersion int    `json:"expectedEntitlementVersion"`
	Granted            bool   `json:"granted"`
}

func (s *Service) ReadCatalogEntitlement(ctx context.Context, identity MCPIdentity, appID, organizationID string) (CatalogEntitlementBaseline, error) {
	empty := CatalogEntitlementBaseline{}
	_, _, kind, err := s.catalogUpdateAccess(ctx, identity)
	if err != nil {
		return empty, err
	}
	if kind != "app" || !catalogUpdateObjectID.MatchString(appID) || !catalogUpdateObjectID.MatchString(organizationID) {
		return empty, domain.NewError(400, "update_candidate_invalid", "应用或组织标识无效")
	}
	app, err := s.repository.ManagedApp(ctx, appID)
	if err != nil {
		return empty, err
	}
	organization, err := s.repository.ManagedOrganization(ctx, organizationID)
	if err != nil {
		return empty, err
	}
	return CatalogEntitlementBaseline{
		AppID: appID, OrganizationID: organizationID, AppRevision: app.App.Revision,
		EntitlementVersion: organization.Organization.EntitlementVersion, Granted: slices.Contains(organization.AppIDs, appID),
	}, nil
}

func (s *Service) runCatalogAppEntitlement(ctx context.Context, task *domain.CatalogUpdate, app domain.App, in catalogAppEntitlementCandidate) (any, error) {
	if in.Grant == nil || in.EntitlementRevision < 1 || !catalogUpdateObjectID.MatchString(in.OrganizationID) {
		return nil, domain.NewError(400, "update_candidate_invalid", "须指定组织、授权动作及权益修订")
	}
	org, err := s.repository.ManagedOrganization(ctx, in.OrganizationID)
	if err != nil {
		return nil, err
	}
	granted := slices.Contains(org.AppIDs, app.ID)
	desired := granted == *in.Grant
	revision := org.Organization.EntitlementVersion
	if app.Revision != in.Revision {
		return nil, domain.NewError(409, "update_revision_changed", "应用修订已变化")
	}
	if err := catalogRevisionMatches(in.EntitlementRevision, revision, task.Stage, desired); err != nil {
		return nil, err
	}
	snapshot := func() map[string]any {
		return map[string]any{"appId": app.ID, "organizationId": in.OrganizationID, "entitlementVersion": revision, "granted": granted}
	}
	if task.Stage == domain.CatalogUpdateBaseline {
		if desired {
			return nil, domain.NewError(422, "update_no_change", "组织权益已经符合目标")
		}
		if *in.Grant && (org.Organization.Status == "冻结" || !slices.ContainsFunc(org.Apps, func(available domain.App) bool { return available.ID == app.ID })) {
			return nil, domain.NewError(422, "update_candidate_invalid", "冻结组织或未分发应用不可新增权益")
		}
		return snapshot(), nil
	}
	if task.Stage == domain.CatalogUpdateApplied {
		if !desired || revision != in.EntitlementRevision+1 {
			return nil, catalogStateMismatch()
		}
		return snapshot(), nil
	}
	if desired && revision == in.EntitlementRevision+1 {
		return snapshot(), nil
	}
	if *in.Grant {
		org, err = s.repository.GrantAppToOrganization(ctx, in.OrganizationID, app.ID, in.EntitlementRevision)
	} else {
		org, err = s.repository.RevokeAppFromOrganization(ctx, in.OrganizationID, app.ID, in.EntitlementRevision)
	}
	if err != nil {
		return nil, err
	}
	revision, granted = org.Organization.EntitlementVersion, slices.Contains(org.AppIDs, app.ID)
	return snapshot(), nil
}

func (s *Service) runCatalogAppStation(ctx context.Context, subject string, task *domain.CatalogUpdate, app domain.App, in catalogAppStationCandidate) (any, error) {
	if app.Revision != in.Revision || !stationUUIDPattern.MatchString(in.Grant.StationID) {
		return nil, catalogStateMismatch()
	}
	grants, err := s.ListStationTestGrants(ctx, subject, app.ID)
	if err != nil {
		return nil, err
	}
	var current domain.StationTestGrant
	for _, grant := range grants {
		if grant.StationID == in.Grant.StationID && grant.Version == in.Version {
			current = grant
			break
		}
	}
	revoke := task.Operation == "app.station_revoke"
	desired := current.StationID != "" && current.Revoked == revoke && (revoke ||
		(current.OrganizationID == in.Grant.OrganizationID && current.CertificateSHA256 == in.Grant.CertificateSHA256 && current.ExpiresAt.Equal(in.Grant.ExpiresAt)))
	if err := catalogRevisionMatches(in.GrantRevision, current.Revision, task.Stage, desired); err != nil {
		return nil, err
	}
	if task.Stage == domain.CatalogUpdateBaseline {
		if desired || (revoke && current.StationID == "") {
			return nil, domain.NewError(422, "update_no_change", "Station 测试授权状态无须修改")
		}
		return current, nil
	}
	if desired && current.Revision == in.GrantRevision+1 {
		return current, nil
	}
	if task.Stage != domain.CatalogUpdateReady {
		return nil, catalogStateMismatch()
	}
	if revoke {
		return s.RevokeStationTestGrant(ctx, subject, app.ID, in.Version, in.Grant.StationID)
	}
	return s.CreateStationTestGrant(ctx, subject, app.ID, in.Version, in.Grant)
}
