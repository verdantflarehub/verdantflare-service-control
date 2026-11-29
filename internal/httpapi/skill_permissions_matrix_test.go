package httpapi_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/verdantflarehub/verdantflare-service-control/internal/control"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"github.com/verdantflarehub/verdantflare-service-control/internal/httpapi"
	"github.com/verdantflarehub/verdantflare-service-control/internal/store"
)

// These are isolated HTTP fixtures, not production account or Login evidence.
func TestFrozenSkillOperatorCatalogReadOnly(t *testing.T) {
	h := newSkillHarness(t)
	token := issueSkillToken(t, h.server)
	digest := h.publishToGitHub("0.9.0-frozen", syntheticSkillInput(t, "0.9.0-frozen"))
	if result := skillCall(t, h.server, token, "skill_publish.register", map[string]any{"releaseId": "0.9.0-frozen", "expectedArchiveSha256": digest}); result.IsError {
		t.Fatal("fixture registration failed")
	}
	org, err := h.repository.Organization(context.Background(), "org_verdantflare")
	if err != nil {
		t.Fatal(err)
	}
	org.Status = "冻结"
	if _, err := h.repository.UpdateManagedOrganization(context.Background(), org.OrganizationID, org, nil, org.EntitlementVersion); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/ops/v2/skills", "/ops/v2/skills/B01", "/ops/v2/skills/B01/audit", "/market/skills"} {
		t.Run("read_"+path, func(t *testing.T) {
			expectStatus(t, request(t, h.server, http.MethodGet, "/api/control"+path, nil), http.StatusOK)
		})
	}
	for _, path := range []string{"/ops/v2/skill-releases", "/ops/v2/skill-releases/0.9.0-frozen", "/market/skill-release"} {
		t.Run("deny_"+path, func(t *testing.T) {
			expectStatus(t, request(t, h.server, http.MethodGet, "/api/control"+path, nil), http.StatusForbidden)
		})
	}
	expectStatus(t, request(t, h.server, http.MethodPost, "/api/control/settings/mcp-tokens", map[string]any{"name": "frozen fixture", "purpose": "skill_publish"}), http.StatusForbidden)
	expectStatus(t, request(t, h.server, http.MethodPost, "/api/control/ops/v2/skills", map[string]any{"entryId": "frozen-fixture", "name": "Frozen fixture", "summary": "Fixture", "description": "Fixture", "category": "Test"}), http.StatusForbidden)
	patch := patchSkill(t, h.server.URL, "B01", `"skill:B01:1"`, skillPatchPayload(), "logto_01vf9k2")
	expectStatus(t, patch, http.StatusForbidden)
	for _, action := range []string{"publish", "withdraw"} {
		payload := map[string]any{"expectedArchiveSha256": digest}
		if action == "withdraw" {
			payload["reason"] = "isolated fixture"
		}
		expectStatus(t, request(t, h.server, http.MethodPost, "/api/control/ops/v2/skill-releases/0.9.0-frozen/"+action, payload), http.StatusForbidden)
	}
	expectStatus(t, skillMCPPost(t, h.server, token, []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)), http.StatusForbidden)
	entry, err := h.repository.SkillEntry(context.Background(), "B01")
	if err != nil || entry.Revision != 1 {
		t.Fatal("frozen writes changed the catalog")
	}
}

func TestSkillModelPurposeAndRevocationBoundaries(t *testing.T) {
	h := newSkillHarness(t)
	create := func(purpose string) (id, secret string) {
		raw := expectStatus(t, request(t, h.server, http.MethodPost, "/api/control/settings/mcp-tokens", map[string]any{"name": "isolated purpose fixture", "purpose": purpose, "expiresInDays": 1}), http.StatusCreated)
		var value struct{ ID, Secret string }
		if json.Unmarshal(raw, &value) != nil || value.ID == "" || value.Secret == "" {
			t.Fatal("fixture token response missing identity")
		}
		return value.ID, value.Secret
	}
	_, model := create("model_publish")
	id, skill := create("skill_publish")
	list := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	for _, response := range []*http.Response{skillMCPPost(t, h.server, model, list), hubMCPPost(t, h.server, skill, list)} {
		raw := expectStatus(t, response, http.StatusForbidden)
		var failure struct{ Code string }
		if json.Unmarshal(raw, &failure) != nil || failure.Code != "mcp_token_wrong_entry" {
			t.Fatal("wrong-purpose token was not rejected at the MCP entry")
		}
	}
	expectStatus(t, skillMCPPost(t, h.server, skill, list), http.StatusOK)
	expectStatus(t, request(t, h.server, http.MethodDelete, "/api/control/settings/mcp-tokens/"+id, nil), http.StatusNoContent)
	expectStatus(t, skillMCPPost(t, h.server, skill, list), http.StatusUnauthorized)
}

type skillRoleView struct {
	*store.Memory
	removeRole atomic.Bool
}

func (r *skillRoleView) ActiveOrganization(ctx context.Context, subject string) (domain.Organization, []string, string, error) {
	org, roles, user, err := r.Memory.ActiveOrganization(ctx, subject)
	if r.removeRole.Load() {
		filtered := make([]string, 0, len(roles))
		for _, role := range roles {
			if role != "skill_ops_admin" {
				filtered = append(filtered, role)
			}
		}
		roles = filtered
	}
	return org, roles, user, err
}

func TestFrozenSkillCatalogRechecksRoleAndMembership(t *testing.T) {
	h := newSkillHarness(t)
	ctx := context.Background()
	if _, err := h.repository.BindLoginUser(ctx, "org_verdantflare", "fixture-backup-admin", "backup@example.invalid", "组织管理员"); err != nil {
		t.Fatal(err)
	}
	org, err := h.repository.Organization(ctx, "org_verdantflare")
	if err != nil {
		t.Fatal(err)
	}
	org.Status = "冻结"
	if _, err := h.repository.UpdateManagedOrganization(ctx, org.OrganizationID, org, nil, org.EntitlementVersion); err != nil {
		t.Fatal(err)
	}
	view := &skillRoleView{Memory: h.repository}
	server := httptest.NewServer(httpapi.New(testConfig(), control.NewService(view), slog.New(slog.NewTextHandler(io.Discard, nil))))
	t.Cleanup(server.Close)
	paths := []string{"/ops/v2/skills", "/ops/v2/skills/B01", "/ops/v2/skills/B01/audit"}
	for _, path := range paths {
		expectStatus(t, request(t, server, http.MethodGet, "/api/control"+path, nil), http.StatusOK)
	}
	view.removeRole.Store(true) // A changed authoritative role view, not a hard-coded denial.
	for _, path := range paths {
		expectStatus(t, request(t, server, http.MethodGet, "/api/control"+path, nil), http.StatusForbidden)
	}
	view.removeRole.Store(false)
	if _, err := h.repository.UpdateMember(ctx, "org_verdantflare", "logto_01vf9k2", "组织管理员", "停用", "fixture-backup-admin"); err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		expectStatus(t, request(t, server, http.MethodGet, "/api/control"+path, nil), http.StatusForbidden)
	}
}
