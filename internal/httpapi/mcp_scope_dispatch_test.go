package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/verdantflarehub/verdantflare-service-control/internal/control"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"github.com/verdantflarehub/verdantflare-service-control/internal/store"
)

func TestResumeUsesAuthorizedPersistedDomain(t *testing.T) {
	var called []string
	endpoint := mcpEndpoint{
		tools: func(string) []hubMCPTool { return []hubMCPTool{{Name: "update_specialist.resume"}} },
		readTask: func(_ context.Context, id control.MCPIdentity, taskID string) (domain.CatalogUpdate, error) {
			if taskID == "original" && id.Purpose == control.MCPTokenPurposeModel {
				return domain.CatalogUpdate{}, nil
			}
			return domain.CatalogUpdate{}, domain.NewError(404, "update_task_not_found", "missing")
		},
		call: func(_ *http.Request, id control.MCPIdentity, _ string, _ json.RawMessage) (any, error) {
			called = append(called, id.Purpose)
			return nil, nil
		},
	}
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	id := control.MCPIdentity{Scopes: []string{control.MCPTokenPurposeApp, control.MCPTokenPurposeModel}}
	args := json.RawMessage(`{"taskId":"original"}`)
	if _, err := endpoint.callAuthorized(req, &id, "update_specialist.resume", args); err != nil {
		t.Fatal(err)
	}
	id.Scopes = []string{control.MCPTokenPurposeApp, control.MCPTokenPurposeSkill}
	if _, err := endpoint.callAuthorized(req, &id, "update_specialist.resume", args); err == nil {
		t.Fatal("task from removed domain resumed")
	}
	if len(called) != 1 || called[0] != control.MCPTokenPurposeModel {
		t.Fatalf("unexpected mutations: %v", called)
	}
}

func TestDispatchUsesRediscoveredToolsAfterScopeRemoval(t *testing.T) {
	app, model := control.MCPTokenPurposeApp, control.MCPTokenPurposeModel
	calls := 0
	endpoint := mcpEndpoint{
		tools: func(scope string) []hubMCPTool { return []hubMCPTool{{Name: scope + ".get"}} },
		call: func(_ *http.Request, _ control.MCPIdentity, _ string, _ json.RawMessage) (any, error) {
			calls++
			return nil, nil
		},
	}
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	id := control.MCPIdentity{Scopes: []string{app, model}}
	if _, err := endpoint.callAuthorized(req, &id, model+".get", nil); err != nil {
		t.Fatal(err)
	}
	id = control.MCPIdentity{Scopes: []string{app}, Purpose: app}
	visible := endpoint.visibleTools(id.Scopes)
	if len(visible) != 1 || visible[0].Name != app+".get" {
		t.Fatal("unexpected tool discovery after removal")
	}
	_, err := endpoint.callAuthorized(req, &id, model+".get", nil)
	var failure *domain.Error
	if !errors.As(err, &failure) || failure.Code != "MCP_TOOL_FORBIDDEN" || calls != 1 {
		t.Fatal("removed tool reached a business handler")
	}
	if _, err := endpoint.callAuthorized(req, &id, app+".get", nil); err != nil || calls != 2 {
		t.Fatal("remaining tool did not reach its business handler")
	}
}

func TestCombinedTokenAssetFailureReceipt(t *testing.T) {
	ctx := context.Background()
	const subject = "00000000-0000-4000-8000-000000000001"
	repo := store.NewMemoryBootstrap()
	if _, _, err := repo.SetAssetOperator(subject, domain.AssetOfficialOrganization, true); err != nil {
		t.Fatal(err)
	}
	svc := control.NewService(repo)
	scopes := []string{control.MCPTokenPurposeApp, control.MCPTokenPurposeAsset}
	token, err := svc.CreateMCPToken(ctx, subject, control.CreateMCPTokenInput{Name: "receipt fixture", Scopes: scopes})
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{service: svc, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	endpoint := mcpEndpoint{purposes: scopes, tools: s.unifiedPublishingTools, maxBody: maxPublicationBodyBytes,
		failure: hubMCPFailure, call: func(_ *http.Request, _ control.MCPIdentity, _ string, _ json.RawMessage) (any, error) {
			return nil, errors.New("storage unavailable")
		}}
	req := httptest.NewRequest("POST", "/api/control/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"asset_publish.get","arguments":{"resourceId":"fixture-asset"}}}`))
	req.Header.Set("Authorization", "Bearer "+token.Secret)
	out := httptest.NewRecorder()
	s.serveMCP(out, req, endpoint)
	var reply struct {
		Result struct {
			IsError           bool
			StructuredContent struct {
				Code, ResourceID string
				Retryable        bool
			}
		}
	}
	if err := json.Unmarshal(out.Body.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}
	content := reply.Result.StructuredContent
	if out.Code != 200 || !reply.Result.IsError || content.Code != "asset_publishing_unavailable" || !content.Retryable || content.ResourceID != "fixture-asset" {
		t.Fatalf("unexpected recovery receipt: %+v", reply.Result)
	}
}
