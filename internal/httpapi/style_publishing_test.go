package httpapi

import (
	"github.com/verdantflarehub/verdantflare-service-control/internal/control"
	"net/http/httptest"
	"testing"
)

func TestStyleToolPermissions(t *testing.T) {
	s := &Server{service: &control.Service{}}
	ep := mcpEndpoint{tools: s.unifiedPublishingTools, call: s.callUnifiedPublishingTool}
	r := httptest.NewRequest("POST", "/mcp", nil)
	denied := control.MCPIdentity{Scopes: []string{control.MCPTokenPurposeApp}}
	tools := styleTools()
	if len(tools) != 7 {
		t.Fatal(len(tools))
	}
	for _, tool := range tools {
		if _, err := ep.callAuthorized(r, &denied, tool.Name, []byte("{}")); err == nil {
			t.Fatal(tool.Name)
		}
		if _, err := s.callStyle(r, "tester", tool.Name, []byte(`{"organizationId":"bad"}`)); err == nil {
			t.Fatal(tool.Name)
		}
	}
}
