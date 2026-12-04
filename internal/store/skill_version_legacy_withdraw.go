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
	"github.com/verdantflarehub/verdantflare-service-control/internal/skillrelease"
	"github.com/verdantflarehub/verdantflare-service-control/internal/skillversion"
)

func affectedLegacyPointers(ctx context.Context, tx *sql.Tx, releaseID string) ([]domain.SkillVersionPointer, error) {
	rows, err := tx.QueryContext(ctx, `SELECT state FROM control_skill_version_pointer WHERE state->'current'->>'legacyReleaseId'=$1 ORDER BY skill_id FOR UPDATE`, releaseID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []domain.SkillVersionPointer{}
	for rows.Next() {
		var raw []byte
		var ptr domain.SkillVersionPointer
		if err = rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(raw, &ptr); err != nil {
			return nil, err
		}
		result = append(result, ptr)
	}
	return result, rows.Err()
}

func matchAffectedPointers(input domain.LegacySkillReleaseOperation, affected []domain.SkillVersionPointer) error {
	expectations := make([]domain.SkillPointerExpectation, 0, len(affected))
	for _, ptr := range affected {
		expectations = append(expectations, domain.SkillPointerExpectation{SkillID: ptr.SkillID, Revision: ptr.Revision})
	}
	failure := func(code, message string) error {
		err := domain.NewError(409, code, message)
		err.Details = map[string]any{"affectedPointers": expectations}
		return err
	}
	if input.StopAffected != nil && !*input.StopAffected {
		return domain.NewError(400, "skill_legacy_disposition_invalid", "stopAffected 只接受明确的 true")
	}
	if len(affected) > 0 && (input.StopAffected == nil || !*input.StopAffected) {
		return failure("skill_legacy_pointers_affected", "历史批次仍被当前指针引用，须回读受影响全集并明确停发")
	}
	expected := append([]domain.SkillPointerExpectation{}, input.ExpectedAffectedPointers...)
	sort.Slice(expected, func(i, j int) bool { return expected[i].SkillID < expected[j].SkillID })
	if len(expected) != len(affected) {
		return failure("skill_legacy_pointers_changed", "受影响指针集合已变化")
	}
	for i, ptr := range affected {
		if expected[i].SkillID != ptr.SkillID || expected[i].Revision != ptr.Revision || (i > 0 && expected[i-1].SkillID == expected[i].SkillID) {
			return failure("skill_legacy_pointers_changed", "受影响指针身份或修订不一致")
		}
	}
	return nil
}

func (p *Postgres) legacyWithdrawBaseline(ctx context.Context, tx *sql.Tx, task domain.CatalogUpdate, input domain.LegacySkillReleaseOperation) (domain.SkillRelease, []domain.SkillVersionPointer, error) {
	release, err := p.skillRelease(ctx, tx, task.ObjectID, true)
	if err != nil {
		return release, nil, err
	}
	if release.ArchiveSHA256 != input.ArchiveSHA256 {
		return release, nil, domain.NewError(409, "skill_release_digest_mismatch", "历史发行包摘要不一致")
	}
	if release.Status != "published" {
		return release, nil, domain.NewError(409, "skill_release_not_published", "只可撤回仍已发布的历史批次")
	}
	var current string
	err = tx.QueryRowContext(ctx, `SELECT release_id FROM control_skill_release WHERE status='published' AND published_at IS NOT NULL ORDER BY published_at DESC,release_id DESC LIMIT 1`).Scan(&current)
	if err != nil && err != sql.ErrNoRows {
		return release, nil, err
	}
	if input.CurrentReleaseID == nil || current != *input.CurrentReleaseID {
		return release, nil, domain.NewError(409, "update_revision_changed", "当前历史发行已变化")
	}
	affected, err := affectedLegacyPointers(ctx, tx, task.ObjectID)
	if err != nil {
		return release, nil, err
	}
	if err = matchAffectedPointers(input, affected); err != nil {
		return release, affected, err
	}
	return release, affected, nil
}

// The caller has already locked account -> global sequence -> task. No legacy
// callback or second connection may update status outside this transaction.
func (p *Postgres) runLegacySkillWithdraw(ctx context.Context, tx *sql.Tx, state SkillVersionState, actor domain.CatalogUpdateActor, task domain.CatalogUpdate) (domain.CatalogUpdate, error) {
	if task.Stage == domain.CatalogUpdateAborted {
		return task, domain.NewError(409, "update_task_aborted", "原历史撤回任务已作废，不可复活")
	}
	var input domain.LegacySkillReleaseOperation
	if err := skillrelease.StrictJSON(task.Candidate, &input); err != nil {
		return task, domain.NewError(400, "update_candidate_invalid", "历史撤回候选包含未知或重复字段")
	}
	input.Reason = strings.TrimSpace(input.Reason)
	if input.CurrentReleaseID == nil || len(input.RemovedSkillIDs) > 0 || len(input.ArchiveSHA256) != 64 || utf8.RuneCountInString(input.Reason) < 2 || utf8.RuneCountInString(input.Reason) > 200 {
		return task, domain.NewError(400, "update_candidate_invalid", "历史撤回须绑定当前发行、摘要、原因及明确指针处置")
	}
	if task.Stage == domain.CatalogUpdateVerified {
		return task, nil
	}
	step := func(stage domain.CatalogUpdateStage) {
		task.Stage = stage
		task.Steps = append(task.Steps, domain.CatalogUpdateStep{Stage: stage, At: time.Now().UTC()})
	}
	if task.Stage != domain.CatalogUpdateBaseline {
		digest, err := skillversion.TaskDigest(task)
		if err != nil || digest != task.CandidateSHA256 {
			return task, domain.NewError(409, "update_candidate_changed", "历史撤回任务候选或基线已变化")
		}
	}
	switch task.Stage {
	case domain.CatalogUpdateBaseline:
		if state.Mode != "active" || state.WritesPaused {
			return task, domain.NewError(409, "skill_version_not_enabled", "技能受管写入未启用或已暂停")
		}
		release, affected, err := p.legacyWithdrawBaseline(ctx, tx, task, input)
		if err != nil {
			return task, err
		}
		task.Baseline, err = json.Marshal(map[string]any{"releaseId": release.ReleaseID, "archiveSha256": release.ArchiveSHA256, "affectedPointers": affected})
		if err != nil {
			return task, err
		}
		task.CandidateSHA256, err = skillversion.TaskDigest(task)
		if err != nil {
			return task, err
		}
		step(domain.CatalogUpdateCandidate)
		step(domain.CatalogUpdateReady)
	case domain.CatalogUpdateReady:
		receipt, found, err := readVersionReceipt(ctx, tx, task.ID)
		if err != nil {
			return task, err
		}
		if found {
			if err = verifyStoredReceipt(ctx, tx, task, receipt); err != nil {
				return task, err
			}
		} else {
			if state.Mode != "active" || state.WritesPaused {
				return task, domain.NewError(409, "skill_version_not_enabled", "技能受管写入已暂停")
			}
			_, affected, err := p.legacyWithdrawBaseline(ctx, tx, task, input)
			if err != nil {
				return task, err
			}
			receipt = domain.SkillVersionReceipt{TaskID: task.ID, RequestID: task.RequestID, Operation: task.Operation, SkillID: task.ObjectID, CandidateSHA256: task.CandidateSHA256, Sequence: state.Sequence + 1, ContentSHA256: input.ArchiveSHA256, CreatedAt: time.Now().UTC(), PointerChanges: []domain.SkillPointerChange{}}
			for _, before := range affected {
				after := before
				after.Current = nil
				after.Revision++
				raw, err := json.Marshal(after)
				if err != nil {
					return task, err
				}
				if _, err = tx.ExecContext(ctx, `UPDATE control_skill_version_pointer SET state=$2 WHERE skill_id=$1`, after.SkillID, raw); err != nil {
					return task, err
				}
				receipt.PointerChanges = append(receipt.PointerChanges, domain.SkillPointerChange{Before: before, After: after})
			}
			if _, err = tx.ExecContext(ctx, `SELECT set_config('vf.skill_version_writer','v1',TRUE)`); err != nil {
				return task, err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE control_skill_release SET status='withdrawn',withdrawn_at=NOW() WHERE release_id=$1`, task.ObjectID); err != nil {
				return task, err
			}
			if err = insertSkillReleaseAudit(ctx, tx, task.ObjectID, "withdraw", input.Reason, domain.SkillReleaseActor{Subject: actor.Subject, OrganizationID: actor.OrganizationID, TokenID: actor.TokenID, Tool: "update_specialist.run"}); err != nil {
				return task, err
			}
			if err = commitSkillVersionEvidence(ctx, tx, actor, receipt); err != nil {
				return task, err
			}
		}
		task.Receipt, err = json.Marshal(receipt)
		if err != nil {
			return task, err
		}
		step(domain.CatalogUpdateApplied)
	case domain.CatalogUpdateApplied:
		receipt, found, err := readVersionReceipt(ctx, tx, task.ID)
		if err != nil {
			return task, err
		}
		if !found {
			return task, domain.NewError(409, "skill_receipt_invalid", "历史撤回缺少事务回执")
		}
		if err = verifyStoredReceipt(ctx, tx, task, receipt); err != nil {
			return task, err
		}
		task.Result, err = json.Marshal(map[string]any{"receipt": receipt, "verifiedAgainst": "immutable_snapshot", "isCurrentClaim": false})
		if err != nil {
			return task, err
		}
		step(domain.CatalogUpdateVerified)
	default:
		return task, domain.NewError(409, "update_stage_invalid", "历史撤回任务阶段无效")
	}
	task.UpdatedAt = time.Now().UTC()
	raw, err := json.Marshal(task)
	if err != nil {
		return task, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE control_catalog_update SET state=$2 WHERE task_id=$1`, task.ID, raw); err != nil {
		return task, err
	}
	return task, tx.Commit()
}
