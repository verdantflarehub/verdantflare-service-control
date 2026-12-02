package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/verdantflarehub/verdantflare-service-control/internal/assetmedia"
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
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

type pacedAssetReader struct{ r *bytes.Reader }

func (r *pacedAssetReader) Read(p []byte) (int, error) {
	if len(p) > 64<<10 {
		p = p[:64<<10]
	}
	time.Sleep(12 * time.Millisecond)
	return r.r.Read(p)
}
func TestAssetRuntimeUploadBudget(t *testing.T) {
	if os.Getenv("CONTROL_ASSET_RUNTIME_TEST") != "1" {
		t.Skip("candidate runtime only")
	}
	raw := os.Getenv("CONTROL_TEST_DATABASE_URL")
	if !strings.Contains(raw, "_test") {
		t.Fatal("isolated database required")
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
	svc := control.NewService(p, nil)
	token, e := svc.CreateMCPToken(ctx, subject, control.CreateMCPTokenInput{Name: "runtime budget test", Purpose: control.MCPTokenPurposeAsset, ExpiresInDays: 1})
	if e != nil {
		t.Fatal(e)
	}
	server := httptest.NewUnstartedServer(New(config.Config{DevLoginSubject: subject}, svc, slog.New(slog.NewTextHandler(io.Discard, nil))))
	server.Config.ReadTimeout = 10 * time.Second
	server.Config.WriteTimeout = 15 * time.Second
	server.Start()
	defer server.Close()
	var pngbuf bytes.Buffer
	_ = png.Encode(&pngbuf, image.NewRGBA(image.Rect(0, 0, 2, 2)))
	data := make([]byte, domain.AssetMaxBytes)
	copy(data, pngbuf.Bytes())
	if _, e = rand.Read(data[pngbuf.Len():]); e != nil {
		t.Fatal(e)
	}
	hash := sha256.Sum256(data)
	actor := domain.AssetActor{Subject: subject, TokenID: token.ID}
	draft, e := svc.AssetPublishing(ctx, actor, "draft.create", domain.AssetCommand{RequestID: "budget-draft", MediaType: "image", Title: "runtime budget", Category: "image", SubjectCategory: "beauty", PublicationKind: "vf_original", RightsStatement: "generated isolated test", Audience: "vf_org", PromptOrigin: "not_provided"})
	if e != nil {
		t.Fatal(e)
	}
	var created struct {
		Resource domain.CreativeResource `json:"resource"`
	}
	b, _ := json.Marshal(draft)
	_ = json.Unmarshal(b, &created)
	prepared, e := svc.AssetPublishing(ctx, actor, "upload.prepare", domain.AssetCommand{ResourceID: created.Resource.ResourceID, ExpectedRevision: 1, RequestID: "budget-upload", MediaRole: "cover", MIME: "image/png", SizeBytes: int64(len(data)), SHA256: hex.EncodeToString(hash[:])})
	if e != nil {
		t.Fatal(e)
	}
	var upload domain.AssetUpload
	b, _ = json.Marshal(prepared)
	_ = json.Unmarshal(b, &upload)
	done := make(chan error, 1)
	started := time.Now()
	go func() {
		req, _ := http.NewRequest("PUT", server.URL+"/api/control/asset-publishing/uploads/"+upload.UploadID, &pacedAssetReader{bytes.NewReader(data)})
		req.ContentLength = int64(len(data))
		req.Header.Set("Authorization", "Bearer "+token.Secret)
		req.Header.Set("Content-Type", "image/png")
		req.Header.Set("X-Forwarded-Proto", "https")
		client := http.Client{Timeout: 90 * time.Second}
		r, e := client.Do(req)
		if e == nil {
			defer r.Body.Close()
			if r.StatusCode != 200 {
				body, _ := io.ReadAll(r.Body)
				e = fmt.Errorf("upload HTTP%d %s", r.StatusCode, body)
			}
		}
		done <- e
	}()
	maxLatency := time.Duration(0)
	client := http.Client{Timeout: 3 * time.Second}
	for i := 0; i < 20; i++ {
		start := time.Now()
		r, e := client.Get(server.URL + "/api/control/context")
		if e != nil {
			t.Fatal("ordinary API stalled:", e)
		}
		_, _ = io.Copy(io.Discard, r.Body)
		r.Body.Close()
		if r.StatusCode != 200 {
			t.Fatalf("ordinary API HTTP%d", r.StatusCode)
		}
		latency := time.Since(start)
		if latency > maxLatency {
			maxLatency = latency
		}
		time.Sleep(100 * time.Millisecond)
	}
	if e = <-done; e != nil {
		t.Fatal(e)
	}
	if time.Since(started) < 10*time.Second {
		t.Fatal("fixture did not exercise the default 10s read budget")
	}
	// Image decoding reaches the accepted maximum before any larger dimensions are refused.
	var pixels bytes.Buffer
	_ = png.Encode(&pixels, image.NewRGBA(image.Rect(0, 0, 8000, 4000)))
	sum := sha256.Sum256(pixels.Bytes())
	if _, e = assetmedia.Verify(ctx, bytes.NewReader(pixels.Bytes()), "image/png", int64(pixels.Len()), hex.EncodeToString(sum[:])); e != nil {
		t.Fatal(e)
	}
	peak := int64(0)
	for _, path := range []string{"/sys/fs/cgroup/memory.peak", "/sys/fs/cgroup/memory/memory.max_usage_in_bytes"} {
		if b, e := os.ReadFile(path); e == nil {
			peak, _ = strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
			break
		}
	}
	if peak <= 0 {
		t.Fatal("cgroup memory peak unavailable")
	}
	if peak >= 1<<30 {
		t.Fatalf("1GiB budget exceeded: %d", peak)
	}
	t.Logf("max_file_bytes=%d upload_seconds=%.2f ordinary_api_max_ms=%.2f cgroup_peak_bytes=%d", len(data), time.Since(started).Seconds(), float64(maxLatency)/float64(time.Millisecond), peak)
}
