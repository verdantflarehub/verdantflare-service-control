package httpapi

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"github.com/verdantflarehub/verdantflare-service-control/internal/control"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"github.com/verdantflarehub/verdantflare-service-control/internal/store"
	"image"
	"image/png"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAssetRuntimeAssistantMTLSCompatibility(t *testing.T) {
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
	ca, key, caPEM, _ := assetTestCert(t, nil, nil, true, "")
	_, _, certPEM, keyPEM := assetTestCert(t, ca, key, false, "spiffe://validation/assistant")
	_, _, serverPEM, serverKeyPEM := assetTestCert(t, ca, key, false, "")
	pair, e := tls.X509KeyPair(certPEM, keyPEM)
	if e != nil {
		t.Fatal(e)
	}
	serverPair, e := tls.X509KeyPair(serverPEM, serverKeyPEM)
	if e != nil {
		t.Fatal(e)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caPEM)
	var pngData bytes.Buffer
	_ = png.Encode(&pngData, image.NewRGBA(image.Rect(0, 0, 2, 2)))
	image64 := base64.StdEncoding.EncodeToString(pngData.Bytes())
	path := filepath.Join(t.TempDir(), "assistant-fixture.mp4")
	if b, e := exec.Command("/usr/bin/ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc=duration=1:size=64x64:rate=5", "-threads", "1", "-c:v", "libx264", "-pix_fmt", "yuv420p", path).CombinedOutput(); e != nil {
		t.Fatalf("fixture %v %s", e, b)
	}
	video, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	for _, enabled := range []bool{false, true} {
		name := "legacy"
		if enabled {
			name = "adapter"
		}
		t.Run(name, func(t *testing.T) {
			h, e := NewAssistantIdentityHandler(p, "spiffe://validation/assistant", AssistantAssetOptions{Enabled: enabled, Service: control.NewService(p, nil), ServiceURI: "spiffe://validation/assistant", Organizations: []string{domain.AssetOfficialOrganization}})
			if e != nil {
				t.Fatal(e)
			}
			server := httptest.NewUnstartedServer(h)
			server.TLS = &tls.Config{Certificates: []tls.Certificate{serverPair}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool, MinVersion: tls.VersionTLS13}
			server.StartTLS()
			defer server.Close()
			client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS13}}, Timeout: 30 * time.Second}
			call := func(method, path string, body any, want int) []byte {
				t.Helper()
				b, _ := json.Marshal(body)
				req, _ := http.NewRequest(method, server.URL+path, bytes.NewReader(b))
				r, e := client.Do(req)
				if e != nil {
					t.Fatal(e)
				}
				defer r.Body.Close()
				out, _ := io.ReadAll(r.Body)
				if r.StatusCode != want {
					t.Fatalf("%s %s HTTP%d want%d %s", method, path, r.StatusCode, want, out)
				}
				return out
			}
			for _, media := range []string{"image", "video"} {
				id := "assistant-tls-" + name + "-" + media
				payload := map[string]any{"resource_id": id, "organization_id": domain.AssetOfficialOrganization, "title": "TLS regression", "category": media, "media_type": media, "prompt": "隔离测试", "image_mime": "image/png", "image_base64": image64, "engine": "author", "model_name": "test", "aspect_ratio": "1:1", "resolution": "2x2"}
				if media == "video" {
					for _, invalid := range []string{"", "invalid base64!", base64.StdEncoding.EncodeToString([]byte("not a video"))} {
						payload["video_base64"] = invalid
						call("POST", "/internal/assistant/resources", payload, http.StatusBadRequest)
						if _, err := p.GetCreativeResource(context.Background(), domain.AssetOfficialOrganization, id); err == nil {
							t.Fatal("failed video request created a visible resource")
						}
					}
					payload["video_base64"] = base64.StdEncoding.EncodeToString(video)
					payload["video_mime"] = "video/mp4"
				}
				call("POST", "/internal/assistant/resources", payload, 201)
				r, e := p.GetCreativeResource(context.Background(), domain.AssetOfficialOrganization, id)
				if e != nil || r.PromptOrigin != "extracted" {
					t.Fatalf("create defaults %v %+v", e, r)
				}
				if media == "video" {
					v, e := p.GetCreativeResourceVideo(context.Background(), domain.AssetOfficialOrganization, id)
					if e != nil || !bytes.Equal(v.Data, video) {
						t.Fatal("video bytes lost", e)
					}
				}
				item := "tls-" + name + "-" + media
				appendPayload := map[string]any{"item_id": item, "label": "extra", "image_mime": "image/png", "image_base64": image64, "engine": "test", "post_kind": "edit"}
				url := "/internal/assistant/resources/" + id + "/items"
				call("POST", url, appendPayload, 201)
				if enabled {
					call("POST", url, appendPayload, 201)
					appendPayload["label"] = "different intent"
					call("POST", url, appendPayload, 409)
				}
				call("DELETE", url+"/"+item, nil, 200)
				call("POST", "/internal/assistant/resources/"+id+"/withdraw", nil, 200)
			}
			if enabled {
				bad := map[string]any{"resource_id": "tls-bad-video", "title": "bad", "category": "video", "media_type": "video", "prompt": "test", "image_mime": "image/png", "image_base64": image64, "video_base64": base64.StdEncoding.EncodeToString([]byte("bad"))}
				call("POST", "/internal/assistant/resources", bad, 400)
				if _, e := p.GetCreativeResource(context.Background(), domain.AssetOfficialOrganization, "tls-bad-video"); e == nil {
					t.Fatal("failed video left orphan")
				}

				if _, e := p.CreateCreativeResource(context.Background(), domain.CreativeResource{ResourceID: "tls-other-owner", OrganizationID: "other-customer", Title: "owned elsewhere", MediaType: "image", Prompt: "test", ImageMime: "image/png"}, pngData.Bytes()); e != nil {
					t.Fatal(e)
				}
				call("POST", "/internal/assistant/resources/tls-other-owner/items", map[string]any{"item_id": "cross-item", "image_base64": image64, "organization_id": domain.AssetOfficialOrganization}, 403)
				call("DELETE", "/internal/assistant/resources/tls-other-owner/items/base", nil, 403)
				call("POST", "/internal/assistant/resources/tls-other-owner/withdraw", nil, 403)
				bad["resource_id"] = "tls-foreign"
				bad["organization_id"] = "untrusted-org"
				call("POST", "/internal/assistant/resources", bad, 403)
			}
		})
	}
}

func assetTestCert(t *testing.T, issuer *x509.Certificate, issuerKey *ecdsa.PrivateKey, isCA bool, identity string) (*x509.Certificate, *ecdsa.PrivateKey, []byte, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "assistant-test-" + serial.Text(16)}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour),
		BasicConstraintsValid: true, IsCA: isCA, KeyUsage: x509.KeyUsageDigitalSignature}
	if isCA {
		template.KeyUsage |= x509.KeyUsageCertSign
		issuer, issuerKey = template, key
	} else if identity != "" {
		uri, e := url.Parse(identity)
		if e != nil {
			t.Fatal(e)
		}
		template.URIs = []*url.URL{uri}
		template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	} else {
		template.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
		template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, issuer, &key.PublicKey, issuerKey)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return cert, key, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
}
