package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/verdantflarehub/verdantflare-service-control/internal/config"
	"github.com/verdantflarehub/verdantflare-service-control/internal/control"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"github.com/verdantflarehub/verdantflare-service-control/internal/store"
	"image"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func TestAssetPostgresMCPWorkflow(t *testing.T) {
	raw := os.Getenv("CONTROL_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("remote disposable database not configured")
	}
	u, e := url.Parse(raw)
	if e != nil || !strings.HasSuffix(u.Path, "_test") {
		t.Fatal("requires disposable *_test database")
	}
	p, e := store.OpenPostgres(raw, 5, 2, time.Now())
	if e != nil {
		t.Fatal(e)
	}
	defer p.Close()
	ctx := context.Background()
	subject := "00000000-0000-4000-8000-000000000001"
	if _, _, e = p.SetAssetOperator(ctx, subject, domain.AssetOfficialOrganization, true); e != nil {
		t.Fatal(e)
	}
	service := control.NewService(p, nil)
	token, e := service.CreateMCPToken(ctx, subject, control.CreateMCPTokenInput{Name: "integration test", Purpose: control.MCPTokenPurposeAsset, ExpiresInDays: 1})
	if e != nil {
		t.Fatal(e)
	}
	server := New(config.Config{DevLoginSubject: subject}, service, slog.New(slog.NewTextHandler(io.Discard, nil)))
	call := func(op string, args map[string]any) map[string]any {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "asset_publish." + op, "arguments": args}})
		r := httptest.NewRequest("POST", "https://hub.example/api/control/mcp", bytes.NewReader(b))
		r.Header.Set("Authorization", "Bearer "+token.Secret)
		w := httptest.NewRecorder()
		server.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("%s HTTP %d %s", op, w.Code, w.Body.String())
		}
		var envelope struct {
			Result struct {
				Error   bool           `json:"isError"`
				Content map[string]any `json:"structuredContent"`
			} `json:"result"`
		}
		if json.Unmarshal(w.Body.Bytes(), &envelope) != nil || envelope.Result.Error {
			t.Fatalf("%s failed: %s", op, w.Body.String())
		}
		return envelope.Result.Content
	}
	// Tenant membership management must never grant the internal operator role.
	forbiddenRole := httptest.NewRequest("POST", "https://hub.example/api/control/settings/members", strings.NewReader(`{"email":"role-test@example.test","role":"asset_ops_admin"}`))
	denied := httptest.NewRecorder()
	server.ServeHTTP(denied, forbiddenRole)
	if denied.Code != 400 && denied.Code != 403 {
		t.Fatalf("tenant role escalation HTTP%d: %s", denied.Code, denied.Body.String())
	}
	// Tool discovery is the actual authenticated protocol, not just a static array check.
	r := httptest.NewRequest("POST", "https://hub.example/api/control/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	r.Header.Set("Authorization", "Bearer "+token.Secret)
	w := httptest.NewRecorder()
	server.ServeHTTP(w, r)
	var listed struct {
		Result struct {
			Tools []hubMCPTool `json:"tools"`
		} `json:"result"`
	}
	if json.Unmarshal(w.Body.Bytes(), &listed) != nil || len(listed.Result.Tools) != 10 {
		t.Fatalf("tools/list returned %d tools", len(listed.Result.Tools))
	}
	draftArgs := map[string]any{"requestId": "mcp-draft", "mediaType": "image", "title": "MCP 集成测试图", "category": "image", "subjectCategory": "beauty", "publicationKind": "vf_original", "rightsStatement": "隔离测试自制图，不发布到生产", "audience": "hub_members", "promptOrigin": "not_provided"}
	draft := call("draft.create", draftArgs)
	resource := draft["resource"].(map[string]any)
	id := resource["resourceId"].(string)
	if replay := call("draft.create", draftArgs); replay["resource"].(map[string]any)["resourceId"] != id {
		t.Fatal("create replay did not recover original resource")
	}
	var imageBuffer bytes.Buffer
	_ = png.Encode(&imageBuffer, image.NewRGBA(image.Rect(0, 0, 2, 2)))
	data := make([]byte, 2<<20)
	copy(data, imageBuffer.Bytes())
	hash := sha256.Sum256(data)
	upload := call("upload.prepare", map[string]any{"requestId": "mcp-upload", "resourceId": id, "expectedRevision": 1, "mediaRole": "cover", "mime": "image/png", "sizeBytes": len(data), "sha256": hex.EncodeToString(hash[:])})
	quota := 1
	update := domain.MCPTokenUpdate{Name: token.Name, Scopes: token.Scopes, ExpectedRevision: token.Revision, AssetUploadLimitMiB: &quota}
	edited, err := service.UpdateMCPToken(ctx, subject, token.ID, update)
	if err != nil {
		t.Fatal(err)
	}
	prepareRequest := httptest.NewRequest(http.MethodPost, "https://hub.example/api/control/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"asset_publish.upload.prepare","arguments":{"requestId":"over-limit","resourceId":"`+id+`","expectedRevision":1,"mediaRole":"cover","mime":"image/png","sizeBytes":2097152,"sha256":"`+hex.EncodeToString(hash[:])+`"}}}`))
	prepareRequest.Header.Set("Authorization", "Bearer "+token.Secret)
	prepareResponse := httptest.NewRecorder()
	server.ServeHTTP(prepareResponse, prepareRequest)
	var deniedPrepare struct {
		Result struct {
			IsError           bool
			StructuredContent struct{ Code string }
		}
	}
	if err := json.Unmarshal(prepareResponse.Body.Bytes(), &deniedPrepare); err != nil || !deniedPrepare.Result.IsError || deniedPrepare.Result.StructuredContent.Code != "asset_upload_size" {
		t.Fatalf("over-limit prepare: %s", prepareResponse.Body.String())
	}
	lowRequest := httptest.NewRequest(http.MethodPut, "https://hub.example/api/control/asset-publishing/uploads/"+upload["uploadId"].(string), bytes.NewReader(data))
	lowRequest.Header.Set("Authorization", "Bearer "+token.Secret)
	lowRequest.Header.Set("Content-Type", "image/png")
	lowResponse := httptest.NewRecorder()
	server.ServeHTTP(lowResponse, lowRequest)
	if lowResponse.Code != 413 {
		t.Fatalf("old handle after quota reduction: %d", lowResponse.Code)
	}
	quotaStatus := call("upload.status", map[string]any{"resourceId": id, "uploadId": upload["uploadId"]})
	if quotaStatus["status"] != "prepared" {
		t.Fatal("rejected PUT consumed handle")
	}
	other, err := service.CreateMCPToken(ctx, subject, control.CreateMCPTokenInput{Name: "other quota", Scopes: token.Scopes})
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{other.Secret, ""} {
		req := httptest.NewRequest(http.MethodPut, lowRequest.URL.String(), bytes.NewReader(data))
		if secret != "" {
			req.Header.Set("Authorization", "Bearer "+secret)
		}
		req.Header.Set("Content-Type", "image/png")
		w := httptest.NewRecorder()
		server.ServeHTTP(w, req)
		if w.Code != http.StatusNotFound {
			t.Fatalf("foreign upload credential HTTP %d", w.Code)
		}
	}
	quota = 2
	update.ExpectedRevision = edited.Revision
	if _, err := service.UpdateMCPToken(ctx, subject, token.ID, update); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPut, "https://hub.example/api/control/asset-publishing/uploads/"+upload["uploadId"].(string), bytes.NewReader(data))
	request.Header.Set("Authorization", "Bearer "+token.Secret)
	request.Header.Set("Content-Type", "image/png")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != 200 {
		t.Fatalf("PUT: %d %s", response.Code, response.Body.String())
	}
	attached := call("item.add", map[string]any{"requestId": "mcp-item", "resourceId": id, "expectedRevision": 1, "uploadId": upload["uploadId"]})
	revision := attached["resource"].(map[string]any)["revision"]
	ready := call("readiness", map[string]any{"resourceId": id})
	if ready["ready"] != true {
		t.Fatalf("not ready: %+v", ready)
	}
	publishArgs := map[string]any{"requestId": "mcp-publish", "resourceId": id, "expectedRevision": revision}
	published := call("publish", publishArgs)
	if published["projectionReadback"] != "verified" {
		t.Fatal("missing verified customer projection")
	}
	replay := call("publish", publishArgs)
	if replay["resource"].(map[string]any)["revision"] != published["resource"].(map[string]any)["revision"] || replay["projectionReadback"] != "verified" {
		t.Fatal("publish replay did not recover original revision and customer projection")
	}
	details := call("get", map[string]any{"resourceId": id})
	if snapshots, ok := details["publications"].([]any); !ok || len(snapshots) != 1 {
		t.Fatal("expected one publication snapshot after replay")
	}
	media := details["media"].([]any)
	if len(media) != 1 || media[0].(map[string]any)["verification"] != "verified" {
		t.Fatalf("media verification=%+v", media)
	}
	imageResponse := httptest.NewRecorder()
	server.ServeHTTP(imageResponse, httptest.NewRequest("GET", "https://hub.example/api/control/resources/"+id+"/image?v=legacy", nil))
	if imageResponse.Code != 200 || imageResponse.Header().Get("Cache-Control") != "private, no-cache" || !bytes.Equal(imageResponse.Body.Bytes(), data) {
		t.Fatal("customer projection bytes/cache mismatch")
	}
	revision = published["resource"].(map[string]any)["revision"]
	call("withdraw", map[string]any{"requestId": "mcp-withdraw", "resourceId": id, "expectedRevision": revision, "reason": "集成测试撤回"})
	conditional := httptest.NewRequest("GET", "https://hub.example/api/control/resources/"+id+"/image?v=legacy", nil)
	conditional.Header.Set("If-None-Match", `"`+hex.EncodeToString(hash[:])+`"`)
	imageResponse = httptest.NewRecorder()
	server.ServeHTTP(imageResponse, conditional)
	if imageResponse.Code != 404 {
		t.Fatalf("withdrawn conditional response=%d", imageResponse.Code)
	}
	if _, _, e = p.SetAssetOperator(ctx, subject, domain.AssetOfficialOrganization, false); e != nil {
		t.Fatal(e)
	}
	w = httptest.NewRecorder()
	server.ServeHTTP(w, r.Clone(ctx))
	if w.Code != 403 {
		t.Fatal("revoked role accepted by MCP")
	}
}
