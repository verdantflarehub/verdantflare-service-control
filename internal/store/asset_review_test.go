package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func TestAssetPostgresCoverHistoryAndLegacyDelete(t *testing.T) {
	raw := os.Getenv("CONTROL_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("isolated DB required")
	}
	u, e := url.Parse(raw)
	if e != nil || !strings.HasSuffix(u.Path, "_test") {
		t.Fatal("requires disposable DB")
	}
	p, e := OpenPostgres(raw, 5, 2, time.Now())
	if e != nil {
		t.Fatal(e)
	}
	defer p.Close()
	ctx := context.Background()
	id := "review-cover-history"
	org := domain.AssetOfficialOrganization
	_, e = p.CreateCreativeResource(ctx, domain.CreativeResource{ResourceID: id, OrganizationID: org, Title: "cover regression", MediaType: "image", Prompt: "test", ImageMime: "image/png"}, []byte("current-legacy-cover"))
	if e != nil {
		t.Fatal(e)
	}
	// An older _base may differ from the parent after a legacy set-cover operation.
	old := []byte("original-cover")
	h := sha256.Sum256(old)
	_, e = p.db.ExecContext(ctx, `INSERT INTO control_creative_resource_item(item_id,resource_id,sort_order,label,image_mime,image_data,image_sha256) VALUES($1,$2,0,'original','image/png',$3,$4)`, id+"_base", id, old, hex.EncodeToString(h[:]))
	if e != nil {
		t.Fatal(e)
	}
	a := domain.AssetActor{Subject: "review-cover-operator", OrganizationID: org}
	for n, data := range [][]byte{[]byte("new-cover-1"), []byte("new-cover-2")} {
		d, e := p.AssetGet(ctx, id)
		if e != nil {
			t.Fatal(e)
		}
		// Explicitly classify this legacy fixture before any new operator mutation.
		if n == 0 {
			_, e = p.AssetMutate(ctx, a, "update", domain.AssetCommand{ResourceID: id, ExpectedRevision: d.Revision, RequestID: "review-classify", Patch: map[string]string{"publicationKind": "vf_original", "rightsStatement": "isolated fixture"}})
			if e != nil {
				t.Fatal(e)
			}
			d, _ = p.AssetGet(ctx, id)
		}
		sum := sha256.Sum256(data)
		var upload domain.AssetUpload
		b, e := p.AssetMutate(ctx, a, "upload.prepare", domain.AssetCommand{ResourceID: id, ExpectedRevision: d.Revision, RequestID: "review-prepare-" + string(rune('a'+n)), MediaRole: "cover", MIME: "image/png", SizeBytes: int64(len(data)), SHA256: hex.EncodeToString(sum[:])})
		if e != nil {
			t.Fatal(e)
		}
		_ = json.Unmarshal(b, &upload)
		if _, e = p.AssetUploadClaim(ctx, a, id, upload.UploadID); e != nil {
			t.Fatal(e)
		}
		if e = p.AssetUploadFinish(ctx, a, upload.UploadID, data, true); e != nil {
			t.Fatal(e)
		}
		if _, e = p.AssetMutate(ctx, a, "item.add", domain.AssetCommand{ResourceID: id, ExpectedRevision: d.Revision, RequestID: "review-attach-" + string(rune('a'+n)), UploadID: upload.UploadID}); e != nil {
			t.Fatal(e)
		}
		public, e := p.GetCreativeResource(ctx, org, id)
		if e != nil {
			t.Fatal(e)
		}
		if len(public.Items) != 2 || public.Items[0].ImageSHA256 != hex.EncodeToString(sum[:]) {
			t.Fatalf("old covers leaked into gallery: %+v", public.Items)
		}
		image, e := p.GetCreativeResourceImage(ctx, org, id)
		if e != nil {
			t.Fatal(e)
		}
		actual := sha256.Sum256(image.Data)
		if image.SHA256 != hex.EncodeToString(actual[:]) {
			t.Fatal("cover bytes/hash mismatch")
		}
	}
	_, e = p.db.ExecContext(ctx, `INSERT INTO control_creative_resource_item(item_id,resource_id,label,image_mime,image_data,image_sha256,media_role) VALUES('review-video',$1,'video','video/mp4','video','video-digest','video')`, id)
	if e != nil {
		t.Fatal(e)
	}
	var before, after int
	_ = p.db.QueryRowContext(ctx, `SELECT count(*) FROM control_creative_resource_item WHERE resource_id=$1`, id).Scan(&before)
	result, withdrawn, e := p.DeleteCreativeResourceItem(ctx, org, id, id+"_base")
	if e != nil || withdrawn || len(result.Items) != 1 {
		t.Fatalf("legacy delete=%+v withdrawn=%v err=%v", result, withdrawn, e)
	}
	_ = p.db.QueryRowContext(ctx, `SELECT count(*) FROM control_creative_resource_item WHERE resource_id=$1`, id).Scan(&after)
	if before != after {
		t.Fatal("legacy delete physically removed immutable history")
	}
	if _, _, e = p.DeleteCreativeResourceItem(ctx, org, id, "review-video"); e == nil {
		t.Fatal("video was accepted as an image")
	}
	if _, _, e = p.DeleteCreativeResourceItem(ctx, org, id, id+"_base"); e == nil {
		t.Fatal("removed image became editable again")
	}
	// The adapter must not revive a historical cover after deleting the only visible image.
	remaining := result.Items[0].ItemID
	deleted, e := p.AssistantAssetMutate(ctx, "review-service", domain.AssistantAssetCommand{Operation: "delete", OrganizationID: org, ResourceID: id, ItemID: remaining})
	if e != nil || !deleted.Withdrawn {
		t.Fatalf("historical cover revived: %+v %v", deleted, e)
	}
	// A customer's old set-cover route must update the pointer introduced by a previous deletion.
	customerID := "review-customer-covers"
	customerOrg := "review-customer"
	_, e = p.CreateCreativeResource(ctx, domain.CreativeResource{ResourceID: customerID, OrganizationID: customerOrg, Title: "customer", MediaType: "image", Prompt: "test", ImageMime: "image/png"}, []byte("customer-original"))
	if e != nil {
		t.Fatal(e)
	}
	for _, item := range []string{"customer-second", "customer-third"} {
		_, e = p.AppendCreativeResourceItem(ctx, customerID, "", domain.CreativeResourceItem{ItemID: item, ImageMime: "image/png", Label: item}, []byte(item))
		if e != nil {
			t.Fatal(e)
		}
	}
	if _, _, e = p.DeleteCreativeResourceItem(ctx, customerOrg, customerID, "customer-second"); e != nil {
		t.Fatal(e)
	}
	if _, e = p.SetCreativeResourceCover(ctx, customerOrg, customerID, "customer-third"); e != nil {
		t.Fatal(e)
	}
	selected, e := p.GetCreativeResourceImage(ctx, customerOrg, customerID)
	if e != nil {
		t.Fatal(e)
	}
	h2 := sha256.Sum256(selected.Data)
	if string(selected.Data) != "customer-third" || selected.SHA256 != hex.EncodeToString(h2[:]) {
		t.Fatal("legacy set-cover left a stale pointer")
	}

	knowledge, e := p.CreateCreativeResource(ctx, domain.CreativeResource{ResourceID: "review-no-image-knowledge", OrganizationID: org, Title: "knowledge", MediaType: "knowledge", Prompt: "text"}, nil)
	if e != nil {
		t.Fatal(e)
	}
	if len(knowledge.Items) != 0 || knowledge.ItemCount != 0 {
		t.Fatal("knowledge fabricated a base image")
	}
}
