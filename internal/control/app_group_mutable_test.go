package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"github.com/verdantflarehub/verdantflare-service-control/internal/store"
)

type memoryCatalogActionRepo struct {
	*store.Memory
	tasks map[string]domain.CatalogUpdate
}

func newMemoryCatalogActionRepo() *memoryCatalogActionRepo {
	return &memoryCatalogActionRepo{
		Memory: store.NewMemoryBootstrap(),
		tasks:  map[string]domain.CatalogUpdate{},
	}
}

func (r *memoryCatalogActionRepo) ReadCatalogUpdateBaseline(_ context.Context, _ domain.CatalogUpdateActor, record domain.CatalogUpdateBaselineRecord) (domain.CatalogUpdateBaselineRecord, error) {
	return record, nil
}

func (r *memoryCatalogActionRepo) CreateCatalogUpdate(_ context.Context, _ domain.CatalogUpdateActor, task domain.CatalogUpdate) (domain.CatalogUpdate, error) {
	task.Steps = []domain.CatalogUpdateStep{{Stage: task.Stage, At: task.CreatedAt}}
	r.tasks[task.ID] = task
	return task, nil
}

func (r *memoryCatalogActionRepo) GetCatalogUpdate(_ context.Context, _ domain.CatalogUpdateActor, _ string, id string) (domain.CatalogUpdate, error) {
	task, ok := r.tasks[id]
	if !ok {
		return domain.CatalogUpdate{}, domain.NewError(404, "update_task_not_found", "not found")
	}
	return task, nil
}

func (r *memoryCatalogActionRepo) GetCatalogUpdateByRequest(_ context.Context, _ domain.CatalogUpdateActor, _ string, requestID string) (domain.CatalogUpdate, error) {
	for _, task := range r.tasks {
		if task.RequestID == requestID {
			return task, nil
		}
	}
	return domain.CatalogUpdate{}, domain.NewError(404, "update_task_not_found", "not found")
}

func (r *memoryCatalogActionRepo) AdvanceCatalogUpdate(_ context.Context, _ domain.CatalogUpdateActor, _ string, id string, _ domain.CatalogUpdateStage) (domain.CatalogUpdate, error) {
	return r.tasks[id], nil
}

func (r *memoryCatalogActionRepo) RunCatalogAction(ctx context.Context, _ domain.CatalogUpdateActor, _ string, id string, run func(context.Context, *domain.CatalogUpdate) error) (domain.CatalogUpdate, error) {
	task, ok := r.tasks[id]
	if !ok {
		return domain.CatalogUpdate{}, domain.NewError(404, "update_task_not_found", "not found")
	}
	copyTask := task
	if err := run(ctx, &copyTask); err != nil {
		return task, err
	}
	r.tasks[id] = copyTask
	return copyTask, nil
}

func TestAppEditorialCanChangeGroupIDWithAuditAndValidation(t *testing.T) {
	ctx := context.Background()
	repo := newMemoryCatalogActionRepo()
	const subject = "00000000-0000-4000-8000-000000000001"

	created, err := repo.CreateManagedApp(ctx, domain.App{
		ID:               "world-mcp",
		Name:             "World MCP",
		GroupID:          "system",
		Category:         "创作工具",
		SortOrder:        110,
		Summary:          "3D 世界生成",
		Description:      "World MCP 应用说明",
		Developer:        "VerdantFlare",
		Visibility:       "listed",
		Channel:          "Stable",
		Enabled:          true,
		Version:          "0.2.0",
		PublishedVersion: "0.2.0",
		Showcase:         domain.AppShowcase{Screenshots: []string{"https://example.test/world.png"}, Highlights: []string{"三维重建"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CreateAppVersion(ctx, domain.AppVersion{
		AppID:   "world-mcp",
		Version: "0.2.0",
		Chart: &domain.AppVersionChart{
			OCIRef:         "oci://registry.verdantflare.ai/charts/world-mcp",
			Version:        "0.2.0",
			ManifestDigest: "sha256:" + strings.Repeat("a", 64),
			PackageDigest:  "sha256:" + strings.Repeat("b", 64),
		},
	}); err != nil {
		t.Fatal(err)
	}

	service := NewService(repo)
	service.ConfigureCatalogUpdateWorkflow("test", true)
	identity := MCPIdentity{Subject: subject, TokenID: "tok_test", Purpose: MCPTokenPurposeApp}

	// 1. Nonexistent groupId must be rejected with 400 app_group_invalid.
	badCandidate, _ := json.Marshal(map[string]any{
		"expectedRevision": created.App.Revision,
		"patch":            map[string]any{"groupId": "nonexistent"},
	})
	_, err = service.RunCatalogAction(ctx, identity, CatalogActionInput{
		RequestID: "req_group_invalid_001",
		ObjectID:  "world-mcp",
		Operation: "app.editorial",
		Candidate: badCandidate,
	}, "")
	var domErr *domain.Error
	if !errors.As(err, &domErr) || domErr.Status != 400 || domErr.Code != "app_group_invalid" {
		t.Fatalf("invalid groupId err = %v, want 400 app_group_invalid", err)
	}

	// 2. Empty groupId must also be rejected with 400 app_group_invalid.
	emptyCandidate, _ := json.Marshal(map[string]any{
		"expectedRevision": created.App.Revision,
		"patch":            map[string]any{"groupId": ""},
	})
	_, err = service.RunCatalogAction(ctx, identity, CatalogActionInput{
		RequestID: "req_group_empty_001",
		ObjectID:  "world-mcp",
		Operation: "app.editorial",
		Candidate: emptyCandidate,
	}, "")
	if !errors.As(err, &domErr) || domErr.Status != 400 || domErr.Code != "app_group_invalid" {
		t.Fatalf("empty groupId err = %v, want 400 app_group_invalid", err)
	}

	// 3. Valid groupId change succeeds, records audit baseline/receipt/result, and updates catalog feed.
	validCandidate, _ := json.Marshal(map[string]any{
		"expectedRevision": created.App.Revision,
		"patch":            map[string]any{"groupId": "desktop"},
	})
	task, err := service.RunCatalogAction(ctx, identity, CatalogActionInput{
		RequestID: "req_group_desktop_001",
		ObjectID:  "world-mcp",
		Operation: "app.editorial",
		Candidate: validCandidate,
	}, "")
	if err != nil {
		t.Fatalf("app.editorial groupId update failed: %v", err)
	}
	if task.Stage != domain.CatalogUpdateVerified {
		t.Fatalf("task stage = %s, want verified", task.Stage)
	}
	var baseline, receipt, result domain.App
	if err := json.Unmarshal(task.Baseline, &baseline); err != nil {
		t.Fatalf("unmarshal baseline: %v", err)
	}
	if err := json.Unmarshal(task.Receipt, &receipt); err != nil {
		t.Fatalf("unmarshal receipt: %v", err)
	}
	if err := json.Unmarshal(task.Result, &result); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if baseline.GroupID != "system" || receipt.GroupID != "desktop" || result.GroupID != "desktop" {
		t.Fatalf("audit record mismatch: baseline=%q receipt=%q result=%q", baseline.GroupID, receipt.GroupID, result.GroupID)
	}
	if result.Revision != created.App.Revision+1 || result.PublishedVersion != "0.2.0" {
		t.Fatalf("unexpected result after group change: %+v", result)
	}
	catalog, _, _, err := service.MarketAppsYAML(ctx, "org_verdantflare", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Apps) != 1 || catalog.Apps[0].AppID != "world-mcp" || catalog.Apps[0].GroupID != "desktop" || catalog.Apps[0].Version != "0.2.0" {
		t.Fatalf("station catalog feed mismatch: %+v", catalog.Apps)
	}
}

func TestManagedUpdateCanChangeGroupIDAndValidatesTargetGroup(t *testing.T) {
	ctx := context.Background()
	repo := store.NewMemoryBootstrap()
	const subject = "00000000-0000-4000-8000-000000000001"
	service := NewService(repo)

	created, err := service.CreateManagedApp(ctx, subject, ManagedAppInput{
		ID:       "world-mirror",
		Name:     "WorldMirror 2.0",
		GroupID:  "system",
		Category: "创作工具",
		Summary:  "WorldMirror 服务",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Invalid group rejected.
	if _, err := service.UpdateManagedApp(ctx, subject, created.App.ID, ManagedAppInput{
		Name:     "WorldMirror 2.0",
		GroupID:  "unknown",
		Category: "创作工具",
		Summary:  "WorldMirror 服务",
		Channel:  "Candidate",
	}); err == nil {
		t.Fatal("invalid groupId must be rejected")
	}

	// Clearing existing group rejected.
	if _, err := service.UpdateManagedApp(ctx, subject, created.App.ID, ManagedAppInput{
		Name:     "WorldMirror 2.0",
		GroupID:  "",
		Category: "创作工具",
		Summary:  "WorldMirror 服务",
		Channel:  "Candidate",
	}); err == nil {
		t.Fatal("clearing existing groupId must be rejected")
	}

	// Valid target group succeeds.
	updated, err := service.UpdateManagedApp(ctx, subject, created.App.ID, ManagedAppInput{
		Name:     "WorldMirror 2.0",
		GroupID:  "desktop",
		Category: "创作工具",
		Summary:  "WorldMirror 服务",
		Channel:  "Candidate",
	})
	if err != nil {
		t.Fatalf("UpdateManagedApp groupId change failed: %v", err)
	}
	if updated.App.GroupID != "desktop" {
		t.Fatalf("updated groupId = %q, want desktop", updated.App.GroupID)
	}
}

func TestAuditAppChartConclusionUnaffectedByGroupChange(t *testing.T) {
	ctx := context.Background()
	repo := store.NewMemoryBootstrap()
	const subject = "00000000-0000-4000-8000-000000000001"
	service := NewService(repo)

	created, err := repo.CreateManagedApp(ctx, domain.App{
		ID:          "world-mcp",
		Name:        "World MCP",
		GroupID:     "system",
		Category:    "创作工具",
		Summary:     "3D 世界生成",
		Description: "World MCP",
		Channel:     "Candidate",
		Visibility:  "hidden",
	})
	if err != nil {
		t.Fatal(err)
	}

	archive := chartArchiveForTest(t, map[string]string{
		"world-mcp/Chart.yaml":                "apiVersion: v2\nname: world-mcp\ntype: application\nversion: 0.2.0\nappVersion: 0.2.0\n",
		"world-mcp/values.yaml":               "image:\n  repository: registry.example.test/world-mcp\n  tag: 0.2.0\n  digest: sha256:" + strings.Repeat("a", 64) + "\n  pullPolicy: Always\nresources:\n  requests: {cpu: 1}\n  limits: {cpu: 2}\nstorage:\n  create: true\n  size: 10Gi\n  storageClassName: standard\n",
		"world-mcp/values.schema.json":        `{"type":"object"}`,
		"world-mcp/templates/deployment.yaml": "kind: Deployment\n",
		"world-mcp/templates/service.yaml":    "kind: Service\nspec:\n  type: ClusterIP\n",
		"world-mcp/templates/pvc.yaml":        "kind: PersistentVolumeClaim\n",
	})

	before, err := service.AuditAppChart(ctx, subject, "world-mcp", archive)
	if err != nil {
		t.Fatal(err)
	}
	if !before.StaticChecksPassed {
		t.Fatalf("expected CPU chart static checks to pass, got %+v", before)
	}

	newGroup := "desktop"
	if _, err := service.PatchManagedAppV2(ctx, subject, "world-mcp", fmt.Sprintf("app:world-mcp:%d", created.App.Revision), PatchAppV2Input{GroupID: &newGroup}); err != nil {
		t.Fatal(err)
	}

	after, err := service.AuditAppChart(ctx, subject, "world-mcp", archive)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("audit conclusion changed after groupId change:\nbefore=%+v\nafter=%+v", before, after)
	}
}
