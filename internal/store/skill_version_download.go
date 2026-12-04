package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"github.com/verdantflarehub/verdantflare-service-control/internal/skillrelease"
	"github.com/verdantflarehub/verdantflare-service-control/internal/skillversion"
)

func versionDownloadAccount(ctx context.Context, tx *sql.Tx, subject string) (string, error) {
	var raw []byte
	if err := tx.QueryRowContext(ctx, `SELECT state FROM control_repository_state WHERE singleton=TRUE FOR SHARE`).Scan(&raw); err != nil {
		return "", err
	}
	account, err := decodeMemory(raw)
	if err != nil {
		return "", err
	}
	org, _, _, err := account.ActiveOrganization(ctx, subject)
	if err != nil {
		return "", err
	}
	if org.Status == "冻结" {
		return "", domain.NewError(403, "organization_frozen", "当前组织已冻结，不能下载技能")
	}
	return org.OrganizationID, nil
}

func versionFileURL(ref domain.SkillVersionRef, name string) string {
	if ref.LegacyReleaseID != "" {
		return "/api/control/market/skill-releases/" + url.PathEscape(ref.LegacyReleaseID) + "/files/" + url.PathEscape(name)
	}
	return "/api/control/market/skills/" + url.PathEscape(ref.SkillID) + "/versions/" + url.PathEscape(ref.PackageVersion) + "/files/" + url.PathEscape(name)
}

func buildVersionPlan(ctx context.Context, tx *sql.Tx, id, version, legacy string) (domain.SkillInstallPlan, error) {
	plan := domain.SkillInstallPlan{Packages: []domain.SkillInstallPackage{}}
	state, err := readSkillVersionState(ctx, tx, false)
	if err != nil {
		return plan, err
	}
	plan.VersioningState = state.Mode
	// Account -> publication is also the read lock order. A withdrawal or
	// catalog transaction cannot interleave the check and byte acquisition.
	if err = tx.QueryRowContext(ctx, `SELECT sequence FROM control_skill_version_state WHERE singleton=TRUE FOR SHARE`).Scan(&state.Sequence); err != nil {
		return plan, err
	}
	catalog, get := versionCatalog(ctx, tx), versionLookup(ctx, tx)
	entry, err := catalog(id)
	if err != nil {
		return plan, err
	}
	if entry.Visibility != "listed" {
		return plan, domain.NewError(403, "skill_download_forbidden", "当前条目没有下载权限")
	}
	if state.Mode != "active" {
		plan.Reason = "skill_version_not_enabled"
		return plan, nil
	}
	rootRefs := []domain.SkillVersionRef{}
	if entry.Kind == "bundle" {
		if version != "" || legacy != "" {
			return plan, domain.NewError(400, "skill_version_invalid", "能力组合没有独立版本")
		}
		var raw []byte
		err = tx.QueryRowContext(ctx, `SELECT roots FROM control_skill_bundle_baseline WHERE entry_id=$1`, id).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			plan.Reason = "skill_bundle_baseline_missing"
			return plan, nil
		}
		if err != nil {
			return plan, err
		}
		if err = json.Unmarshal(raw, &rootRefs); err != nil {
			return plan, err
		}
	} else if version != "" || legacy != "" {
		if (version != "" && !skillrelease.ValidPackageVersion(version)) || (legacy != "" && !skillrelease.ValidReleaseID(legacy)) {
			return plan, domain.NewError(400, "skill_version_invalid", "固定版本无效")
		}
		rootRefs = append(rootRefs, domain.SkillVersionRef{SkillID: id, PackageVersion: version, LegacyReleaseID: legacy})
	} else {
		pointer, err := readVersionPointer(ctx, tx, id)
		if err != nil {
			return plan, err
		}
		plan.Revision = pointer.Revision
		if pointer.Current == nil {
			plan.Reason = "skill_not_published"
			return plan, nil
		}
		rootRefs = append(rootRefs, *pointer.Current)
	}
	seen := map[string]domain.SkillVersionRef{}
	for _, ref := range rootRefs {
		root, err := get(ref)
		if err != nil {
			return plan, err
		}
		if root.Status == "candidate" {
			return plan, skillversion.Missing()
		}
		if ref.SHA256 != "" && ref != root.Ref {
			return plan, domain.NewError(409, "skill_dependency_unavailable", "基线引用摘要不一致")
		}
		if entry.Kind != "bundle" {
			copy := root.Ref
			plan.Root = &copy
		}
		versions, err := skillversion.Available(root, catalog, get, false)
		if err != nil {
			return plan, err
		}
		for _, item := range versions {
			if previous, ok := seen[item.Ref.SkillID]; ok {
				if previous != item.Ref {
					failure := domain.NewError(409, "skill_dependency_unavailable", "组合固定基线版本冲突")
					failure.Details = map[string]any{"conflicts": []domain.SkillVersionRef{previous, item.Ref}}
					return plan, failure
				}
				continue
			}
			seen[item.Ref.SkillID] = item.Ref
			pkg := domain.SkillInstallPackage{Ref: item.Ref, Files: []domain.SkillReleaseFile{}, FileURLs: map[string]string{}}
			for _, file := range item.Files {
				file.Data = nil
				pkg.Files = append(pkg.Files, file)
				pkg.FileURLs[file.Name] = versionFileURL(item.Ref, file.Name)
			}
			plan.Packages = append(plan.Packages, pkg)
		}
	}
	refs := make([]domain.SkillVersionRef, 0, len(plan.Packages))
	for _, item := range plan.Packages {
		refs = append(refs, item.Ref)
	}
	plan.ClosureSHA256 = skillversion.Digest(refs)
	plan.Available = len(plan.Packages) > 0
	if !plan.Available {
		plan.Reason = "skill_not_published"
	}
	return plan, nil
}

func (p *Postgres) SkillVersionInstallPlan(ctx context.Context, subject, id, version, legacy string) (domain.SkillInstallPlan, error) {
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.SkillInstallPlan{}, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SET LOCAL lock_timeout='8s'`); err != nil {
		return domain.SkillInstallPlan{}, err
	}
	if _, err = versionDownloadAccount(ctx, tx, subject); err != nil {
		return domain.SkillInstallPlan{}, err
	}
	return buildVersionPlan(ctx, tx, id, version, legacy)
}

func (p *Postgres) DownloadSkillVersionFile(ctx context.Context, subject, id, version, name string) (domain.SkillReleaseFile, error) {
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.SkillReleaseFile{}, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SET LOCAL lock_timeout='8s'`); err != nil {
		return domain.SkillReleaseFile{}, err
	}
	organizationID, err := versionDownloadAccount(ctx, tx, subject)
	if err != nil {
		return domain.SkillReleaseFile{}, err
	}
	plan, err := buildVersionPlan(ctx, tx, id, version, "")
	if err != nil {
		return domain.SkillReleaseFile{}, err
	}
	if !plan.Available || plan.Root == nil {
		return domain.SkillReleaseFile{}, skillversion.Missing()
	}
	var file domain.SkillReleaseFile
	for _, pkg := range plan.Packages {
		if pkg.Ref == *plan.Root {
			for _, candidate := range pkg.Files {
				if candidate.Name == name {
					file = candidate
					break
				}
			}
		}
	}
	if file.Name == "" {
		return file, domain.NewError(404, "skill_file_not_found", "版本内没有此固定文件")
	}
	err = tx.QueryRowContext(ctx, `SELECT data FROM control_skill_version_file WHERE version_key=$1 AND name=$2`, versionDBKey(*plan.Root), name).Scan(&file.Data)
	if err != nil {
		return file, err
	}
	hash := sha256.Sum256(file.Data)
	if int64(len(file.Data)) != file.Size || hex.EncodeToString(hash[:]) != file.SHA256 {
		return domain.SkillReleaseFile{}, domain.NewError(503, "skill_file_integrity_failed", "已保存文件摘要校验失败")
	}
	if err = versionAudit(ctx, tx, domain.CatalogUpdateActor{Subject: subject, OrganizationID: organizationID}, "download", id, map[string]any{"ref": plan.Root, "name": name, "sha256": file.SHA256}); err != nil {
		return domain.SkillReleaseFile{}, err
	}
	return file, tx.Commit()
}
