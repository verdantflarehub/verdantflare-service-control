package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/verdantflarehub/verdantflare-service-control/internal/control"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"github.com/verdantflarehub/verdantflare-service-control/internal/gateway"
	"github.com/verdantflarehub/verdantflare-service-control/internal/httpapi"
	"github.com/verdantflarehub/verdantflare-service-control/internal/skillsource"
	"github.com/verdantflarehub/verdantflare-service-control/internal/skillsource/skillsourcetest"
	"github.com/verdantflarehub/verdantflare-service-control/internal/store"
)

type specialistGateway struct {
	state            gateway.ModelOpsSnapshot
	failAfterBilling bool
	billingWrites    int
	billingRequest   string
}

func (g *specialistGateway) Snapshot(_ context.Context, id string) (gateway.ModelOpsSnapshot, error) {
	r := g.state
	r.ModelID = id
	return r, nil
}
func (g *specialistGateway) BillingPreview(_ context.Context, in gateway.ModelOpsBillingInput) (gateway.ModelOpsBillingPreview, error) {
	return gateway.ModelOpsBillingPreview{ModelID: in.ModelID, CurrentRevision: g.state.Revision, Validated: true}, nil
}
func (g *specialistGateway) BillingApply(_ context.Context, in gateway.ModelOpsBillingInput) (gateway.ModelOpsWriteResult, error) {
	if g.billingRequest == in.RequestID {
		return gateway.ModelOpsWriteResult{Revision: g.state.Revision, Replayed: true}, nil
	}
	g.billingWrites++
	g.billingRequest = in.RequestID
	g.state.Revision = strings.Repeat("b", 64)
	g.state.Pricing = gateway.ModelOpsPricing{BillingMode: "ratio", ModelPrice: in.PriceUSD}
	if g.failAfterBilling {
		return gateway.ModelOpsWriteResult{}, gateway.CenterHTTPError{Status: 503}
	}
	return gateway.ModelOpsWriteResult{Revision: g.state.Revision}, nil
}
func (g *specialistGateway) UpdateChannel(_ context.Context, in gateway.ModelOpsChannelUpdateInput) (gateway.ModelOpsWriteResult, error) {
	g.state.Revision = strings.Repeat("c", 64)
	g.state.Channels = []gateway.ModelOpsChannel{{ID: in.ChannelID, Name: in.Name, UpstreamModel: in.UpstreamModelID, Weight: in.Weight, Priority: in.Priority}}
	return gateway.ModelOpsWriteResult{Revision: g.state.Revision}, nil
}
func (g *specialistGateway) CreateChannel(_ context.Context, in gateway.ModelOpsChannelCreateInput) (gateway.ModelOpsChannelCreateResult, error) {
	g.state.Revision = strings.Repeat("d", 64)
	g.state.Channels = []gateway.ModelOpsChannel{{ID: 8, Name: in.Name, UpstreamModel: in.UpstreamModelID, CredentialConfigured: true, Type: 43, Groups: []string{"center-internal"}, Status: 1}}
	return gateway.ModelOpsChannelCreateResult{ChannelID: 8, Revision: g.state.Revision}, nil
}
func (g *specialistGateway) RotateCredential(_ context.Context, in gateway.ModelOpsCredentialRotateInput) (gateway.ModelOpsWriteResult, error) {
	g.state.Revision = strings.Repeat("e", 64)
	return gateway.ModelOpsWriteResult{Revision: g.state.Revision}, nil
}
func (g *specialistGateway) AttachAlias(_ context.Context, _ gateway.ModelOpsAliasInput) (gateway.ModelOpsWriteResult, error) {
	panic("unexpected alias")
}

func TestCatalogSpecialistActionsPostgres(t *testing.T) {
	dsn := os.Getenv("CONTROL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("disposable database required")
	}
	parsed, err := url.Parse(dsn)
	if err != nil || !strings.HasSuffix(parsed.Path, "_test") {
		t.Fatal("requires isolated database")
	}
	repo, err := store.OpenPostgres(dsn, 7, 4, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	ctx := context.Background()
	cfg := testConfig()
	cfg.Environment = "test"
	cfg.CatalogUpdateEnforce = true
	cfg.DevLoginSubject = "00000000-0000-4000-8000-000000000001"
	subject := cfg.DevLoginSubject
	const org = "org_verdantflare"
	if _, _, err := repo.GrantSkillOperator(ctx, subject, org); err != nil {
		t.Fatal(err)
	}
	svc := control.NewService(repo)
	gh := skillsourcetest.New(t, "")
	source, err := skillsource.New(gh.API.URL, skillsourcetest.Repository, "")
	if err != nil {
		t.Fatal(err)
	}
	svc.SetSkillSource(source)
	fake := &specialistGateway{state: gateway.ModelOpsSnapshot{Revision: strings.Repeat("a", 64)}, failAfterBilling: true}
	svc.SetModelOpsGateway(fake)

	const appID = "specialist-action-app"
	artifact := makeTestOCIArtifact(t, appID, "0.1.0", "0.1.0")
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/manifests/"):
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			w.Header().Set("Docker-Content-Digest", artifact.ManifestDigest)
			_, _ = w.Write(artifact.ManifestBytes)
		case strings.HasSuffix(r.URL.Path, artifact.PackageDigest):
			_, _ = w.Write(artifact.PackageBytes)
		default:
			w.WriteHeader(404)
		}
	}))
	defer registry.Close()
	cfg.ChartRegistryHost = "registry.verdantflare.ai"
	cfg.ChartRegistryInternalURL = registry.URL
	svc.SetChartRegistry(cfg.ChartRegistryHost, registry.URL, registry.Client())
	_, err = repo.CreateManagedApp(ctx, domain.App{
		ID: appID, Name: "Test App", GroupID: "image", Category: "Image", Summary: "Test summary", Description: "Test description", Developer: "VerdantFlare",
		Showcase: domain.AppShowcase{Screenshots: []string{"https://example.test/screen"}, Highlights: []string{"Example"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(httpapi.New(cfg, svc, slog.New(slog.NewTextHandler(io.Discard, nil))))
	defer server.Close()
	tokens := map[string]string{}
	for _, kind := range []string{"skill", "app", "model"} {
		token, err := svc.CreateMCPToken(ctx, subject, control.CreateMCPTokenInput{Name: "specialist test", Purpose: kind + "_publish"})
		if err != nil {
			t.Fatal(err)
		}
		tokens[kind] = token.Secret
	}
	mcp := func(t *testing.T, kind, tool string, input any) (json.RawMessage, string) {
		t.Helper()
		path := "/api/control/mcp"
		if kind == "skill" {
			path = "/api/control/skill-publishing/mcp"
		}
		body := expectStatus(t, requestWithHeaders(t, server, "POST", path, map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": input},
		}, map[string]string{"Authorization": "Bearer " + tokens[kind]}), 200)
		var reply struct {
			Result struct {
				Error bool            `json:"isError"`
				Data  json.RawMessage `json:"structuredContent"`
			}
		}
		if err := json.Unmarshal(body, &reply); err != nil || len(reply.Result.Data) == 0 {
			t.Fatalf("%s: %s", tool, body)
		}
		if reply.Result.Error {
			var failure struct{ Code string }
			_ = json.Unmarshal(reply.Result.Data, &failure)
			return reply.Result.Data, failure.Code
		}
		return reply.Result.Data, ""
	}
	const base = "/api/control/ops/"
	start := func(t *testing.T, kind, operation, id, key string, candidate any, status int) domain.CatalogUpdate {
		t.Helper()
		body := expectStatus(t, request(t, server, "POST", base+"update-specialists/"+kind, map[string]any{
			"operation": operation, "objectId": id, "requestId": key, "candidate": candidate,
		}), status)
		var task domain.CatalogUpdate
		if err := json.Unmarshal(body, &task); err != nil || task.ID == "" || (status == 200 && task.Stage != domain.CatalogUpdateVerified) {
			t.Fatalf("%s: %s", operation, body)
		}
		return task
	}
	t.Run("Hub discovers enforcement", func(t *testing.T) {
		expectStatus(t, request(t, server, "GET", "/readyz/catalog-update-enforced", nil), 200)
		body := expectStatus(t, request(t, server, "GET", base+"update-specialists", nil), 200)
		if !bytes.Contains(body, []byte(`"enforced":true`)) {
			t.Fatalf("status: %s", body)
		}
	})
	t.Run("reject MCP direct writes individually", func(t *testing.T) {
		for kind, tools := range map[string][]string{
			"app":   {"update", "disable", "enable", "grant_organizations", "revoke_organizations", "publish"},
			"skill": {"publish", "withdraw"},
			"model": {"draft.save", "unpublish", "publish", "publish.resume", "billing.apply", "channel.attach_alias", "channel.disable", "channel.update", "gateway_model.configure", "group.apply", "legacy.prepare", "legacy.abort", "legacy.rollback", "probe", "credentials.prepare", "credentials.rotate"},
		} {
			for _, tool := range tools {
				t.Run(kind+"."+tool, func(t *testing.T) {
					var args any = map[string]any{}
					switch {
					case kind == "skill":
						args = map[string]any{"releaseId": "0.7.0", "expectedArchiveSha256": strings.Repeat("a", 64), "reason": "test"}
					case kind == "app":
						args = map[string]any{"appId": appID, "reason": "test", "expectedRevision": 1, "organizationIds": []string{org}}
					case tool == "draft.save":
						args = map[string]any{"expectedRevision": 1}
					}
					out, code := mcp(t, kind, kind+"_publish."+tool, args)
					if code != "update_specialist_required" {
						t.Fatalf("%s not blocked: %s", tool, out)
					}
				})
			}
		}
	})
	t.Run("reject REST direct writes individually", func(t *testing.T) {
		for _, test := range []struct {
			method, path string
			payload      any
		}{
			{"PATCH", "apps/" + appID, map[string]any{}},
			{"PATCH", "v2/apps/" + appID, map[string]any{}},
			{"POST", "apps/" + appID + "/versions", map[string]any{}},
			{"POST", "v2/apps/" + appID + "/versions", map[string]any{}},
			{"PUT", "v2/apps/" + appID + "/release", map[string]any{"version": "0.1.0"}},
			{"POST", "apps/" + appID + "/versions/0.1.0/station-grants", map[string]any{}},
			{"DELETE", "apps/" + appID + "/versions/0.1.0/station-grants/device", nil},
			{"PATCH", "organizations/" + org, map[string]any{"status": "正常", "appIds": []string{appID}, "expectedEntitlementVersion": 1}},
			{"PATCH", "models/model-test", map[string]any{}},
			{"PATCH", "v2/skills/test", map[string]any{}},
			{"POST", "v2/skill-releases/0.7.0/publish", map[string]any{}},
			{"POST", "v2/skill-releases/0.7.0/withdraw", map[string]any{}},
		} {
			t.Run(test.method+" "+test.path, func(t *testing.T) {
				body := expectStatus(t, request(t, server, test.method, base+test.path, test.payload), 409)
				if !bytes.Contains(body, []byte("update_specialist_required")) {
					t.Fatalf("wrong REST failure: %s", body)
				}
			})
		}
		t.Run("PUT legacy credential upload", func(t *testing.T) {
			res := requestWithHeaders(t, server, "PUT", "/api/control/mcp/credentials/vfcred_"+strings.Repeat("z", 43), map[string]string{"credential": "mock-value-not-a-secret"}, map[string]string{"Authorization": "Bearer " + tokens["model"], "X-Forwarded-Proto": "https", "Content-Type": "application/octet-stream"})
			body := expectStatus(t, res, 409)
			if !bytes.Contains(body, []byte("update_specialist_required")) {
				t.Fatalf("wrong credential failure: %s", body)
			}
		})
	})
	t.Run("skill publication and withdrawal", func(t *testing.T) {
		h := skillHarness{github: gh}
		digest := h.publishToGitHub("0.8.0", syntheticSkillInput(t, "0.8.0"))
		if out, code := mcp(t, "skill", "skill_publish.register", map[string]any{"releaseId": "0.8.0", "expectedArchiveSha256": digest}); code != "" {
			t.Fatalf("register: %s", out)
		}
		candidate := map[string]any{"archiveSha256": digest, "currentReleaseId": ""}
		start(t, "skill", "skill.publish", "0.8.0", "specialist_skill_publish", candidate, 200)
		body := expectStatus(t, request(t, server, "GET", "/api/control/market/skill-releases/0.8.0/files/Install.md", nil), 200)
		if string(body) != "# 安装\n" {
			t.Fatalf("guide: %q", body)
		}
		candidate["currentReleaseId"] = "0.8.0"
		candidate["reason"] = "隔离验证"
		start(t, "skill", "skill.withdraw", "0.8.0", "specialist_skill_withdraw", candidate, 200)
		expectStatus(t, request(t, server, "GET", "/api/control/market/skill-releases/0.8.0/files/Install.md", nil), 410)
	})
	t.Run("app immutable version and organization entitlement", func(t *testing.T) {
		version := map[string]any{"version": "0.1.0", "sourceRevision": strings.Repeat("a", 40), "chart": map[string]any{
			"ociRef": "oci://registry.verdantflare.ai/charts/" + appID, "version": "0.1.0", "manifestDigest": artifact.ManifestDigest, "packageDigest": artifact.PackageDigest,
		}}
		start(t, "app", "app.register", appID, "specialist_app_register", map[string]any{"expectedRevision": 1, "version": version}, 200)
		start(t, "app", "app.release", appID, "specialist_app_release", map[string]any{
			"expectedRevision": 1, "version": "0.1.0", "manifestDigest": artifact.ManifestDigest, "packageDigest": artifact.PackageDigest,
		}, 200)
		customer, err := repo.ManagedOrganization(ctx, org)
		if err != nil {
			t.Fatal(err)
		}
		view, code := mcp(t, "app", "update_specialist.entitlement", map[string]any{"objectId": appID, "organizationId": org})
		var revision control.CatalogEntitlementBaseline
		if code != "" || json.Unmarshal(view, &revision) != nil || revision.EntitlementVersion != customer.Organization.EntitlementVersion || revision.AppRevision != 2 {
			t.Fatalf("entitlement baseline: %s", view)
		}
		candidate := map[string]any{"expectedRevision": 2, "expectedEntitlementVersion": customer.Organization.EntitlementVersion, "organizationId": org, "grant": true}
		start(t, "app", "app.entitlement", appID, "specialist_app_grant", candidate, 200)
		candidate["grant"] = false
		candidate["expectedEntitlementVersion"] = customer.Organization.EntitlementVersion + 1
		start(t, "app", "app.entitlement", appID, "specialist_app_revoke", candidate, 200)
	})
	t.Run("model billing retry and routing readback", func(t *testing.T) {
		const id = "model-route-test"
		const requestID = "specialist_model_billing"
		input := map[string]any{"expectedGatewayRevision": strings.Repeat("a", 64), "mode": "per_call", "priceUsd": 0.00001}
		pending := start(t, "model", "model.billing", id, requestID, input, 503)
		if pending.Stage != domain.CatalogUpdateReady {
			t.Fatalf("stage: %s", pending.Stage)
		}
		lookupPath := base + "update-specialists/model/by-request/" + requestID
		state := expectStatus(t, request(t, server, "GET", lookupPath, nil), 200)
		if !bytes.Contains(state, []byte(pending.ID)) || bytes.Contains(state, []byte(`"candidate"`)) {
			t.Fatalf("scoped readback should expose only the original task and stage: %s", state)
		}
		expectStatus(t, request(t, server, "GET", base+"update-specialists/skill/by-request/"+requestID, nil), 404)
		for name, actor := range map[string]domain.CatalogUpdateActor{
			"other subject":      {OrganizationID: org, Subject: "unrelated-subject", Environment: "test"},
			"other organization": {OrganizationID: "unrelated-organization", Subject: subject, Environment: "test"},
			"other environment":  {OrganizationID: org, Subject: subject, Environment: "development"},
		} {
			t.Run(name, func(t *testing.T) {
				_, err := repo.GetCatalogUpdateByRequest(ctx, actor, "model", requestID)
				if failure, ok := err.(*domain.Error); !ok || failure.Code != "update_task_not_found" {
					t.Fatalf("request record scope: want task not found, got %v", err)
				}
			})
		}
		body := expectStatus(t, request(t, server, "POST", base+"update-specialists/model/"+pending.ID, map[string]any{}), 200)
		if fake.billingWrites != 1 || !bytes.Contains(body, []byte(`"actualChargeVerified":false`)) {
			t.Fatalf("billing replay/readback: %s (%d writes)", body, fake.billingWrites)
		}
		verified := expectStatus(t, request(t, server, "GET", lookupPath, nil), 200)
		if !bytes.Contains(verified, []byte(pending.ID)) || !bytes.Contains(verified, []byte(`"stage":"verified"`)) || fake.billingWrites != 1 {
			t.Fatalf("lookup after response loss should never reapply billing: %s (%d writes)", verified, fake.billingWrites)
		}
		payload := map[string]any{"operation": "model.channel", "objectId": id, "requestId": "specialist_model_route", "candidate": map[string]any{
			"expectedGatewayRevision": fake.state.Revision, "channelId": 7, "name": "Internal test", "upstreamModelId": "upstream", "weight": 50, "priority": 1,
		}}
		out, code := mcp(t, "model", "update_specialist.run", payload)
		if code != "" || !bytes.Contains(out, []byte(`"stage":"verified"`)) {
			t.Fatalf("model route: %s", out)
		}
	})
	t.Run("credential channel creation and rotation are task-bound", func(t *testing.T) {
		const id = "model-route-test"
		for _, action := range []string{"create", "rotate"} {
			candidate := map[string]any{"modelId": id, "requestId": "specialist_credential_" + action, "expectedGatewayRevision": fake.state.Revision}
			if action == "create" {
				candidate["upstreamModelId"], candidate["channelName"] = "upstream-test", "Internal test"
			} else {
				candidate["channelId"] = 8
			}
			out, code := mcp(t, "model", "update_specialist.credentials.prepare", map[string]any{"action": action, "candidate": candidate})
			var prepared control.ModelCredentialPreparation
			if code != "" || json.Unmarshal(out, &prepared) != nil || prepared.TaskID == "" || prepared.Handle == "" {
				t.Fatalf("prepare: %s", out)
			}
			headers := map[string]string{"Authorization": "Bearer " + tokens["model"], "Content-Type": "application/octet-stream", "X-Forwarded-Proto": "https"}
			body := map[string]string{"value": "fixture-byte-sequence"}
			expectStatus(t, requestWithHeaders(t, server, "PUT", "/api/control/mcp/credentials/"+prepared.Handle, body, headers), 409)
			result := expectStatus(t, requestWithHeaders(t, server, "PUT", prepared.UploadPath, body, headers), 200)
			if !bytes.Contains(result, []byte(`"stage":"verified"`)) || bytes.Contains(result, []byte(prepared.Handle)) || bytes.Contains(result, []byte("fixture-byte-sequence")) {
				t.Fatalf("credential verification: %s", result)
			}
		}
	})

}
