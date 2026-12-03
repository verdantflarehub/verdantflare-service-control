package control

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

type catalogCredentialContextKey struct{}

func catalogCredentialTask(ctx context.Context) string {
	task, _ := ctx.Value(catalogCredentialContextKey{}).(string)
	return task
}

func credentialOperation(action string) string {
	switch action {
	case "create", "rotate":
		return "model.credential_" + action
	default:
		return ""
	}
}

// PrepareSpecialistModelCredential persists only channel metadata. The single
// upload handle is returned once and its plaintext never enters the task.
func (s *Service) PrepareSpecialistModelCredential(ctx context.Context, identity MCPIdentity, action string, input PrepareModelCredentialInput) (ModelCredentialPreparation, error) {
	empty := ModelCredentialPreparation{}
	op := credentialOperation(action)
	if op == "" || identity.Purpose != MCPTokenPurposeModel || identity.TokenID == "" {
		return empty, domain.NewError(400, "update_operation_invalid", "请选择模型渠道创建或凭据轮换")
	}
	if err := validateModelOpsWrite(input.ModelID, input.RequestID, input.ExpectedGatewayRevision); err != nil {
		return empty, err
	}
	repo, actor, kind, err := s.catalogUpdateAccess(ctx, identity)
	if err != nil {
		return empty, err
	}
	runner, ok := repo.(catalogActionRunner)
	if !ok {
		return empty, domain.NewError(503, "update_workflow_unavailable", "凭据更新任务不可用")
	}
	candidate, err := json.Marshal(input)
	if err != nil {
		return empty, err
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return empty, err
	}
	now := s.now()
	task, err := repo.CreateCatalogUpdate(ctx, actor, domain.CatalogUpdate{
		ID: "cupt_" + hex.EncodeToString(random[:]), RequestID: input.RequestID, ObjectID: input.ModelID, Kind: kind, Operation: op,
		Environment: actor.Environment, Stage: domain.CatalogUpdateBaseline, Candidate: candidate, CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		return empty, err
	}
	var prepared ModelCredentialPreparation
	task, err = runner.RunCatalogAction(ctx, actor, kind, task.ID, func(ctx context.Context, task *domain.CatalogUpdate) error {
		if task.Stage != domain.CatalogUpdateBaseline && task.Stage != domain.CatalogUpdateReady {
			return domain.NewError(409, "update_stage_invalid", "凭据已执行，请回读原任务")
		}
		var stored PrepareModelCredentialInput
		if err := json.Unmarshal(task.Candidate, &stored); err != nil {
			return err
		}
		if stored != input {
			return catalogStateMismatch()
		}
		if task.Stage == domain.CatalogUpdateReady {
			digest, err := catalogActionDigest(task)
			if err != nil || digest != task.CandidateSHA256 {
				return catalogStateMismatch()
			}
		}
		ctx = context.WithValue(ctx, catalogActionContextKey{}, catalogActionPermit{identity.Subject, op})
		ctx = context.WithValue(ctx, catalogCredentialContextKey{}, task.ID)
		var err error
		stored.RequestID = task.ID
		prepared, err = s.prepareModelCredential(ctx, identity, stored, action)
		if err != nil {
			return err
		}
		if task.Stage == domain.CatalogUpdateBaseline {
			task.Baseline, err = json.Marshal(map[string]string{"gatewayRevision": stored.ExpectedGatewayRevision})
			if err != nil {
				return err
			}
			task.CandidateSHA256, err = catalogActionDigest(task)
			if err != nil {
				return err
			}
			recordCatalogActionStage(task, domain.CatalogUpdateCandidate, s)
			recordCatalogActionStage(task, domain.CatalogUpdateReady, s)
		}
		return nil
	})
	if err != nil {
		return empty, err
	}
	if prepared.Handle == "" {
		return empty, domain.NewError(409, "update_stage_invalid", "凭据已执行，请查看原任务")
	}
	prepared.TaskID = task.ID
	prepared.UploadPath = "/api/control/mcp/update-specialists/" + task.ID + "/credentials/" + prepared.Handle
	return prepared, nil
}

func (s *Service) UploadSpecialistModelCredential(ctx context.Context, identity MCPIdentity, taskID, handle, credential string) (domain.CatalogUpdate, error) {
	empty := domain.CatalogUpdate{}
	if identity.Purpose != MCPTokenPurposeModel || identity.TokenID == "" || !catalogUpdateTaskID.MatchString(taskID) {
		return empty, domain.NewError(403, "update_forbidden", "需要有效的模型更新专员任务与令牌")
	}
	repo, actor, kind, err := s.catalogUpdateAccess(ctx, identity)
	if err != nil {
		return empty, err
	}
	runner, ok := repo.(catalogActionRunner)
	if !ok {
		return empty, domain.NewError(503, "update_workflow_unavailable", "凭据更新任务不可用")
	}
	existing, err := repo.GetCatalogUpdate(ctx, actor, kind, taskID)
	if err != nil {
		return empty, err
	}
	if existing.Operation != "model.credential_create" && existing.Operation != "model.credential_rotate" {
		return empty, domain.NewError(409, "update_operation_invalid", "任务未授权凭据操作")
	}
	for range 2 {
		task, err := runner.RunCatalogAction(ctx, actor, kind, taskID, func(ctx context.Context, task *domain.CatalogUpdate) error {
			digest, err := catalogActionDigest(task)
			if err != nil || digest != task.CandidateSHA256 {
				return catalogStateMismatch()
			}
			var candidate PrepareModelCredentialInput
			if err := json.Unmarshal(task.Candidate, &candidate); err != nil {
				return err
			}
			switch task.Stage {
			case domain.CatalogUpdateReady:
				ctx = context.WithValue(ctx, catalogActionContextKey{}, catalogActionPermit{identity.Subject, task.Operation})
				ctx = context.WithValue(ctx, catalogCredentialContextKey{}, task.ID)
				status, err := s.UploadModelCredential(ctx, identity, handle, credential)
				if err != nil {
					return err
				}
				task.Receipt, err = json.Marshal(status)
				if err != nil {
					return err
				}
				recordCatalogActionStage(task, domain.CatalogUpdateApplied, s)
			case domain.CatalogUpdateApplied:
				var status ModelCredentialStatus
				if json.Unmarshal(task.Receipt, &status) != nil || status.Status != "applied" {
					return catalogStateMismatch()
				}
				snapshot, err := s.GatewayModelSnapshot(ctx, identity.Subject, task.ObjectID)
				if err != nil {
					return err
				}
				if !modelOpsRevisionPattern.MatchString(status.GatewayRevision) || snapshot.Revision != status.GatewayRevision {
					return catalogStateMismatch()
				}
				for _, channel := range snapshot.Channels {
					if channel.ID != status.ChannelID || !channel.CredentialConfigured {
						continue
					}
					if task.Operation == "model.credential_create" && (channel.Name != candidate.ChannelName || channel.UpstreamModel != candidate.UpstreamModelID) {
						continue
					}
					task.Result, err = json.Marshal(map[string]any{"channelId": channel.ID, "credentialConfigured": true, "gatewayRevision": snapshot.Revision})
					if err != nil {
						return err
					}
					recordCatalogActionStage(task, domain.CatalogUpdateVerified, s)
					return nil
				}
				return catalogStateMismatch()
			default:
				return domain.NewError(409, "update_stage_invalid", "凭据更新尚未进入上传阶段")
			}
			return nil
		})
		if err != nil || task.Stage == domain.CatalogUpdateVerified {
			return task, err
		}
	}
	return empty, domain.NewError(409, "update_stage_invalid", "凭据状态待回读")
}
