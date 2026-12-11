package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/verdantflarehub/verdantflare-service-control/internal/control"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

func (endpoint mcpEndpoint) visibleTools(scopes []string) []hubMCPTool {
	indices := make(map[string]int)
	owners := make(map[string][]string)
	tools := make([]hubMCPTool, 0)
	for _, scope := range scopes {
		for _, tool := range endpoint.tools(scope) {
			owners[tool.Name] = append(owners[tool.Name], scope)
			if _, exists := indices[tool.Name]; !exists {
				indices[tool.Name] = len(tools)
				tools = append(tools, tool)
			}
		}
	}
	for name, domains := range owners {
		if len(domains) > 1 && (name == "update_specialist.read" || name == "update_specialist.start" || name == "update_specialist.run") {
			schema := tools[indices[name]].InputSchema
			props := schema["properties"].(map[string]any)
			props["scope"] = map[string]any{"type": "string", "enum": domains}
			required, _ := schema["required"].([]string)
			schema["required"] = append(slices.Clone(required), "scope")
		}
	}
	return tools
}

func (endpoint mcpEndpoint) callAuthorized(r *http.Request, id *control.MCPIdentity, name string, args json.RawMessage) (any, error) {
	var candidates []string
	for _, scope := range id.Scopes {
		for _, tool := range endpoint.tools(scope) {
			if tool.Name == name {
				candidates = append(candidates, scope)
				break
			}
		}
	}
	if len(candidates) == 0 {
		return nil, domain.NewError(403, "MCP_TOOL_FORBIDDEN", "令牌未获此工具权限")
	}
	id.Purpose = candidates[0]
	if len(candidates) > 1 && strings.HasPrefix(name, catalogUpdatePrefix) {
		if endpoint.readTask != nil && (name == "update_specialist.get" || name == "update_specialist.advance" || name == "update_specialist.resume") {
			var input struct {
				TaskID string `json:"taskId"`
			}
			if err := json.Unmarshal(args, &input); err != nil || input.TaskID == "" {
				return nil, domain.NewError(400, "update_task_id_invalid", "请提供任务 ID")
			}
			for _, scope := range candidates {
				id.Purpose = scope
				_, err := endpoint.readTask(r.Context(), *id, input.TaskID)
				if err == nil {
					return endpoint.call(r, *id, name, args)
				}
				var failure *domain.Error
				if !errors.As(err, &failure) || failure.Status != 404 {
					return nil, err
				}
			}
			return nil, domain.NewError(404, "update_task_not_found", "找不到当前业务权限下的任务")
		}
		var fields map[string]json.RawMessage
		var scope string
		if json.Unmarshal(args, &fields) != nil || json.Unmarshal(fields["scope"], &scope) != nil || !slices.Contains(candidates, scope) {
			return nil, domain.NewError(400, "MCP_SCOPE_REQUIRED", "请指定工具已获授权的业务范围")
		}
		delete(fields, "scope")
		var err error
		args, err = json.Marshal(fields)
		if err != nil {
			return nil, err
		}
		id.Purpose = scope
	}
	return endpoint.call(r, *id, name, args)
}
