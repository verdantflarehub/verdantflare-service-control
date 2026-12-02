package httpapi

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"github.com/verdantflarehub/verdantflare-service-control/internal/store"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func TestAssetPostgresLegacyAssistantRoutes(t *testing.T) {
	raw := os.Getenv("CONTROL_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("isolated DB required")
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
	uri, _ := url.Parse("spiffe://validation/assistant")
	cert := &x509.Certificate{URIs: []*url.URL{uri}}
	h, e := NewAssistantIdentityHandler(p, uri.String())
	if e != nil {
		t.Fatal(e)
	}
	var imageBuf bytes.Buffer
	_ = png.Encode(&imageBuf, image.NewRGBA(image.Rect(0, 0, 2, 2)))
	b64 := base64.StdEncoding.EncodeToString(imageBuf.Bytes())
	call := func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest(method, path, bytes.NewReader(raw))
		r.TLS = &tls.ConnectionState{Version: tls.VersionTLS13, PeerCertificates: []*x509.Certificate{cert}, VerifiedChains: [][]*x509.Certificate{{cert}}}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code >= 400 {
			t.Fatalf("legacy %s %s HTTP%d: %s", method, path, w.Code, w.Body.String())
		}
		return w
	}
	root := "/internal/assistant/resources"
	id := "assistant-default-path-fixture"
	created := call("POST", root, map[string]any{"resource_id": id, "title": "旧 Assistant 测试", "category": "image", "prompt": "真实旧字段测试", "image_mime": "image/png", "image_base64": b64})
	var result map[string]any
	_ = json.Unmarshal(created.Body.Bytes(), &result)
	if result["resource_id"] != id || result["viewer_url"] == "" {
		t.Fatal("legacy success shape changed")
	}
	call("POST", root+"/"+id+"/items", map[string]any{"item_id": "legacy-extra-image", "label": "追加", "image_mime": "image/png", "image_base64": b64})
	call("DELETE", root+"/"+id+"/items/legacy-extra-image", nil)
	call("POST", root+"/"+id+"/withdraw", nil)
	if _, e = p.GetCreativeResource(context.Background(), "org_verdantflare", id); e == nil {
		t.Fatal("withdrawn legacy asset visible to customer")
	}
	// The original client may repeat withdrawal; it must still get its normal response.
	call(http.MethodPost, root+"/"+id+"/withdraw", nil)
}
