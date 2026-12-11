package store

import (
	"encoding/json"
	"testing"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

func TestScopedTokenHiddenFromLegacySnapshot(t *testing.T) {
	repo := NewMemoryBootstrap()
	repo.mcpTokens = map[string]domain.MCPToken{
		"legacy": normalizeMCPToken(domain.MCPToken{ID: "legacy", Purpose: "app_publish"}),
		"multi":  {ID: "multi", OrganizationID: "org", Scopes: []string{"model_publish", "asset_publish"}, Revision: 1},
		"edited": {ID: "edited", Purpose: "skill_publish", Scopes: []string{"skill_publish"}, Revision: 2},
	}
	scoped := make(map[string]persistedMCPToken)
	raw, err := encodeSnapshot(repo, scoped)
	if err != nil {
		t.Fatal(err)
	}
	var legacy persistedState
	if err := json.Unmarshal(raw, &legacy); err != nil {
		t.Fatal(err)
	}
	if len(legacy.MCPTokens) != 1 || legacy.MCPTokens["legacy"].Purpose != "app_publish" {
		t.Fatal("legacy replica must see only the untouched single-purpose token")
	}
	if len(scoped) != 2 || scoped["multi"].OrganizationID != "org" || scoped["edited"].Revision != 2 {
		t.Fatal("current replica must retain both scoped tokens")
	}
}
