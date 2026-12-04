package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"github.com/verdantflarehub/verdantflare-service-control/internal/skillversion"
)

type skillVersionBaseline struct {
	Pointers   []domain.SkillVersionPointer        `json:"pointers"`
	Bundles    map[string][]domain.SkillVersionRef `json:"bundles"`
	Historical []domain.SkillVersionRef            `json:"historical"`
}

func beginVersionMaintenance(ctx context.Context, db *sql.DB) (*sql.Tx, SkillVersionState, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, SkillVersionState{}, err
	}
	fail := func(err error) (*sql.Tx, SkillVersionState, error) {
		tx.Rollback()
		return nil, SkillVersionState{}, err
	}
	if _, err = tx.ExecContext(ctx, `SET LOCAL lock_timeout='8s'`); err != nil {
		return fail(err)
	}
	// Use the same permission/account -> publication order as live writes.
	var ignored []byte
	if err = tx.QueryRowContext(ctx, `SELECT state FROM control_repository_state WHERE singleton=TRUE FOR UPDATE`).Scan(&ignored); err != nil {
		return fail(err)
	}
	state, err := readSkillVersionState(ctx, tx, true)
	if err != nil {
		return fail(err)
	}
	return tx, state, nil
}

// backfillVersionBaseline is additive and metadata-only. It never rewrites a
// legacy ZIP, digest, URL or status. Any failure rolls back the whole attempt.
func (p *Postgres) backfillVersionBaseline(ctx context.Context, tx *sql.Tx) (skillVersionBaseline, error) {
	baseline := skillVersionBaseline{Pointers: []domain.SkillVersionPointer{}, Bundles: map[string][]domain.SkillVersionRef{}, Historical: []domain.SkillVersionRef{}}
	rows, err := tx.QueryContext(ctx, `SELECT `+skillReleaseColumns+` FROM control_skill_release ORDER BY published_at DESC NULLS LAST,release_id DESC FOR UPDATE`)
	if err != nil {
		return baseline, err
	}
	releases := []domain.SkillRelease{}
	for rows.Next() {
		release, e := scanSkillRelease(rows)
		if e != nil {
			rows.Close()
			return baseline, e
		}
		releases = append(releases, release)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return baseline, err
	}
	versions := map[string]domain.SkillVersion{}
	var current *domain.SkillRelease
	for i := range releases {
		release := &releases[i]
		release.Files, err = loadSkillReleaseFiles(ctx, tx, release.ReleaseID)
		if err != nil {
			return baseline, err
		}
		if current == nil && release.Status == "published" && release.PublishedAt != nil {
			current = release
		}
		for _, file := range release.Files {
			if file.Kind != "package" {
				continue
			}
			version, err := legacySkillVersion(*release, file.SkillID)
			if err != nil {
				return baseline, err
			}
			versions[versionDBKey(version.Ref)] = version
		}
	}
	get := func(ref domain.SkillVersionRef) (domain.SkillVersion, error) {
		v, ok := versions[versionDBKey(ref)]
		if !ok {
			return v, skillversion.Missing()
		}
		return v, nil
	}
	keys := make([]string, 0, len(versions))
	for key := range versions {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		version := versions[key]
		version.Closure, err = skillversion.Closure(version, get)
		if err != nil {
			return baseline, err
		}
		version.ClosureSHA256 = skillversion.Digest(version.Closure)
		version.ContentSHA256 = skillversion.ContentIdentity(version)
		versions[key] = version
		existing, err := versionLookup(ctx, tx)(version.Ref)
		if err == nil {
			if existing.ContentSHA256 != version.ContentSHA256 {
				return baseline, skillversion.Conflict()
			}
		} else {
			if failure, ok := err.(*domain.Error); !ok || failure.Status != 404 {
				return baseline, err
			}
			if err = insertSkillVersion(ctx, tx, version); err != nil {
				return baseline, err
			}
		}
		baseline.Historical = append(baseline.Historical, version.Ref)
	}
	rows, err = tx.QueryContext(ctx, `SELECT `+skillEntryColumns+` FROM control_skill_catalog_entry ORDER BY entry_id`)
	if err != nil {
		return baseline, err
	}
	entries := []domain.SkillCatalogEntry{}
	for rows.Next() {
		entry, e := scanSkillEntry(rows)
		if e != nil {
			rows.Close()
			return baseline, e
		}
		entries = append(entries, entry)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return baseline, err
	}
	for _, entry := range entries {
		if entry.Kind == "skill" {
			ptr := domain.SkillVersionPointer{SkillID: entry.EntryID}
			if current != nil {
				v, e := get(domain.SkillVersionRef{SkillID: entry.EntryID, LegacyReleaseID: current.ReleaseID})
				if e == nil {
					ptr.Current = &v.Ref
					ptr.Revision = 1
				} else if failure, ok := e.(*domain.Error); !ok || failure.Status != 404 {
					return baseline, e
				}
			}
			baseline.Pointers = append(baseline.Pointers, ptr)
		} else if entry.Kind == "bundle" && entry.Visibility == "listed" {
			roots := []domain.SkillVersionRef{}
			if current == nil || len(previewBundleSkills[entry.EntryID]) == 0 {
				return baseline, domain.NewError(409, "skill_baseline_incomplete", "公开组合缺少固定历史基线")
			}
			for _, id := range previewBundleSkills[entry.EntryID] {
				v, e := get(domain.SkillVersionRef{SkillID: id, LegacyReleaseID: current.ReleaseID})
				if e != nil {
					return baseline, domain.NewError(409, "skill_baseline_incomplete", "公开组合缺少原批次成员，不允许临时拼装")
				}
				roots = append(roots, v.Ref)
			}
			baseline.Bundles[entry.EntryID] = roots
		}
	}
	return baseline, nil
}

func (p *Postgres) PrepareSkillVersions(ctx context.Context) (SkillVersionState, error) {
	tx, state, err := beginVersionMaintenance(ctx, p.db)
	if err != nil {
		return state, err
	}
	defer tx.Rollback()
	if state.Mode == "active" {
		return state, domain.NewError(409, "skill_version_already_active", "激活后不能退回旧批次模式")
	}
	baseline, err := p.backfillVersionBaseline(ctx, tx)
	if err != nil {
		return state, err
	}
	state.Mode, state.BaselineSHA256 = "prepared", skillversion.Digest(baseline)
	if _, err = tx.ExecContext(ctx, `UPDATE control_skill_version_state SET mode=$1,baseline_sha256=$2 WHERE singleton=TRUE`, state.Mode, state.BaselineSHA256); err != nil {
		return state, err
	}
	if err = versionAudit(ctx, tx, domain.CatalogUpdateActor{Subject: "system:skill-version-maintenance"}, "prepare", "skill-version-contract", baseline); err != nil {
		return state, err
	}
	return state, tx.Commit()
}

func (p *Postgres) ActivateSkillVersions(ctx context.Context, expectedBaseline string, oldWritersDrained bool) (SkillVersionState, error) {
	tx, state, err := beginVersionMaintenance(ctx, p.db)
	if err != nil {
		return state, err
	}
	defer tx.Rollback()
	if state.Mode != "prepared" || expectedBaseline == "" || !oldWritersDrained {
		return state, domain.NewError(409, "skill_version_cutover_not_ready", "须先完成准备、基线对账并确认旧写副本已排空")
	}
	var unfinished int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM control_catalog_update WHERE kind='skill' AND state->>'stage' NOT IN ('verified','aborted')`).Scan(&unfinished); err != nil {
		return state, err
	}
	if unfinished != 0 {
		return state, domain.NewError(409, "skill_version_tasks_pending", "仍有非终态技能任务，不能切写")
	}
	baseline, err := p.backfillVersionBaseline(ctx, tx)
	if err != nil {
		return state, err
	}
	if expectedBaseline != state.BaselineSHA256 || skillversion.Digest(baseline) != expectedBaseline {
		return state, domain.NewError(409, "skill_baseline_changed", "历史基线已变化，须重新准备和对账")
	}
	for _, ptr := range baseline.Pointers {
		raw, err := json.Marshal(ptr)
		if err != nil {
			return state, err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO control_skill_version_pointer(skill_id,state) VALUES($1,$2)`, ptr.SkillID, raw); err != nil {
			return state, err
		}
	}
	for id, roots := range baseline.Bundles {
		raw, err := json.Marshal(roots)
		if err != nil {
			return state, err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO control_skill_bundle_baseline(entry_id,roots) VALUES($1,$2)`, id, raw); err != nil {
			return state, err
		}
	}
	state.Mode = "active"
	state.Sequence++
	if _, err = tx.ExecContext(ctx, `UPDATE control_skill_version_state SET mode='active',sequence=$1 WHERE singleton=TRUE`, state.Sequence); err != nil {
		return state, err
	}
	raw, err := json.Marshal(map[string]any{"operation": "activate", "baselineSha256": expectedBaseline})
	if err != nil {
		return state, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO control_skill_version_snapshot(sequence,receipt,pointers) SELECT $1,$2,COALESCE(jsonb_object_agg(skill_id,state),'{}'::jsonb) FROM control_skill_version_pointer`, state.Sequence, raw); err != nil {
		return state, err
	}
	if err = versionAudit(ctx, tx, domain.CatalogUpdateActor{Subject: "system:skill-version-maintenance"}, "activate", "skill-version-contract", baseline); err != nil {
		return state, err
	}
	return state, tx.Commit()
}

// AbortUnappliedSkillUpdate is an operator-maintenance primitive, NOT part of
// Repository, Control Service, HTTP or MCP. It requires the same explicit
// operational authority and old-writer drain as activation. Never abort ready
// or applied tasks; their external/business effects can be ambiguous.
func (p *Postgres) AbortUnappliedSkillUpdate(ctx context.Context, id, requestID, reason string, oldWritersDrained bool) (domain.CatalogUpdate, error) {
	if !oldWritersDrained || id == "" || requestID == "" || strings.TrimSpace(reason) == "" || utf8.RuneCountInString(reason) > 200 {
		return domain.CatalogUpdate{}, domain.NewError(400, "skill_task_abort_invalid", "须绑定原任务、原请求、原因并确认旧写副本已排空")
	}
	tx, _, err := beginVersionMaintenance(ctx, p.db)
	if err != nil {
		return domain.CatalogUpdate{}, err
	}
	defer tx.Rollback()
	task, err := scanCatalogUpdate(tx.QueryRowContext(ctx, `SELECT state FROM control_catalog_update WHERE task_id=$1 AND kind='skill' AND request_id=$2 FOR UPDATE`, id, requestID))
	if err != nil {
		return task, err
	}
	if task.Stage == domain.CatalogUpdateAborted {
		if task.AbortReason != reason {
			return task, domain.NewError(409, "skill_task_abort_conflict", "原任务已绑定另一作废原因")
		}
		return task, nil
	}
	if (task.Stage != domain.CatalogUpdateBaseline && task.Stage != domain.CatalogUpdateCandidate) || len(task.Receipt) > 0 || len(task.Result) > 0 {
		return task, domain.NewError(409, "skill_task_abort_forbidden", "只可作废未进入写入窗口且无回执的技能任务")
	}
	if _, found, err := readVersionReceipt(ctx, tx, id); err != nil {
		return task, err
	} else if found {
		return task, domain.NewError(409, "skill_task_abort_forbidden", "任务已有持久操作回执，须沿原任务恢复")
	}
	now := time.Now().UTC()
	task.Stage = domain.CatalogUpdateAborted
	task.AbortedAt = &now
	task.UpdatedAt = now
	task.AbortReason = reason
	task.AbortedBy = "system:skill-version-maintenance"
	task.Steps = append(task.Steps, domain.CatalogUpdateStep{Stage: task.Stage, At: now})
	raw, err := json.Marshal(task)
	if err != nil {
		return task, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE control_catalog_update SET state=$2 WHERE task_id=$1`, task.ID, raw); err != nil {
		return task, err
	}
	if err = versionAudit(ctx, tx, domain.CatalogUpdateActor{Subject: task.AbortedBy}, "task-abort", task.ID, map[string]any{"requestId": requestID, "reason": reason, "candidateSha256": task.CandidateSHA256}); err != nil {
		return task, err
	}
	return task, tx.Commit()
}

func (p *Postgres) PauseSkillVersionWrites(ctx context.Context, paused bool) (SkillVersionState, error) {
	tx, state, err := beginVersionMaintenance(ctx, p.db)
	if err != nil {
		return state, err
	}
	defer tx.Rollback()
	if state.Mode != "active" {
		return state, domain.NewError(409, "skill_version_not_enabled", "仅激活模式支持独立停写恢复")
	}
	state.WritesPaused = paused
	if _, err = tx.ExecContext(ctx, `UPDATE control_skill_version_state SET writes_paused=$1 WHERE singleton=TRUE`, paused); err != nil {
		return state, err
	}
	if err = versionAudit(ctx, tx, domain.CatalogUpdateActor{Subject: "system:skill-version-maintenance"}, "write-pause", "skill-version-contract", state); err != nil {
		return state, err
	}
	return state, tx.Commit()
}
