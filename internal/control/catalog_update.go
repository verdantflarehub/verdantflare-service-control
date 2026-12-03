package control

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

type catalogUpdateRepository interface {
	ReadCatalogUpdateBaseline(context.Context, domain.CatalogUpdateActor, domain.CatalogUpdateBaselineRecord) (domain.CatalogUpdateBaselineRecord, error)
	CreateCatalogUpdate(context.Context, domain.CatalogUpdateActor, domain.CatalogUpdate) (domain.CatalogUpdate, error)
	GetCatalogUpdate(context.Context, domain.CatalogUpdateActor, string, string) (domain.CatalogUpdate, error)
	GetCatalogUpdateByRequest(context.Context, domain.CatalogUpdateActor, string, string) (domain.CatalogUpdate, error)
	AdvanceCatalogUpdate(context.Context, domain.CatalogUpdateActor, string, string, domain.CatalogUpdateStage) (domain.CatalogUpdate, error)
}

type StartCatalogUpdateInput struct {
	RequestID        string `json:"requestId"`
	ObjectID         string `json:"objectId"`
	ExpectedRevision *int   `json:"expectedRevision"`
	Summary          string `json:"summary"`
}

const CatalogEntitlementSessionPurpose = "app_entitlement_session"

var catalogUpdateObjectID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$`)
var catalogUpdateTaskID = regexp.MustCompile(`^cupt_[a-f0-9]{32}$`)

func (s *Service) ConfigureCatalogUpdateWorkflow(environment string, enabled bool) {
	if enabled && (environment == "test" || environment == "development" || environment == "production") {
		s.catalogUpdateEnvironment = environment
	}
}

func (s *Service) CatalogUpdateEnforced() bool { return s.catalogUpdateEnvironment != "" }

func (s *Service) requireCatalogSpecialist() error {
	if s.CatalogUpdateEnforced() {
		return domain.NewError(409, "update_specialist_required", "请使用对应更新专员的 update_specialist.start 发起更新")
	}
	return nil
}

func (s *Service) catalogUpdateAccess(ctx context.Context, identity MCPIdentity) (catalogUpdateRepository, domain.CatalogUpdateActor, string, error) {
	actor := domain.CatalogUpdateActor{}
	repo, ok := s.repository.(catalogUpdateRepository)
	if !s.CatalogUpdateEnforced() || !ok {
		return nil, actor, "", domain.NewError(503, "update_workflow_unavailable", "当前环境未启用持久化更新专员")
	}
	var kind string
	switch identity.Purpose {
	case MCPTokenPurposeApp, CatalogEntitlementSessionPurpose:
		kind = "app"
	case MCPTokenPurposeModel:
		kind = "model"
	case MCPTokenPurposeSkill:
		kind = "skill"
	default:
		return nil, actor, "", domain.NewError(403, "mcp_token_wrong_entry", "令牌用途不支持更新专员")
	}
	role := "customer_success_admin"
	if identity.Purpose != CatalogEntitlementSessionPurpose {
		_, requiredRole, err := mcpTokenPurpose(identity.Purpose)
		if err != nil {
			return nil, actor, "", err
		}
		role = requiredRole
	} else if identity.TokenID != "" {
		return nil, actor, "", domain.NewError(403, "update_forbidden", "权益会话入口不接受 MCP 令牌")
	}
	organization, roles, _, err := s.activeOrganization(ctx, identity.Subject)
	if err != nil {
		return nil, actor, "", err
	}
	if organization.Status == "冻结" || !hasAnyRole(roles, role) {
		return nil, actor, "", domain.NewError(403, "update_forbidden", "需要具有当前组织运营权限的对应令牌")
	}
	return repo, domain.CatalogUpdateActor{
		Subject: identity.Subject, OrganizationID: organization.OrganizationID, TokenID: identity.TokenID,
		Purpose: identity.Purpose, Role: role, Environment: s.catalogUpdateEnvironment,
	}, kind, nil
}

func (s *Service) ReadCatalogUpdateBaseline(ctx context.Context, identity MCPIdentity, id string) (domain.CatalogUpdateBaselineRecord, error) {
	repo, actor, kind, err := s.catalogUpdateAccess(ctx, identity)
	if err != nil {
		return domain.CatalogUpdateBaselineRecord{}, err
	}
	if !catalogUpdateObjectID.MatchString(id) {
		return domain.CatalogUpdateBaselineRecord{}, domain.NewError(400, "update_object_id_invalid", "目录对象 ID 格式无效")
	}
	return repo.ReadCatalogUpdateBaseline(ctx, actor, domain.CatalogUpdateBaselineRecord{Kind: kind, ObjectID: id, Environment: s.catalogUpdateEnvironment})
}

func (s *Service) StartCatalogUpdate(ctx context.Context, identity MCPIdentity, input StartCatalogUpdateInput) (domain.CatalogUpdate, error) {
	repo, actor, kind, err := s.catalogUpdateAccess(ctx, identity)
	if err != nil {
		return domain.CatalogUpdate{}, err
	}
	input.Summary = strings.TrimSpace(input.Summary)
	if !gatewayRequestIDPattern.MatchString(input.RequestID) || !catalogUpdateObjectID.MatchString(input.ObjectID) ||
		input.ExpectedRevision == nil || *input.ExpectedRevision < 0 || (kind != "model" && *input.ExpectedRevision == 0) ||
		input.Summary == "" || utf8.RuneCountInString(input.Summary) > 500 || strings.ContainsRune(input.Summary, '\x00') {
		return domain.CatalogUpdate{}, domain.NewError(400, "update_input_invalid", "须提供请求 ID、对象 ID、当前修订及 1–500 字简介")
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return domain.CatalogUpdate{}, err
	}
	now := s.now()
	task := domain.CatalogUpdate{
		ID: "cupt_" + hex.EncodeToString(id[:]), RequestID: input.RequestID, ObjectID: input.ObjectID, Kind: kind,
		Stage: domain.CatalogUpdateBaseline, Environment: s.catalogUpdateEnvironment,
		BaselineRevision: *input.ExpectedRevision, CandidateSummary: input.Summary, CreatedAt: now, UpdatedAt: now,
	}
	return repo.CreateCatalogUpdate(ctx, actor, task)
}

func (s *Service) CatalogUpdate(ctx context.Context, identity MCPIdentity, id string) (domain.CatalogUpdate, error) {
	repo, actor, kind, err := s.catalogUpdateAccess(ctx, identity)
	if err != nil {
		return domain.CatalogUpdate{}, err
	}
	if !catalogUpdateTaskID.MatchString(id) {
		return domain.CatalogUpdate{}, domain.NewError(400, "update_task_id_invalid", "更新任务 ID 格式无效")
	}
	task, err := repo.GetCatalogUpdate(ctx, actor, kind, id)
	if err == nil && identity.Purpose == CatalogEntitlementSessionPurpose && task.Operation != "app.entitlement" {
		return domain.CatalogUpdate{}, domain.NewError(404, "update_task_not_found", "找不到属于该权益入口的任务")
	}
	return task, err
}

func (s *Service) CatalogUpdateByRequest(ctx context.Context, identity MCPIdentity, requestID string) (domain.CatalogUpdate, error) {
	repo, actor, kind, err := s.catalogUpdateAccess(ctx, identity)
	if err != nil {
		return domain.CatalogUpdate{}, err
	}
	if !gatewayRequestIDPattern.MatchString(requestID) {
		return domain.CatalogUpdate{}, domain.NewError(400, "update_request_id_invalid", "更新请求 ID 格式无效")
	}
	task, err := repo.GetCatalogUpdateByRequest(ctx, actor, kind, requestID)
	if err == nil && !catalogOperationForIdentity(identity, kind, task.Operation) {
		return domain.CatalogUpdate{}, domain.NewError(404, "update_task_not_found", "找不到属于该入口的任务")
	}
	return task, err
}

func (s *Service) AdvanceCatalogUpdate(ctx context.Context, identity MCPIdentity, id string, stage domain.CatalogUpdateStage) (domain.CatalogUpdate, error) {
	repo, actor, kind, err := s.catalogUpdateAccess(ctx, identity)
	if err != nil {
		return domain.CatalogUpdate{}, err
	}
	if !catalogUpdateTaskID.MatchString(id) {
		return domain.CatalogUpdate{}, domain.NewError(400, "update_task_id_invalid", "更新任务 ID 格式无效")
	}
	return repo.AdvanceCatalogUpdate(ctx, actor, kind, id, stage)
}
