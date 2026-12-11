package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"testing"

	"github.com/verdantflarehub/verdantflare-service-control/internal/control"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"github.com/verdantflarehub/verdantflare-service-control/internal/store"
)

// verifyOfficialInputHubDomains exercises the endpoint's persistent application
// and model operations. The caller is the isolated test driver, not a skill host.
func verifyOfficialInputHubDomains(t *testing.T, ctx context.Context, repo *store.Postgres, svc *control.Service, operator, org, member, skillID string, post func(string, string, string, any) *http.Response) {
	t.Helper()
	const appID, modelID = "official-input-isolated-app", "official-input-isolated-model"
	const skillOnly = "00000000-0000-4000-8000-000000000003"
	if _, err := repo.BindLoginUser(ctx, org, skillOnly, "skill-only@skill-version.example.invalid", "成员"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := repo.GrantSkillOperator(ctx, skillOnly, org); err != nil {
		t.Fatal(err)
	}
	issue := func(subject, purpose string) string {
		t.Helper()
		token, err := svc.CreateMCPToken(ctx, subject, control.CreateMCPTokenInput{Name: "Isolated specialist validation", Purpose: purpose, ExpiresInDays: 1})
		if err != nil {
			t.Fatal(err)
		}
		return token.Secret
	}
	appToken := issue(operator, "app_publish")
	modelToken := issue(operator, "model_publish")
	skillToken := issue(skillOnly, "skill_publish")
	for _, test := range []struct{ subject, purpose string }{
		{skillOnly, "app_publish"}, {skillOnly, "model_publish"}, {member, "skill_publish"}, {member, "app_publish"}, {member, "model_publish"},
	} {
		_, err := svc.CreateMCPToken(ctx, test.subject, control.CreateMCPTokenInput{Name: "Forbidden issuance", Purpose: test.purpose})
		var fault *domain.Error
		if !errors.As(err, &fault) || fault.Status != http.StatusForbidden {
			t.Fatalf("unexpected role decision for %s: %v", test.purpose, err)
		}
	}

	app, err := repo.CreateManagedApp(ctx, domain.App{
		ID: appID, Name: "Isolated app", GroupID: "image", Category: "Image",
		Summary: "Original isolated app summary", Description: "Isolated editorial validation",
		Developer: "VerdantFlare", Visibility: "hidden",
	})
	if err != nil {
		t.Fatal(err)
	}
	model, err := repo.CreateManagedModel(ctx, domain.PublicModel{
		ID: modelID, Name: "Isolated model", Provider: "Isolated fixture",
		Summary: "Original isolated model summary", Categories: []string{"文本生成"},
	})
	if err != nil {
		t.Fatal(err)
	}

	market := func(secret, name string, args any, out any) {
		t.Helper()
		result := readSkillToolResult(t, name, post("/mcp", secret, name, args))
		if result.IsError || json.Unmarshal(result.Content, out) != nil {
			t.Fatalf("%s failed: %s", name, result.Content)
		}
	}
	appState := func() domain.App {
		t.Helper()
		view, err := repo.ManagedApp(ctx, appID)
		if err != nil {
			t.Fatal(err)
		}
		return view.App
	}
	modelState := func() domain.PublicModel {
		t.Helper()
		items, err := repo.ListManagedModels(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range items {
			if item.ID == modelID {
				return item
			}
		}
		t.Fatal("isolated model missing")
		return domain.PublicModel{}
	}
	const versionTool = "skill_publish.versions"
	args := map[string]string{"skillId": skillID}
	if result := readSkillToolResult(t, versionTool, post("/mcp", skillToken, versionTool, args)); result.IsError {
		t.Fatalf("skill token could not read versions: %s", result.Content)
	}
	for _, token := range []string{appToken, modelToken} {
		result := readSkillToolResult(t, versionTool, post("/mcp", token, versionTool, args))
		expectToolError(t, result, http.StatusForbidden, "MCP_TOOL_FORBIDDEN")
	}
	for _, test := range []struct {
		secret, objectID, operation string
		candidate                   any
	}{
		{appToken, modelID, "model.editorial", map[string]any{"expectedRevision": model.Revision, "model": model}},
		{modelToken, appID, "app.editorial", map[string]any{"expectedRevision": app.App.Revision, "patch": map[string]string{"summary": "Wrong-purpose app candidate"}}},
	} {
		result := readSkillToolResult(t, "update_specialist.run", post("/mcp", test.secret, "update_specialist.run", map[string]any{
			"objectId": test.objectID, "operation": test.operation, "requestId": "wrong-purpose-" + test.objectID, "candidate": test.candidate,
		}))
		expectToolError(t, result, http.StatusBadRequest, "update_operation_invalid")
	}
	if !reflect.DeepEqual(appState(), app.App) || !reflect.DeepEqual(modelState(), model) {
		t.Fatal("forbidden operations changed isolated fixtures")
	}
	t.Log("ordinary member and skill-only actor cannot acquire other operation tokens; wrong entry/purpose writes rejected with unchanged objects")

	run := func(secret, id, operation, requestID, wantSummary string, revision int, candidate any) int {
		t.Helper()
		var before domain.CatalogUpdateBaselineRecord
		market(secret, "update_specialist.read", map[string]string{"objectId": id}, &before)
		if before.ObjectID != id || before.Revision != revision {
			t.Fatalf("stale fixture baseline for %s: %+v", id, before)
		}
		args := map[string]any{"objectId": id, "operation": operation, "requestId": requestID, "candidate": candidate}
		var applied, resumed, replayed domain.CatalogUpdate
		market(secret, "update_specialist.run", args, &applied)
		market(secret, "update_specialist.resume", map[string]string{"taskId": applied.ID}, &resumed)
		market(secret, "update_specialist.run", args, &replayed)
		if applied.ID == "" || applied.Stage != domain.CatalogUpdateVerified || applied.CandidateSHA256 == "" ||
			resumed.ID != applied.ID || replayed.ID != applied.ID || len(applied.Receipt) == 0 ||
			!bytes.Equal(applied.Receipt, resumed.Receipt) || !bytes.Equal(applied.Receipt, replayed.Receipt) {
			t.Fatalf("%s update did not verify and replay the original receipt", id)
		}
		var after domain.CatalogUpdateBaselineRecord
		market(secret, "update_specialist.read", map[string]string{"objectId": id}, &after)
		if after.ObjectID != id || after.Revision != revision+1 || after.Summary != wantSummary {
			t.Fatalf("%s did not persist the expected summary and revision", id)
		}
		t.Logf("path=/mcp operation=%s object=%s request=%s task=%s candidateSha256=%s revision=%d->%d", operation, id, requestID, applied.ID, applied.CandidateSHA256, revision, after.Revision)
		return after.Revision
	}

	appCandidate := func(revision int, summary string) map[string]any {
		return map[string]any{"expectedRevision": revision, "patch": map[string]string{"summary": summary}}
	}
	const changedApp = "Temporary app summary from the isolated specialist"
	appRevision := run(appToken, appID, "app.editorial", "isolated-application-edit", changedApp, app.App.Revision, appCandidate(app.App.Revision, changedApp))
	run(appToken, appID, "app.editorial", "isolated-application-restore", app.App.Summary, appRevision, appCandidate(appRevision, app.App.Summary))
	restoredApp := appState()
	// Normalize the fields that are expected to advance on a valid write.
	restoredApp.Revision, restoredApp.UpdatedAt = app.App.Revision, app.App.UpdatedAt
	if !reflect.DeepEqual(restoredApp, app.App) {
		t.Fatal("application did not restore to original editorial and distribution fields")
	}

	modelCandidate := func(revision int, summary string) map[string]any {
		document := model
		document.Summary = summary
		return map[string]any{"expectedRevision": revision, "model": document}
	}
	const changedModel = "Temporary model summary from the isolated specialist"
	modelRevision := run(modelToken, modelID, "model.editorial", "isolated-model-edit", changedModel, model.Revision, modelCandidate(model.Revision, changedModel))
	run(modelToken, modelID, "model.editorial", "isolated-model-restore", model.Summary, modelRevision, modelCandidate(modelRevision, model.Summary))
	restoredModel := modelState()
	restoredModel.Revision = model.Revision
	if !reflect.DeepEqual(restoredModel, model) {
		t.Fatal("model did not restore to original editorial and visibility fields")
	}
}
