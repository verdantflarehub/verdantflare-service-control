package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"image"
	"image/png"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAssetPostgresTransactions(t *testing.T) {
	raw := os.Getenv("CONTROL_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("remote disposable database not configured")
	}
	u, e := url.Parse(raw)
	if e != nil || !strings.HasSuffix(u.Path, "_test") {
		t.Fatal("requires disposable *_test database")
	}
	p, e := OpenPostgres(raw, 5, 2, time.Now())
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	a := domain.AssetActor{Subject: "test-operator", OrganizationID: domain.AssetOfficialOrganization, TokenID: "test-token"}
	create := domain.AssetCommand{RequestID: "draft-1", MediaType: "image", Title: "测试图", Category: "image", SubjectCategory: "beauty", PublicationKind: "vf_original", RightsStatement: "测试自制图", Audience: "hub_members", PromptOrigin: "not_provided"}
	mutate := func(op string, c domain.AssetCommand) json.RawMessage {
		t.Helper()
		r, e := p.AssetMutate(ctx, a, op, c)
		if e != nil {
			t.Fatalf("%s: %v", op, e)
		}
		return r
	}
	response := mutate("draft.create", create)
	var created struct {
		Resource domain.CreativeResource `json:"resource"`
	}
	if e = json.Unmarshal(response, &created); e != nil {
		t.Fatal(e)
	}
	id := created.Resource.ResourceID
	if id == "" || created.Resource.Revision != 1 || created.Resource.Status != "draft" {
		t.Fatalf("create=%s", response)
	}
	if got := mutate("draft.create", create); !sameAssetJSON(got, response) {
		t.Fatal("idempotent result changed")
	}
	changed := create
	changed.Title = "another"
	if _, e = p.AssetMutate(ctx, a, "draft.create", changed); e == nil {
		t.Fatal("same request ID accepted different intent")
	}
	listed, err := p.AssetList(ctx, domain.AssetCommand{Limit: 20})
	if err != nil || listed.Total != 1 || listed.Counts["draft"] != 1 {
		t.Fatalf("operator list: %+v %v", listed, err)
	}
	if _, e = p.GetCreativeResource(ctx, domain.AssetOfficialOrganization, id); e == nil {
		t.Fatal("customer sees draft")
	}
	d, e := p.AssetGet(ctx, id)
	if e != nil {
		t.Fatal(e)
	}
	if d.ItemCount != 0 || d.ImageURL != "" || d.ImageSHA256 != "" {
		t.Fatalf("candidate fabricated media: %+v", d)
	}
	var imageBuffer bytes.Buffer
	_ = png.Encode(&imageBuffer, image.NewRGBA(image.Rect(0, 0, 2, 2)))
	data := imageBuffer.Bytes()
	hash := sha256.Sum256(data)
	prepare := domain.AssetCommand{ResourceID: id, ExpectedRevision: 1, RequestID: "prepare-1", MediaRole: "cover", MIME: "image/png", SizeBytes: int64(len(data)), SHA256: hex.EncodeToString(hash[:])}
	var upload domain.AssetUpload
	if e = json.Unmarshal(mutate("upload.prepare", prepare), &upload); e != nil {
		t.Fatal(e)
	}
	if !strings.HasPrefix(upload.UploadURL, "/asset-publishing/uploads/") {
		t.Fatal("bearer upload path wrong")
	}
	other := a
	other.Subject = "other"
	if _, e = p.AssetUploadClaim(ctx, other, id, upload.UploadID); e == nil {
		t.Fatal("upload stolen by other subject")
	}
	if _, e = p.AssetUploadClaim(ctx, a, id, upload.UploadID); e != nil {
		t.Fatal(e)
	}
	if _, e = p.AssetUploadClaim(ctx, a, id, upload.UploadID); e == nil {
		t.Fatal("duplicate PUT accepted")
	}
	if e = p.AssetUploadFinish(ctx, a, upload.UploadID, data, true); e != nil {
		t.Fatal(e)
	}
	item := domain.AssetCommand{ResourceID: id, ExpectedRevision: 1, RequestID: "item-1", UploadID: upload.UploadID}
	itemResponse := mutate("item.add", item)
	var attached struct {
		Resource domain.CreativeResource `json:"resource"`
	}
	_ = json.Unmarshal(itemResponse, &attached)
	if attached.Resource.ImageURL != "" || attached.Resource.VideoURL != "" {
		t.Fatal("draft exposed nonfunctional customer media URLs")
	}

	if !sameAssetJSON(itemResponse, mutate("item.add", item)) {
		t.Fatal("consumed upload replay failed before CAS")
	}
	d, e = p.AssetGet(ctx, id)
	if e != nil || !d.Readiness.Ready || d.Revision != 2 {
		t.Fatalf("detail=%+v err=%v", d, e)
	}
	if _, e = p.GetCreativeResourceImage(ctx, domain.AssetOfficialOrganization, id); e == nil {
		t.Fatal("customer reads draft bytes")
	}
	publish := domain.AssetCommand{ResourceID: id, ExpectedRevision: 2, RequestID: "publish-1"}
	pubResponse := mutate("publish", publish)
	if !sameAssetJSON(pubResponse, mutate("publish", publish)) {
		t.Fatal("publish replay not durable")
	}
	img, e := p.GetCreativeResourceImage(ctx, "customer-org", id)
	if e != nil || !bytes.Equal(img.Data, data) {
		t.Fatalf("published media: %v", e)
	}
	visible, err := p.ListCreativeResources(ctx, "customer-org", "image", "")
	if err != nil || len(visible) != 1 || visible[0].CanEdit {
		t.Fatalf("customer list: %+v %v", visible, err)
	}
	// Two requests at the same revision must not silently overwrite each other.
	var wg sync.WaitGroup
	var mu sync.Mutex
	success := 0
	conflicts := 0
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := p.AssetMutate(ctx, a, "update", domain.AssetCommand{ResourceID: id, ExpectedRevision: 3, RequestID: fmt.Sprintf("update-%d", i), Patch: map[string]string{"title": fmt.Sprintf("编辑%d", i)}})
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				success++
			} else if strings.Contains(err.Error(), "作品已修改") {
				conflicts++
			} else {
				t.Errorf("update: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if success != 1 || conflicts != 1 {
		t.Fatalf("success=%d conflicts=%d", success, conflicts)
	}
	d, e = p.AssetGet(ctx, id)
	if e != nil || d.Revision != 4 || len(d.Publications) != 2 {
		t.Fatalf("snapshots=%d revision=%d err=%v", len(d.Publications), d.Revision, e)
	}
	if d.Publications[1].Snapshot.Title != "测试图" {
		t.Fatal("old snapshot overwritten")
	}
	// Invalid active edit rolls back without an audit/revision/snapshot change.
	if _, e = p.AssetMutate(ctx, a, "update", domain.AssetCommand{ResourceID: id, ExpectedRevision: 4, RequestID: "bad-active-edit", Patch: map[string]string{"title": ""}}); e == nil {
		t.Fatal("active edit cleared required title")
	}
	d, _ = p.AssetGet(ctx, id)
	if d.Revision != 4 || len(d.Publications) != 2 {
		t.Fatal("failed active edit partially committed")
	}
	mutate("withdraw", domain.AssetCommand{ResourceID: id, ExpectedRevision: 4, RequestID: "withdraw-1", Reason: "测试撤回"})
	if _, e = p.GetCreativeResource(ctx, "customer-org", id); e == nil {
		t.Fatal("withdrawn metadata visible")
	}
	if _, e = p.GetCreativeResourceImage(ctx, "customer-org", id); e == nil {
		t.Fatal("withdrawn bytes visible")
	}
	// Responses survive reopening, including the old expected revision.
	if e = p.Close(); e != nil {
		t.Fatal(e)
	}
	p, e = OpenPostgres(raw, 5, 2, time.Now())
	if e != nil {
		t.Fatal(e)
	}
	defer p.Close()
	got, e := p.AssetMutate(ctx, a, "publish", publish)
	if e != nil || !sameAssetJSON(got, pubResponse) {
		t.Fatalf("reopen replay err=%v", e)
	}
}

func sameAssetJSON(a, b []byte) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

func TestAssetPostgresQuotaAndAssistantAtomicity(t *testing.T) {
	raw := os.Getenv("CONTROL_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("remote disposable database not configured")
	}
	u, e := url.Parse(raw)
	if e != nil || !strings.HasSuffix(u.Path, "_test") {
		t.Fatal("requires disposable *_test database")
	}
	p, e := OpenPostgres(raw, 5, 2, time.Now())
	if e != nil {
		t.Fatal(e)
	}
	defer p.Close()
	ctx := context.Background()
	a := domain.AssetActor{Subject: "quota-operator", OrganizationID: domain.AssetOfficialOrganization}
	result, e := p.AssetMutate(ctx, a, "draft.create", domain.AssetCommand{RequestID: "quota-draft", MediaType: "image", PublicationKind: "vf_original", RightsStatement: "自制测试"})
	if e != nil {
		t.Fatal(e)
	}
	var created struct {
		Resource domain.CreativeResource `json:"resource"`
	}
	_ = json.Unmarshal(result, &created)
	id := created.Resource.ResourceID
	for i := 0; i < 4; i++ {
		_, e = p.AssetMutate(ctx, a, "upload.prepare", domain.AssetCommand{ResourceID: id, ExpectedRevision: 1, RequestID: fmt.Sprintf("reserve-%d", i), MediaRole: "cover", MIME: "image/png", SizeBytes: 1024, SHA256: strings.Repeat("a", 64)})
		if e != nil {
			t.Fatal(e)
		}
	}
	if _, e = p.AssetMutate(ctx, a, "upload.prepare", domain.AssetCommand{ResourceID: id, ExpectedRevision: 1, RequestID: "over-quota", MediaRole: "cover", MIME: "image/png", SizeBytes: 1024, SHA256: strings.Repeat("a", 64)}); e == nil {
		t.Fatal("upload handle cap bypassed")
	}
	if _, e = p.db.ExecContext(ctx, `UPDATE control_creative_asset_upload SET expires_at=NOW()-INTERVAL '1 minute' WHERE resource_id=$1`, id); e != nil {
		t.Fatal(e)
	}
	if e = p.SweepAssetUploads(ctx); e != nil {
		t.Fatal(e)
	}
	if _, e = p.AssetMutate(ctx, a, "upload.prepare", domain.AssetCommand{ResourceID: id, ExpectedRevision: 1, RequestID: "after-cleanup", MediaRole: "cover", MIME: "image/png", SizeBytes: 1024, SHA256: strings.Repeat("a", 64)}); e != nil {
		t.Fatal("expired handles still consume quota:", e)
	}
	cmd := domain.AssistantAssetCommand{Operation: "create", OrganizationID: domain.AssetOfficialOrganization, Resource: domain.CreativeResource{ResourceID: "assistant-test-video", Title: "测试视频", MediaType: "video", Prompt: "测试"}, Image: []byte("cover")}
	if _, e = p.AssistantAssetMutate(ctx, "test-service", cmd); e == nil {
		t.Fatal("video without bytes was created")
	}
	var count int
	_ = p.db.QueryRowContext(ctx, `SELECT count(*) FROM control_creative_resource WHERE resource_id=$1`, cmd.Resource.ResourceID).Scan(&count)
	if count != 0 {
		t.Fatal("failed video left active orphan")
	}
	cmd.Video = []byte("video")
	createdAsset, e := p.AssistantAssetMutate(ctx, "test-service", cmd)
	if e != nil {
		t.Fatal(e)
	}
	again, e := p.AssistantAssetMutate(ctx, "test-service", cmd)
	if e != nil || again.Resource.ResourceID != createdAsset.Resource.ResourceID {
		t.Fatal("assistant create not idempotent", e)
	}
	appendCmd := domain.AssistantAssetCommand{Operation: "append", OrganizationID: domain.AssetOfficialOrganization, ResourceID: cmd.Resource.ResourceID, Item: domain.CreativeResourceItem{ItemID: "assistant-stable-item", Label: "test"}, Image: []byte("image")}
	if _, e = p.AssistantAssetMutate(ctx, "test-service", appendCmd); e != nil {
		t.Fatal(e)
	}
	if _, e = p.AssistantAssetMutate(ctx, "test-service", appendCmd); e != nil {
		t.Fatal("append replay failed", e)
	}
	appendCmd.Image = []byte("other")
	if _, e = p.AssistantAssetMutate(ctx, "test-service", appendCmd); e == nil {
		t.Fatal("stable item overwritten")
	}
	other := cmd
	other.Resource.ResourceID = "assistant-test-second-video"
	otherAsset, err := p.AssistantAssetMutate(ctx, "test-service", other)
	if err != nil {
		t.Fatal(err)
	}
	collision := appendCmd
	collision.ResourceID = other.Resource.ResourceID
	_, err = p.AssistantAssetMutate(ctx, "test-service", collision)
	var conflict *domain.Error
	if !errors.As(err, &conflict) || conflict.Status != 409 {
		t.Fatalf("reused item ID: got %v, want conflict", err)
	}
	after, err := p.GetCreativeResource(ctx, domain.AssetOfficialOrganization, collision.ResourceID)
	if err != nil || after.Revision != otherAsset.Resource.Revision {
		t.Fatal("rejected append changed the target revision", err)
	}
	removed, e := p.AssistantAssetMutate(ctx, "test-service", domain.AssistantAssetCommand{Operation: "delete", OrganizationID: domain.AssetOfficialOrganization, ResourceID: cmd.Resource.ResourceID, ItemID: appendCmd.Item.ItemID})
	if e != nil || removed.Withdrawn || len(removed.Resource.Items) != 1 {
		t.Fatalf("delete compatibility: %+v %v", removed, e)
	}
	withdrawn, e := p.AssistantAssetMutate(ctx, "test-service", domain.AssistantAssetCommand{Operation: "withdraw", OrganizationID: domain.AssetOfficialOrganization, ResourceID: cmd.Resource.ResourceID})
	if e != nil || !withdrawn.Withdrawn || withdrawn.Resource.Status != "withdrawn" {
		t.Fatalf("withdraw compatibility: %+v %v", withdrawn, e)
	}
	appendCmd.OrganizationID = "unrelated-org"
	if _, e = p.AssistantAssetMutate(ctx, "test-service", appendCmd); e == nil {
		t.Fatal("assistant cross-org write succeeded")
	}
}
