package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"

	"github.com/verdantflarehub/verdantflare-service-control/internal/control"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

const catalogUpdatePrefix = "update_specialist."

func (s *Server) withCatalogUpdateTools(base func(string) []hubMCPTool) func(string) []hubMCPTool {
	return func(purpose string) []hubMCPTool {
		tools := base(purpose)
		if !s.service.CatalogUpdateEnforced() {
			return tools
		}
		field := map[string]any{"type": "string"}
		schema := func(properties map[string]any, required ...string) map[string]any {
			return map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
		}
		if purpose == control.MCPTokenPurposeApp {
			tools = append(tools, hubMCPTool{Name: "update_specialist.entitlement", Description: "回读应用和组织权益的预期修订。", InputSchema: schema(map[string]any{
				"objectId": field, "organizationId": field,
			}, "objectId", "organizationId")})
		}
		if purpose == control.MCPTokenPurposeModel {
			tools = append(tools, hubMCPTool{Name: "update_specialist.credentials.prepare", Description: "发起渠道创建或轮换任务，获取属于该任务的短时上传句柄。密钥只通过独立 HTTPS 上传。", InputSchema: schema(map[string]any{
				"action": map[string]any{"type": "string", "enum": []string{"create", "rotate"}}, "candidate": map[string]any{"type": "object"},
			}, "action", "candidate")})
		}
		return append(tools,
			hubMCPTool{Name: "update_specialist.run", Description: "自动校验、执行并回读当前领域的固定更新操作。候选字段见对应专员流程。", InputSchema: schema(map[string]any{
				"requestId": field, "objectId": field, "operation": field, "candidate": map[string]any{"type": "object"},
			}, "requestId", "objectId", "operation", "candidate")},
			hubMCPTool{Name: "update_specialist.resume", Description: "按原任务回读并继续受控更新，不重新提交候选。", InputSchema: schema(map[string]any{"taskId": field}, "taskId")},
			hubMCPTool{Name: "update_specialist.read", Description: "回读对应目录对象的当前简介及修订。", InputSchema: schema(map[string]any{"objectId": field}, "objectId")},
			hubMCPTool{Name: "update_specialist.start", Description: "为对应目录对象创建简介更新任务，保留当前修订和候选。", InputSchema: schema(map[string]any{
				"requestId": field, "objectId": field, "expectedRevision": map[string]any{"type": "integer", "minimum": 0}, "summary": map[string]any{"type": "string", "minLength": 1, "maxLength": 500},
			}, "requestId", "objectId", "expectedRevision", "summary")},
			hubMCPTool{Name: "update_specialist.get", Description: "回读当前账号发起的更新任务与执行回执。", InputSchema: schema(map[string]any{"taskId": field}, "taskId")},
			hubMCPTool{Name: "update_specialist.advance", Description: "按当前阶段推进一项服务端校验或写入。超时后先回读原任务。", InputSchema: schema(map[string]any{
				"taskId": field, "expectedStage": map[string]any{"type": "string", "enum": []string{"baseline", "candidate", "ready", "applied"}},
			}, "taskId", "expectedStage")},
		)
	}
}

func decodeCatalogUpdateInput(raw json.RawMessage, target any) error {
	if len(raw) > 48<<10 || len(bytes.TrimSpace(raw)) == 0 || bytes.TrimSpace(raw)[0] != '{' {
		return domain.NewError(400, "update_input_invalid", "更新参数必须为 JSON 对象，最多 48 KiB")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil || decoder.Decode(new(any)) != io.EOF {
		return domain.NewError(400, "update_input_invalid", "更新参数无效或包含未定义字段")
	}
	return nil
}

func (s *Server) callCatalogUpdateTool(r *http.Request, identity control.MCPIdentity, name string, raw json.RawMessage) (any, error) {
	if !s.service.CatalogUpdateEnforced() {
		return nil, domain.NewError(404, "TOOL_NOT_FOUND", "当前入口未启用更新专员工具")
	}
	ctx := r.Context()
	switch name {
	case "update_specialist.entitlement":
		var input struct {
			ObjectID       string `json:"objectId"`
			OrganizationID string `json:"organizationId"`
		}
		if err := decodeCatalogUpdateInput(raw, &input); err != nil {
			return nil, err
		}
		return s.service.ReadCatalogEntitlement(ctx, identity, input.ObjectID, input.OrganizationID)
	case "update_specialist.credentials.prepare":
		var input struct {
			Action    string                              `json:"action"`
			Candidate control.PrepareModelCredentialInput `json:"candidate"`
		}
		if err := decodeCatalogUpdateInput(raw, &input); err != nil {
			return nil, err
		}
		return s.service.PrepareSpecialistModelCredential(ctx, identity, input.Action, input.Candidate)
	case "update_specialist.run":
		var input control.CatalogActionInput
		if err := decodeCatalogUpdateInput(raw, &input); err != nil {
			return nil, err
		}
		return s.service.RunCatalogAction(ctx, identity, input, "")
	case "update_specialist.resume":
		var input struct {
			TaskID string `json:"taskId"`
		}
		if err := decodeCatalogUpdateInput(raw, &input); err != nil {
			return nil, err
		}
		return s.service.RunCatalogAction(ctx, identity, control.CatalogActionInput{}, input.TaskID)
	case "update_specialist.read":
		var input struct {
			ObjectID string `json:"objectId"`
		}
		if err := decodeCatalogUpdateInput(raw, &input); err != nil {
			return nil, err
		}
		return s.service.ReadCatalogUpdateBaseline(ctx, identity, input.ObjectID)
	case "update_specialist.start":
		var input control.StartCatalogUpdateInput
		if err := decodeCatalogUpdateInput(raw, &input); err != nil {
			return nil, err
		}
		return s.service.StartCatalogUpdate(ctx, identity, input)
	case "update_specialist.get":
		var input struct {
			TaskID string `json:"taskId"`
		}
		if err := decodeCatalogUpdateInput(raw, &input); err != nil {
			return nil, err
		}
		return s.service.CatalogUpdate(ctx, identity, input.TaskID)
	case "update_specialist.advance":
		var input struct {
			TaskID        string                    `json:"taskId"`
			ExpectedStage domain.CatalogUpdateStage `json:"expectedStage"`
		}
		if err := decodeCatalogUpdateInput(raw, &input); err != nil {
			return nil, err
		}
		return s.service.AdvanceCatalogUpdate(ctx, identity, input.TaskID, input.ExpectedStage)
	default:
		return nil, domain.NewError(404, "TOOL_NOT_FOUND", "更新专员工具不存在")
	}
}
