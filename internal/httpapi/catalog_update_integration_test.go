package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/verdantflarehub/verdantflare-service-control/internal/config"
	"github.com/verdantflarehub/verdantflare-service-control/internal/control"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"github.com/verdantflarehub/verdantflare-service-control/internal/store"
)

func TestCatalogSpecialistPostgresMCP(t *testing.T) {
	databaseURL := os.Getenv("CONTROL_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("disposable PostgreSQL database not configured")
	}
	parsed, err := url.Parse(databaseURL)
	if err != nil || !strings.HasSuffix(parsed.Path, "_test") {
		t.Fatal("requires disposable *_test database")
	}
	ctx := context.Background()
	repo, err := store.OpenPostgres(databaseURL, 5, 2, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	const subject = "00000000-0000-4000-8000-000000000001"
	const organization = "org_verdantflare"
	const id = "catalog-specialist-test"
	if _, _, err := repo.GrantSkillOperator(ctx, subject, organization); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CreateManagedApp(ctx, domain.App{ID: id, Name: "Test App", Summary: "Original"}); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CreateManagedModel(ctx, domain.PublicModel{ID: id, Name: "Test Model", Summary: "Original"}); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CreateSkillEntry(ctx, domain.SkillCatalogEntry{EntryID: id, Kind: "skill", Name: "Test Skill", Summary: "Original", Description: "Test", Category: "Test", Visibility: "draft"}, subject, organization); err != nil {
		t.Fatal(err)
	}
	service := control.NewService(repo, nil)
	cfg := config.Config{Environment: "test", DevLoginSubject: subject, CatalogUpdatePreview: true}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := New(cfg, service, logger)
	otherConfig := cfg
	otherConfig.Environment = "development"
	otherEnvironment := New(otherConfig, control.NewService(repo, nil), logger)
	tokens := make(map[string]string)
	for _, purpose := range []string{control.MCPTokenPurposeApp, control.MCPTokenPurposeModel, control.MCPTokenPurposeSkill} {
		token, err := service.CreateMCPToken(ctx, subject, control.CreateMCPTokenInput{Name: "integration", Purpose: purpose})
		if err != nil {
			t.Fatal(err)
		}
		tokens[purpose] = token.Secret
	}
	call := func(t *testing.T, s *Server, purpose, tool string, arguments map[string]any, wantError string) map[string]any {
		t.Helper()
		path := "/api/control/mcp"
		if !strings.Contains(tool, ".") {
			tool = "update_specialist." + tool
		}
		data, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": tool, "arguments": arguments}})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", path, bytes.NewReader(data))
		req.Header.Set("Authorization", "Bearer "+tokens[purpose])
		out := httptest.NewRecorder()
		s.ServeHTTP(out, req)
		var reply struct {
			Result struct {
				IsError bool           `json:"isError"`
				Content map[string]any `json:"structuredContent"`
			} `json:"result"`
		}
		if out.Code != 200 || json.Unmarshal(out.Body.Bytes(), &reply) != nil || reply.Result.Content == nil ||
			reply.Result.IsError != (wantError != "") || (wantError != "" && reply.Result.Content["code"] != wantError) {
			t.Fatalf("%s wanted error %q, HTTP %d, body %s", tool, wantError, out.Code, out.Body.String())
		}
		return reply.Result.Content
	}
	for _, tc := range []struct{ purpose, kind, patch string }{
		{control.MCPTokenPurposeApp, "app", "/api/control/ops/v2/apps/"},
		{control.MCPTokenPurposeModel, "model", "/api/control/ops/models/"},
		{control.MCPTokenPurposeSkill, "skill", "/api/control/ops/v2/skills/"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			read := func() map[string]any { return call(t, srv, tc.purpose, "read", map[string]any{"objectId": id}, "") }
			baseline := read()
			if baseline["kind"] != tc.kind || baseline["summary"] != "Original" || baseline["environment"] != "test" {
				t.Fatalf("wrong baseline: %v", baseline)
			}
			patchBody := `{"summary":"Bypass"}`
			if tc.kind == "skill" {
				patchBody = `{"summary":"Bypass","name":"Existing","description":"Existing","category":"Existing","visibility":"draft"}`
			}
			req := httptest.NewRequest("PATCH", tc.patch+id, strings.NewReader(patchBody))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("If-Match", `"1"`)
			out := httptest.NewRecorder()
			srv.ServeHTTP(out, req)
			if out.Code != 409 || !strings.Contains(out.Body.String(), "update_specialist_required") {
				t.Fatalf("direct write was not rejected at the specialist guard: %d %s", out.Code, out.Body.String())
			}
			switch tc.kind {
			case "app":
				call(t, srv, tc.purpose, "app_publish.update",
					map[string]any{"appId": id, "summary": "Bypass", "expectedRevision": baseline["revision"]}, "update_specialist_required")
			case "model":
				call(t, srv, tc.purpose, "model_publish.draft.save", map[string]any{
					"model": map[string]any{"id": id, "summary": "Bypass"}, "expectedRevision": baseline["revision"],
				}, "update_specialist_required")
			}
			args := map[string]any{"requestId": "specialist_test_" + tc.kind, "objectId": id, "expectedRevision": baseline["revision"], "summary": "Updated"}
			task := call(t, srv, tc.purpose, "start", args, "")
			idArgs := map[string]any{"taskId": task["taskId"]}
			advance := func(stage, wantError string) map[string]any {
				return call(t, srv, tc.purpose, "advance", map[string]any{"taskId": task["taskId"], "expectedStage": stage}, wantError)
			}
			if tc.kind == "app" {
				call(t, srv, control.MCPTokenPurposeModel, "get", idArgs, "update_task_not_found")
				call(t, otherEnvironment, tc.purpose, "get", idArgs, "update_task_not_found")
				call(t, otherEnvironment, tc.purpose, "advance", map[string]any{
					"taskId": task["taskId"], "expectedStage": "baseline",
				}, "update_task_not_found")
			}
			call(t, srv, tc.purpose, "advance", map[string]any{
				"taskId": task["taskId"], "expectedStage": "baseline", "candidateSha256": "forged",
			}, "update_input_invalid")
			advance("ready", "update_stage_changed")
			advance("baseline", "")
			ready := advance("candidate", "")
			contenderArgs := map[string]any{"requestId": "specialist_race_" + tc.kind, "objectId": id, "expectedRevision": baseline["revision"], "summary": "Concurrent"}
			contender := call(t, srv, tc.purpose, "start", contenderArgs, "")
			contenderStage := map[string]any{"taskId": contender["taskId"], "expectedStage": "baseline"}
			call(t, srv, tc.purpose, "advance", contenderStage, "")
			contenderStage["expectedStage"] = "candidate"
			call(t, srv, tc.purpose, "advance", contenderStage, "")
			if ready["candidateSha256"] == nil || read()["summary"] != "Original" {
				t.Fatalf("invalid ready state: %v", ready)
			}
			// Reopen Control before applying to ensure the stage and receipt use PostgreSQL.
			reopened := New(cfg, control.NewService(repo, nil), logger)
			applied := call(t, reopened, tc.purpose, "advance", map[string]any{"taskId": task["taskId"], "expectedStage": "ready"}, "")
			contenderStage["expectedStage"] = "ready"
			call(t, srv, tc.purpose, "advance", contenderStage, "update_revision_changed")
			retried := advance("ready", "")
			verified := advance("applied", "")
			actual := read()
			if applied["stage"] != "applied" || retried["appliedRevision"] != applied["appliedRevision"] ||
				verified["stage"] != "verified" || actual["summary"] != "Updated" ||
				actual["revision"] != baseline["revision"].(float64)+1 || actual["revision"] != applied["appliedRevision"] {
				t.Fatalf("invalid result: applied %v, retried %v, verified %v, actual %v", applied, retried, verified, actual)
			}
			if steps, ok := verified["steps"].([]any); !ok || len(steps) != 5 {
				t.Fatalf("invalid workflow receipt: %v", verified)
			}
			if duplicate := call(t, srv, tc.purpose, "start", args, ""); duplicate["taskId"] != task["taskId"] || duplicate["stage"] != "verified" {
				t.Fatalf("request ID did not recover completed task: %v", duplicate)
			}
			args["summary"] = "Another value"
			call(t, srv, tc.purpose, "start", args, "update_request_conflict")
			args["requestId"] = "specialist_stale_" + tc.kind
			call(t, srv, tc.purpose, "start", args, "update_revision_changed")
		})
	}
	t.Run("partial token revocation", func(t *testing.T) {
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			t.Fatal(err)
		}
		vaultKey := base64.StdEncoding.EncodeToString(key)
		if err := service.SetMCPTokenEncryptionKey(vaultKey); err != nil {
			t.Fatal(err)
		}
		scopes := []string{control.MCPTokenPurposeApp, control.MCPTokenPurposeModel}
		token, err := service.CreateMCPToken(ctx, subject, control.CreateMCPTokenInput{Name: "combined publishing", Scopes: scopes})
		if err != nil {
			t.Fatal(err)
		}
		tokens["combined"] = token.Secret
		tasks := make(map[string]map[string]any)
		for _, scope := range scopes {
			base := call(t, srv, "combined", "read", map[string]any{"scope": scope, "objectId": id}, "")
			task := call(t, srv, "combined", "start", map[string]any{
				"scope": scope, "requestId": "combined_" + scope, "objectId": id,
				"expectedRevision": base["revision"], "summary": "Scoped update",
			}, "")
			tasks[scope] = map[string]any{"taskId": task["taskId"]}
			call(t, srv, "combined", "get", tasks[scope], "")
		}
		update, err := json.Marshal(domain.MCPTokenUpdate{Name: token.Name, ExpectedRevision: token.Revision,
			ExpiresAt: time.Now().Add(time.Hour), Scopes: []string{control.MCPTokenPurposeApp}})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("PATCH", "/api/control/settings/mcp-tokens/"+token.ID, bytes.NewReader(update))
		req.Header.Set("Content-Type", "application/json")
		out := httptest.NewRecorder()
		srv.ServeHTTP(out, req)
		if out.Code != 200 {
			t.Fatalf("edit token: HTTP %d", out.Code)
		}
		repo2, err := store.OpenPostgres(databaseURL, 2, 1, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		defer repo2.Close()
		secondService := control.NewService(repo2, nil)
		if err := secondService.SetMCPTokenEncryptionKey(vaultKey); err != nil {
			t.Fatal(err)
		}
		reopened := New(cfg, secondService, logger)
		path := "/api/control/settings/mcp-tokens/" + token.ID
		reveal := func(expected int) {
			t.Helper()
			result := httptest.NewRecorder()
			reopened.ServeHTTP(result, httptest.NewRequest("POST", path+"/reveal", nil))
			var body struct{ Secret string }
			if result.Code != expected || result.Header().Get("Cache-Control") != "no-store" ||
				json.Unmarshal(result.Body.Bytes(), &body) != nil {
				t.Fatalf("unexpected reveal response: HTTP %d", result.Code)
			}
			if expected == 200 && body.Secret != token.Secret || expected != 200 && body.Secret != "" {
				t.Fatal("unexpected reveal secret")
			}
		}
		reveal(200)
		call(t, reopened, "combined", "get", tasks[control.MCPTokenPurposeModel], "update_task_not_found")
		modelAdvance := map[string]any{"taskId": tasks[control.MCPTokenPurposeModel]["taskId"], "expectedStage": "baseline"}
		call(t, reopened, "combined", "advance", modelAdvance, "update_task_not_found")
		if model := call(t, reopened, control.MCPTokenPurposeModel, "get", tasks[control.MCPTokenPurposeModel], ""); model["stage"] != "baseline" {
			t.Fatal("revoked model task changed")
		}
		appAdvance := map[string]any{"taskId": tasks[control.MCPTokenPurposeApp]["taskId"], "expectedStage": "baseline"}
		if app := call(t, reopened, "combined", "advance", appAdvance, ""); app["stage"] != "candidate" {
			t.Fatal("retained application task did not advance")
		}
		out = httptest.NewRecorder()
		reopened.ServeHTTP(out, httptest.NewRequest("DELETE", path, nil))
		if out.Code != 204 {
			t.Fatalf("revoke: HTTP %d", out.Code)
		}
		reveal(409)
	})
}
