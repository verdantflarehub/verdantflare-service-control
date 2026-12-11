package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

// CheckCatalogUpdateStorage verifies the runtime role can access the additive
// workflow schema before an enforcing replica advertises readiness.
func (p *Postgres) CheckCatalogUpdateStorage(ctx context.Context) error {
	rows, err := p.db.QueryContext(ctx, `SELECT environment, state FROM control_catalog_update LIMIT 0`)
	if err != nil {
		return err
	}
	return rows.Close()
}

// The task belongs to the initiating Login subject and organization. The live
// role and token are rechecked under the repository lock at every write.
func catalogUpdateAccount(ctx context.Context, tx *sql.Tx, actor domain.CatalogUpdateActor, lock bool) (*Memory, error) {
	var raw []byte
	query := selectMCPState
	if lock {
		query += " FOR UPDATE"
	}
	if err := tx.QueryRowContext(ctx, query).Scan(&raw); err != nil {
		return nil, err
	}
	account, err := decodeMemory(raw)
	if err != nil {
		return nil, err
	}
	org, roles, _, err := account.ActiveOrganization(ctx, actor.Subject)
	if err != nil {
		return nil, err
	}
	hasRole := slices.ContainsFunc(roles, func(grant string) bool {
		return domain.PublishingRole(grant) == domain.PublishingRole(actor.Role)
	})
	if org.OrganizationID != actor.OrganizationID || org.Status == "冻结" || !hasRole {
		return nil, domain.NewError(403, "update_scope_changed", "当前组织或运营权限已变更")
	}
	if actor.TokenID == "" {
		return account, nil
	}
	token, ok := account.mcpTokens[actor.TokenID]
	if !ok || token.LoginSubject != actor.Subject || token.RevokedAt != nil || (token.ExpiresAt != nil && !time.Now().Before(*token.ExpiresAt)) {
		return nil, domain.NewError(401, "mcp_token_invalid", "更新令牌已失效")
	}
	if (token.OrganizationID != "" && token.OrganizationID != actor.OrganizationID) || !slices.Contains(token.Scopes, actor.Purpose) {
		return nil, domain.NewError(403, "update_scope_changed", "令牌未获当前组织的业务权限")
	}
	return account, nil
}

func scanCatalogUpdate(row interface{ Scan(...any) error }) (domain.CatalogUpdate, error) {
	var raw []byte
	err := row.Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.CatalogUpdate{}, domain.NewError(404, "update_task_not_found", "未找到当前组织和对象类型的更新任务")
	}
	if err != nil {
		return domain.CatalogUpdate{}, err
	}
	var task domain.CatalogUpdate
	err = json.Unmarshal(raw, &task)
	return task, err
}

func (p *Postgres) ReadCatalogUpdateBaseline(ctx context.Context, actor domain.CatalogUpdateActor, record domain.CatalogUpdateBaselineRecord) (domain.CatalogUpdateBaselineRecord, error) {
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.CatalogUpdateBaselineRecord{}, err
	}
	defer tx.Rollback()
	account, err := catalogUpdateAccount(ctx, tx, actor, true)
	if err != nil {
		return domain.CatalogUpdateBaselineRecord{}, err
	}
	record.Summary, record.Revision, err = currentUpdateSummary(ctx, tx, account, record.Kind, record.ObjectID)
	return record, err
}

func (p *Postgres) CreateCatalogUpdate(ctx context.Context, actor domain.CatalogUpdateActor, task domain.CatalogUpdate) (domain.CatalogUpdate, error) {
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.CatalogUpdate{}, err
	}
	defer tx.Rollback()
	account, err := catalogUpdateAccount(ctx, tx, actor, true)
	if err != nil {
		return domain.CatalogUpdate{}, err
	}
	existing, err := scanCatalogUpdate(tx.QueryRowContext(ctx, `SELECT state FROM control_catalog_update
		WHERE organization_id=$1 AND subject=$2 AND kind=$3 AND request_id=$4 AND environment=$5`,
		actor.OrganizationID, actor.Subject, task.Kind, task.RequestID, actor.Environment))
	if err == nil {
		if existing.Operation != task.Operation || !sameCatalogCandidate(existing.Candidate, task.Candidate) || existing.ObjectID != task.ObjectID || existing.Environment != task.Environment || existing.BaselineRevision != task.BaselineRevision || existing.CandidateSummary != task.CandidateSummary {
			return domain.CatalogUpdate{}, domain.NewError(409, "update_request_conflict", "同一请求 ID 已绑定不同更新")
		}
		return existing, nil
	}
	var failure *domain.Error
	if !errors.As(err, &failure) || failure.Code != "update_task_not_found" {
		return domain.CatalogUpdate{}, err
	}
	if task.Operation == "" {
		summary, revision, err := currentUpdateSummary(ctx, tx, account, task.Kind, task.ObjectID)
		if err != nil {
			return domain.CatalogUpdate{}, err
		}
		if revision != task.BaselineRevision {
			return domain.CatalogUpdate{}, catalogUpdateRevisionError()
		}
		if summary == task.CandidateSummary {
			return domain.CatalogUpdate{}, domain.NewError(422, "update_no_change", "候选简介与当前内容相同")
		}
		task.BaselineSummary = summary
	}
	task.Steps = []domain.CatalogUpdateStep{{Stage: task.Stage, At: task.CreatedAt}}
	raw, err := json.Marshal(task)
	if err != nil {
		return domain.CatalogUpdate{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO control_catalog_update(task_id, organization_id, subject, kind, request_id, environment, state)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`, task.ID, actor.OrganizationID, actor.Subject, task.Kind, task.RequestID, actor.Environment, raw); err != nil {
		return domain.CatalogUpdate{}, err
	}
	return task, tx.Commit()
}

func (p *Postgres) GetCatalogUpdate(ctx context.Context, actor domain.CatalogUpdateActor, kind, id string) (domain.CatalogUpdate, error) {
	return scanCatalogUpdate(p.db.QueryRowContext(ctx, `SELECT state FROM control_catalog_update
		WHERE task_id=$1 AND organization_id=$2 AND subject=$3 AND kind=$4 AND environment=$5`,
		id, actor.OrganizationID, actor.Subject, kind, actor.Environment))
}

func (p *Postgres) GetCatalogUpdateByRequest(ctx context.Context, actor domain.CatalogUpdateActor, kind, requestID string) (domain.CatalogUpdate, error) {
	return scanCatalogUpdate(p.db.QueryRowContext(ctx, `SELECT state FROM control_catalog_update
		WHERE organization_id=$1 AND subject=$2 AND kind=$3 AND request_id=$4 AND environment=$5`,
		actor.OrganizationID, actor.Subject, kind, requestID, actor.Environment))
}

var catalogUpdateStages = []domain.CatalogUpdateStage{
	domain.CatalogUpdateBaseline, domain.CatalogUpdateCandidate, domain.CatalogUpdateReady, domain.CatalogUpdateApplied, domain.CatalogUpdateVerified,
}

func (p *Postgres) AdvanceCatalogUpdate(ctx context.Context, actor domain.CatalogUpdateActor, kind, id string, from domain.CatalogUpdateStage) (domain.CatalogUpdate, error) {
	expected := slices.Index(catalogUpdateStages, from)
	if expected < 0 || from == domain.CatalogUpdateVerified {
		return domain.CatalogUpdate{}, domain.NewError(400, "update_stage_invalid", "无法从指定阶段推进")
	}
	initial, err := p.GetCatalogUpdate(ctx, actor, kind, id)
	if err != nil {
		return domain.CatalogUpdate{}, err
	}
	if initial.Operation != "" {
		return domain.CatalogUpdate{}, domain.NewError(409, "update_operation_required", "此任务使用专员恢复工具")
	}
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.CatalogUpdate{}, err
	}
	defer tx.Rollback()
	account, err := catalogUpdateAccount(ctx, tx, actor, true)
	if err != nil {
		return domain.CatalogUpdate{}, err
	}
	task, err := scanCatalogUpdate(tx.QueryRowContext(ctx, `SELECT state FROM control_catalog_update
		WHERE task_id=$1 AND organization_id=$2 AND subject=$3 AND kind=$4 AND environment=$5 FOR UPDATE`,
		id, actor.OrganizationID, actor.Subject, kind, actor.Environment))
	if err != nil {
		return domain.CatalogUpdate{}, err
	}
	if task.Operation != "" {
		return domain.CatalogUpdate{}, domain.NewError(409, "update_operation_required", "此任务通过 update_specialist.run 恢复")
	}
	current := slices.Index(catalogUpdateStages, task.Stage)
	if current > expected {
		return task, nil
	}
	if current != expected {
		return domain.CatalogUpdate{}, domain.NewError(409, "update_stage_changed", "任务未进入请求的阶段，请先回读当前任务")
	}
	summary, revision, err := currentUpdateSummary(ctx, tx, account, task.Kind, task.ObjectID)
	if err != nil {
		return domain.CatalogUpdate{}, err
	}
	if from == domain.CatalogUpdateApplied {
		if revision != task.AppliedRevision || summary != task.CandidateSummary {
			return domain.CatalogUpdate{}, domain.NewError(409, "update_readback_changed", "更新已执行，但目录回读与执行回执不一致")
		}
	} else if revision != task.BaselineRevision || summary != task.BaselineSummary {
		return domain.CatalogUpdate{}, catalogUpdateRevisionError()
	}
	candidateHash := summaryUpdateDigest(task)
	if from != domain.CatalogUpdateBaseline && task.CandidateSHA256 != candidateHash {
		return domain.CatalogUpdate{}, domain.NewError(409, "update_candidate_changed", "候选摘要已变化")
	}
	switch from {
	case domain.CatalogUpdateBaseline:
		task.CandidateSHA256 = candidateHash
	case domain.CatalogUpdateReady:
		task.AppliedRevision, err = applyCatalogSummary(ctx, tx, actor, task)
		if err != nil {
			return domain.CatalogUpdate{}, err
		}
	}
	task.Stage = catalogUpdateStages[current+1]
	task.UpdatedAt = time.Now().UTC()
	task.Steps = append(task.Steps, domain.CatalogUpdateStep{Stage: task.Stage, At: task.UpdatedAt})
	raw, err := json.Marshal(task)
	if err != nil {
		return domain.CatalogUpdate{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE control_catalog_update SET state=$2 WHERE task_id=$1`, task.ID, raw); err != nil {
		return domain.CatalogUpdate{}, err
	}
	return task, tx.Commit()
}

func summaryUpdateDigest(task domain.CatalogUpdate) string {
	// A fixed array gives an unambiguous encoding, including embedded separators.
	candidate := []any{"catalog-summary-v1", task.Environment, task.Kind, task.ObjectID, task.BaselineRevision, task.CandidateSummary}
	raw, _ := json.Marshal(candidate)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func catalogUpdateRevisionError() error {
	return domain.NewError(409, "update_revision_changed", "目录修订已变化，请基于最新数据重新准备更新")
}

func lockUpdateSkill(ctx context.Context, tx *sql.Tx, id string) (domain.SkillCatalogEntry, error) {
	entry, err := scanSkillEntry(tx.QueryRowContext(ctx, `SELECT `+skillEntryColumns+` FROM control_skill_catalog_entry WHERE entry_id=$1 FOR UPDATE`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return entry, domain.NewError(404, "skill_not_found", "技能目录条目不存在")
	}
	return entry, err
}

func currentUpdateSummary(ctx context.Context, tx *sql.Tx, state *Memory, kind, id string) (string, int, error) {
	switch kind {
	case "app":
		app, err := state.ManagedApp(ctx, id)
		return app.App.Summary, app.App.Revision, err
	case "model":
		if model, exists := state.publicModels[id]; exists {
			return model.Summary, model.Revision, nil
		}
		return "", 0, domain.NewError(404, "model_not_found", "模型不存在")
	case "skill":
		entry, err := lockUpdateSkill(ctx, tx, id)
		return entry.Summary, entry.Revision, err
	default:
		return "", 0, domain.NewError(400, "update_kind_invalid", "更新类型无效")
	}
}

func applyCatalogSummary(ctx context.Context, tx *sql.Tx, actor domain.CatalogUpdateActor, task domain.CatalogUpdate) (int, error) {
	if task.Kind == "skill" {
		entry, err := lockUpdateSkill(ctx, tx, task.ObjectID)
		if err != nil {
			return 0, err
		}
		entry.Summary = task.CandidateSummary
		updated, err := updateSkillEntryCAS(ctx, tx, task.ObjectID, task.BaselineRevision, entry, actor.Subject, actor.OrganizationID)
		return updated.Revision, err
	}
	var revision int
	err := mutateControlState(ctx, tx, func(state *Memory) error {
		if task.Kind == "app" {
			current, err := state.ManagedApp(ctx, task.ObjectID)
			if err != nil {
				return err
			}
			current.App.Summary = task.CandidateSummary
			updated, err := state.UpdateManagedAppIfRevision(ctx, task.ObjectID, current.App, task.BaselineRevision)
			revision = updated.App.Revision
			return err
		}
		model := state.publicModels[task.ObjectID]
		model.Summary = task.CandidateSummary
		updated, err := state.UpdateManagedModelCAS(ctx, task.ObjectID, task.BaselineRevision, model)
		revision = updated.Revision
		return err
	})
	return revision, err
}

func sameCatalogCandidate(a, b json.RawMessage) bool {
	if len(a) == 0 || len(b) == 0 {
		return len(a) == len(b)
	}
	// JSONB changes serialization and key ordering. Canonicalize before comparing.
	var left, right any
	if json.Unmarshal(a, &left) != nil || json.Unmarshal(b, &right) != nil {
		return false
	}
	l, _ := json.Marshal(left)
	r, _ := json.Marshal(right)
	return bytes.Equal(l, r)
}

// RunCatalogAction serializes execution per domain across Control replicas.
// The callback uses the existing business repositories via other connections.
// An external write always uses the same request ID and expected revision.
func (p *Postgres) RunCatalogAction(ctx context.Context, actor domain.CatalogUpdateActor, kind, id string, run func(context.Context, *domain.CatalogUpdate) error) (domain.CatalogUpdate, error) {
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.CatalogUpdate{}, err
	}
	defer tx.Rollback()
	var locked bool
	if err := tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended($1,0))`, "catalog-actions:"+kind).Scan(&locked); err != nil {
		return domain.CatalogUpdate{}, err
	}
	if !locked {
		return domain.CatalogUpdate{}, domain.NewError(503, "update_domain_busy", "同类更新正在执行，请用原任务或原请求 ID 恢复")
	}
	if _, err := catalogUpdateAccount(ctx, tx, actor, false); err != nil {
		return domain.CatalogUpdate{}, err
	}
	task, err := scanCatalogUpdate(tx.QueryRowContext(ctx, `SELECT state FROM control_catalog_update
		WHERE task_id=$1 AND organization_id=$2 AND subject=$3 AND kind=$4 AND environment=$5 FOR UPDATE`,
		id, actor.OrganizationID, actor.Subject, kind, actor.Environment))
	if err != nil {
		return domain.CatalogUpdate{}, err
	}
	if task.Operation == "" {
		return task, domain.NewError(409, "update_operation_invalid", "简介任务使用分步推进工具")
	}
	if task.Stage == domain.CatalogUpdateAborted {
		return task, domain.NewError(409, "update_task_aborted", "原技能任务已作废，不可恢复写入")
	}
	if task.Stage == domain.CatalogUpdateVerified {
		return task, nil
	}
	if err := run(ctx, &task); err != nil {
		return task, err
	}
	task.UpdatedAt = time.Now().UTC()
	raw, err := json.Marshal(task)
	if err != nil {
		return task, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE control_catalog_update SET state=$2 WHERE task_id=$1`, task.ID, raw); err != nil {
		return task, err
	}
	return task, tx.Commit()
}
