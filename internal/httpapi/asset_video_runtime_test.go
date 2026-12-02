package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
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
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAssetRuntimeVideoUploadAndWithdrawal(t *testing.T) {
	if os.Getenv("CONTROL_ASSET_RUNTIME_TEST") != "1" {
		t.Skip("candidate runtime only")
	}
	raw := os.Getenv("CONTROL_TEST_DATABASE_URL")
	if !strings.Contains(raw, "_test") {
		t.Fatal("isolated DB required")
	}
	path := filepath.Join(t.TempDir(), "bounded.mp4")
	if out, e := exec.Command("/usr/bin/ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc=duration=1:size=64x64:rate=5", "-threads", "1", "-c:v", "libx264", "-pix_fmt", "yuv420p", path).CombinedOutput(); e != nil {
		t.Fatalf("fixture %v %s", e, out)
	}
	movie, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	// A valid MP4 free box reaches the real transport limit without downloading media.
	video := make([]byte, domain.AssetMaxBytes)
	copy(video, movie)
	binary.BigEndian.PutUint32(video[len(movie):], uint32(len(video)-len(movie)))
	copy(video[len(movie)+4:], "free")
	var imageData bytes.Buffer
	_ = png.Encode(&imageData, image.NewRGBA(image.Rect(0, 0, 2, 2)))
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
	svc := control.NewService(p, nil)
	token, e := svc.CreateMCPToken(ctx, subject, control.CreateMCPTokenInput{Name: "video fixture", Purpose: control.MCPTokenPurposeAsset, ExpiresInDays: 1})
	if e != nil {
		t.Fatal(e)
	}
	h := New(config.Config{DevLoginSubject: subject}, svc, slog.New(slog.NewTextHandler(io.Discard, nil)))
	a := domain.AssetActor{Subject: subject, TokenID: token.ID}
	draft, e := svc.AssetPublishing(ctx, a, "draft.create", domain.AssetCommand{RequestID: "video-fixture-draft", MediaType: "video", Title: "真实 MP4 隔离验收", Category: "video", SubjectCategory: "white_model", PublicationKind: "vf_original", RightsStatement: "CPU-generated fixture", Audience: "hub_members", PromptOrigin: "not_provided"})
	if e != nil {
		t.Fatal(e)
	}
	var response struct {
		Resource domain.CreativeResource `json:"resource"`
	}
	b, _ := json.Marshal(draft)
	_ = json.Unmarshal(b, &response)
	id := response.Resource.ResourceID
	revision := response.Resource.Revision
	for _, file := range []struct {
		role, mime string
		data       []byte
		bearer     bool
	}{{"video", "video/mp4", video, true}, {"cover", "image/png", imageData.Bytes(), false}} {
		sum := sha256.Sum256(file.data)
		v, e := svc.AssetPublishing(ctx, a, "upload.prepare", domain.AssetCommand{ResourceID: id, ExpectedRevision: revision, RequestID: "video-fixture-prepare-" + file.role, MediaRole: file.role, MIME: file.mime, SizeBytes: int64(len(file.data)), SHA256: hex.EncodeToString(sum[:])})
		if e != nil {
			t.Fatal(e)
		}
		var u domain.AssetUpload
		b, _ = json.Marshal(v)
		_ = json.Unmarshal(b, &u)
		req := httptest.NewRequest("PUT", "https://hub.example/api/control/asset-publishing/uploads/"+u.UploadID, bytes.NewReader(file.data))
		req.Header.Set("Content-Type", file.mime+"; charset=binary")
		if file.bearer {
			req.Header.Set("Authorization", "Bearer "+token.Secret)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("%s PUT HTTP%d %s", file.role, w.Code, w.Body.String())
		}
		v, e = svc.AssetPublishing(ctx, a, "item.add", domain.AssetCommand{ResourceID: id, ExpectedRevision: revision, RequestID: "video-fixture-attach-" + file.role, UploadID: u.UploadID})
		if e != nil {
			t.Fatal(e)
		}
		b, _ = json.Marshal(v)
		_ = json.Unmarshal(b, &response)
		revision = response.Resource.Revision
	}
	v, e := svc.AssetPublishing(ctx, a, "publish", domain.AssetCommand{ResourceID: id, ExpectedRevision: revision, RequestID: "video-fixture-publish"})
	if e != nil {
		t.Fatal(e)
	}
	b, _ = json.Marshal(v)
	_ = json.Unmarshal(b, &response)
	revision = response.Resource.Revision
	req := httptest.NewRequest("GET", "https://hub.example/api/control/resources/"+id+"/video", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	sum := sha256.Sum256(video)
	actual := sha256.Sum256(w.Body.Bytes())
	if w.Code != 200 || sum != actual || w.Header().Get("Cache-Control") != "private, no-cache" {
		t.Fatal("published video bytes/cache mismatch")
	}
	etag := w.Header().Get("ETag")
	if _, e = svc.AssetPublishing(ctx, a, "withdraw", domain.AssetCommand{ResourceID: id, ExpectedRevision: revision, RequestID: "video-fixture-withdraw", Reason: "isolated cleanup"}); e != nil {
		t.Fatal(e)
	}
	req = httptest.NewRequest("GET", "https://hub.example/api/control/resources/"+id+"/video", nil)
	req.Header.Set("If-None-Match", etag)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 404 {
		t.Fatalf("withdrawn video returned HTTP%d", w.Code)
	}
	t.Logf("real MP4 bytes=%d full_sha256=%s; bearer video PUT and session cover PUT verified; withdrawal conditional HTTP404", len(video), hex.EncodeToString(sum[:]))
}
