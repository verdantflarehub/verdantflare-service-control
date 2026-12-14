package httpapi

import (
	"encoding/json"
	"github.com/verdantflarehub/verdantflare-service-control/internal/control"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestUnifiedMCPAssetScope(t *testing.T) {
	server := &Server{}
	endpoint := mcpEndpoint{tools: server.unifiedPublishingTools, call: server.callUnifiedPublishingTool}
	tools := endpoint.visibleTools([]string{control.MCPTokenPurposeAsset})
	if len(tools) != 17 {
		t.Fatalf("asset tools: %d", len(tools))
	}
	for _, tool := range tools {
		if !strings.HasPrefix(tool.Name, "asset_publish.") && !strings.HasPrefix(tool.Name, "style_publish.") {
			t.Fatal(tool.Name)
		}
	}
	req := httptest.NewRequest(http.MethodPost, "/api/control/mcp", nil)
	identity := control.MCPIdentity{Purpose: control.MCPTokenPurposeAsset, Scopes: []string{control.MCPTokenPurposeAsset}}
	_, err := endpoint.callAuthorized(req, &identity, "asset_publish.get", json.RawMessage(`{"invalid":true}`))
	if err == nil {
		t.Fatal("asset schema validation missing")
	}
	_, err = endpoint.callAuthorized(req, &identity, "skill_publish.publish", json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("ungranted skill tool accepted")
	}
}

func TestAssetToolSchemasAndStrictArguments(t *testing.T) {
	tools := assetPublishingTools("")
	if len(tools) != 10 {
		t.Fatalf("tools=%d", len(tools))
	}
	seen := map[string]bool{}
	for _, v := range tools {
		if seen[v.Name] {
			t.Fatal("duplicate tool")
		}
		seen[v.Name] = true
		if v.InputSchema["additionalProperties"] != false {
			t.Fatal("non-strict tool")
		}
	}
	for _, v := range []struct{ op, raw string }{{"list", `{"organizationId":"x"}`}, {"publish", `{"resourceId":"r","expectedRevision":1,"requestId":"q","imageBase64":"x"}`}, {"get", `{"resourceId":"r","requestId":"x"}`}, {"draft.create", `null`}} {
		if _, e := decodeAssetArguments(v.op, json.RawMessage(v.raw)); e == nil {
			t.Fatalf("accepted %s", v.raw)
		}
	}
}
func TestAssetMediaCacheRequiresRevalidation(t *testing.T) {
	for _, video := range []bool{false, true} {
		for _, conditional := range []bool{false, true} {
			r := httptest.NewRequest(http.MethodGet, "https://hub.example/api/control/resources/res/image?v=abcdef01", nil)
			if conditional {
				r.Header.Set("If-None-Match", `"abcdef0123456789"`)
			}
			w := httptest.NewRecorder()
			media := domain.CreativeResourceImage{Mime: "image/png", Data: []byte("existing bytes"), SHA256: "abcdef0123456789"}
			if video {
				writeCreativeVideoResponse(w, r, "res", media)
			} else {
				writeCreativeImageResponse(w, r, media)
			}
			if got := w.Header().Get("Cache-Control"); got != "private, no-cache" {
				t.Fatalf("cache=%s", got)
			}
			if conditional && w.Code != 304 {
				t.Fatal("conditional response changed")
			}
			if strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
				t.Fatal("stale immutable policy")
			}
		}
	}
}
