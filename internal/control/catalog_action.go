package control

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

type CatalogActionInput struct {
	RequestID string          `json:"requestId"`
	ObjectID  string          `json:"objectId"`
	Operation string          `json:"operation"`
	Candidate json.RawMessage `json:"candidate"`
}

type catalogActionRunner interface {
	RunCatalogAction(context.Context, domain.CatalogUpdateActor, string, string, func(context.Context, *domain.CatalogUpdate) error) (domain.CatalogUpdate, error)
}

type catalogActionContextKey struct{}

func catalogOperationForIdentity(identity MCPIdentity, kind, operation string) bool {
	return validCatalogOperation(kind, operation) && (identity.Purpose != CatalogEntitlementSessionPurpose || operation == "app.entitlement")
}

type catalogActionPermit struct{ subject, operation string }

// Only the task executor can install this value. Handler JSON, headers and
// knowledge of a task ID cannot authorize a legacy business method.
func (s *Service) requireCatalogAction(ctx context.Context, subject string, operations ...string) error {
	if !s.CatalogUpdateEnforced() {
		return nil
	}
	permit, ok := ctx.Value(catalogActionContextKey{}).(catalogActionPermit)
	if ok && permit.subject == subject {
		for _, allowed := range operations {
			if permit.operation == allowed {
				return nil
			}
		}
	}
	return domain.NewError(409, "update_specialist_required", "请通过对应更新专员发起任务")
}

func decodeCatalogCandidate[T any](raw json.RawMessage) (T, error) {
	var result T
	body := bytes.TrimSpace(raw)
	if len(body) < 2 || body[0] != '{' || len(body) > 48<<10 {
		return result, domain.NewError(400, "update_candidate_invalid", "候选须为受支持的 JSON 对象")
	}
	d := json.NewDecoder(bytes.NewReader(body))
	d.DisallowUnknownFields()
	if d.Decode(&result) != nil || d.Decode(new(any)) != io.EOF {
		return result, domain.NewError(400, "update_candidate_invalid", "候选包含无效或未声明字段")
	}
	return result, nil
}

func catalogActionDigest(task *domain.CatalogUpdate) (string, error) {
	var candidate, baseline any
	for _, part := range []struct {
		raw json.RawMessage
		dst *any
	}{{task.Candidate, &candidate}, {task.Baseline, &baseline}} {
		if err := json.Unmarshal(part.raw, part.dst); err != nil {
			return "", err
		}
	}
	raw, err := json.Marshal([]any{"catalog-action-v1", task.Environment, task.Operation, task.ObjectID, candidate, baseline})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:]), nil
}

func recordCatalogActionStage(task *domain.CatalogUpdate, stage domain.CatalogUpdateStage, s *Service) {
	task.Stage = stage
	task.Steps = append(task.Steps, domain.CatalogUpdateStep{Stage: stage, At: s.now()})
}

func validCatalogOperation(kind, operation string) bool {
	switch operation {
	case "skill.editorial", "skill.publish", "skill.withdraw", "skill.version.publish", "skill.version.rollback", "skill.version.withdraw":
		return kind == "skill"
	case "app.editorial", "app.legacy_editorial", "app.register", "app.candidate", "app.release", "app.entitlement", "app.enabled", "app.station_grant", "app.station_revoke":
		return kind == "app"
	case "model.editorial", "model.billing", "model.channel", "model.disable", "model.alias", "model.metadata", "model.publish", "model.unpublish", "model.group", "model.legacy_prepare", "model.legacy_abort", "model.legacy_rollback", "model.probe":
		return kind == "model"
	default:
		return false
	}
}

// RunCatalogAction starts or resumes a task and advances it until verified or
// the first failed check. No client supplies the check result or the phase to run.
func (s *Service) RunCatalogAction(ctx context.Context, identity MCPIdentity, input CatalogActionInput, id string) (domain.CatalogUpdate, error) {
	repo, actor, kind, err := s.catalogUpdateAccess(ctx, identity)
	if err != nil {
		return domain.CatalogUpdate{}, err
	}
	runner, ok := repo.(catalogActionRunner)
	if !ok {
		return domain.CatalogUpdate{}, domain.NewError(503, "update_workflow_unavailable", "更新任务执行器不可用")
	}
	if id == "" {
		if !catalogOperationForIdentity(identity, kind, input.Operation) || !gatewayRequestIDPattern.MatchString(input.RequestID) ||
			!catalogUpdateObjectID.MatchString(input.ObjectID) || strings.Contains(input.ObjectID, "..") {
			return domain.CatalogUpdate{}, domain.NewError(400, "update_operation_invalid", "对象、专员操作或请求 ID 无效")
		}
		// Decode before persistence so unsupported or secret-bearing field names
		// can never be stored in a workflow record.
		if _, err := catalogActionCandidate(input.Operation, input.Candidate); err != nil {
			return domain.CatalogUpdate{}, err
		}
		var key [16]byte
		if _, err := rand.Read(key[:]); err != nil {
			return domain.CatalogUpdate{}, err
		}
		now := s.now()
		task, err := repo.CreateCatalogUpdate(ctx, actor, domain.CatalogUpdate{
			ID: "cupt_" + hex.EncodeToString(key[:]), RequestID: input.RequestID, ObjectID: input.ObjectID, Kind: kind,
			Operation: input.Operation, Candidate: input.Candidate, Environment: actor.Environment, Stage: domain.CatalogUpdateBaseline, CreatedAt: now, UpdatedAt: now,
		})
		if err != nil {
			return task, err
		}
		id = task.ID
	}
	if !catalogUpdateTaskID.MatchString(id) {
		return domain.CatalogUpdate{}, domain.NewError(400, "update_task_id_invalid", "更新任务 ID 格式无效")
	}
	currentTask, err := repo.GetCatalogUpdate(ctx, actor, kind, id)
	if err != nil {
		return currentTask, err
	}
	managedSkillWrite := strings.HasPrefix(currentTask.Operation, "skill.version.")
	if currentTask.Operation == "skill.withdraw" && s.skillVersionsEnabled {
		versionRepo, err := s.versionRepository()
		if err != nil {
			return currentTask, err
		}
		state, err := versionRepo.SkillVersionState(ctx)
		if err != nil {
			return currentTask, err
		}
		managedSkillWrite = state.Mode == "active"
	}
	if managedSkillWrite {
		versionRepo, err := s.versionRepository()
		if err != nil {
			return currentTask, err
		}
		for range 3 {
			task, err := versionRepo.RunSkillVersionAction(ctx, actor, id)
			if err != nil && task.ID != "" {
				return task, &domain.CatalogTaskFailure{Err: err, TaskID: task.ID, Stage: task.Stage}
			}
			if err != nil || task.Stage == domain.CatalogUpdateVerified {
				return task, err
			}
		}
		return currentTask, domain.NewError(409, "update_stage_invalid", "独立版本任务未达到已验证阶段")
	}

	for range 3 {
		task, err := runner.RunCatalogAction(ctx, actor, kind, id, func(ctx context.Context, task *domain.CatalogUpdate) error {
			if !catalogOperationForIdentity(identity, kind, task.Operation) {
				return domain.NewError(409, "update_operation_invalid", "任务操作不属于当前专员")
			}
			candidate, err := catalogActionCandidate(task.Operation, task.Candidate)
			if err != nil {
				return err
			}
			phase := task.Stage
			if phase != domain.CatalogUpdateBaseline {
				digest, err := catalogActionDigest(task)
				if err != nil || digest != task.CandidateSHA256 {
					return domain.NewError(409, "update_candidate_changed", "任务候选或基线发生变化")
				}
			}
			if phase == domain.CatalogUpdateReady {
				ctx = context.WithValue(ctx, catalogActionContextKey{}, catalogActionPermit{actor.Subject, task.Operation})
			}
			evidence, err := s.runCatalogActionPhase(ctx, identity, task, candidate)
			if err != nil {
				return err
			}
			raw, err := json.Marshal(evidence)
			if err != nil {
				return err
			}
			switch phase {
			case domain.CatalogUpdateBaseline:
				task.Baseline = raw
				task.CandidateSHA256, err = catalogActionDigest(task)
				if err != nil {
					return err
				}
				recordCatalogActionStage(task, domain.CatalogUpdateCandidate, s)
				recordCatalogActionStage(task, domain.CatalogUpdateReady, s)
			case domain.CatalogUpdateReady:
				task.Receipt = raw
				recordCatalogActionStage(task, domain.CatalogUpdateApplied, s)
			case domain.CatalogUpdateApplied:
				task.Result = raw
				recordCatalogActionStage(task, domain.CatalogUpdateVerified, s)
			default:
				return domain.NewError(409, "update_stage_invalid", "任务阶段不能执行")
			}
			return nil
		})
		if err != nil {
			var failure *domain.Error
			if task.ID != "" && errors.As(err, &failure) {
				return task, domain.NewError(failure.Status, failure.Code, fmt.Sprintf("%s（更新任务 %s，阶段 %s）", failure.Message, task.ID, task.Stage))
			}
			return task, err
		}
		if task.Stage == domain.CatalogUpdateVerified {
			return task, nil
		}
	}
	return domain.CatalogUpdate{}, domain.NewError(409, "update_stage_invalid", "任务未达到已验证阶段")
}
