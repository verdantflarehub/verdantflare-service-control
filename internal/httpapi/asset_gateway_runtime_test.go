//go:build linux

package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/verdantflarehub/verdantflare-service-control/internal/config"
	"github.com/verdantflarehub/verdantflare-service-control/internal/control"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"github.com/verdantflarehub/verdantflare-service-control/internal/store"
	"image"
	"image/png"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type assetCountingBody struct {
	io.ReadCloser
	n int64
}

func (b *assetCountingBody) Read(p []byte) (int, error) {
	n, e := b.ReadCloser.Read(p)
	b.n += int64(n)
	return n, e
}

func TestAssetRuntimeNginxUploadPaths(t *testing.T) {
	if os.Getenv("CONTROL_ASSET_NGINX_TEST") != "1" {
		t.Skip("isolated gateway fixture required")
	}
	raw := os.Getenv("CONTROL_TEST_DATABASE_URL")
	if !strings.Contains(raw, "_test") {
		t.Fatal("isolated database required")
	}
	snippet, e := os.ReadFile(os.Getenv("CONTROL_ASSET_NGINX_CONFIG"))
	if e != nil {
		t.Fatal(e)
	}
	confHash := sha256.Sum256(snippet)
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
	token, e := svc.CreateMCPToken(ctx, subject, control.CreateMCPTokenInput{Name: "gateway fixture", Purpose: control.MCPTokenPurposeAsset, ExpiresInDays: 1})
	if e != nil {
		t.Fatal(e)
	}
	handler := New(config.Config{TrustAuthHeaders: true}, svc, slog.New(slog.NewTextHandler(io.Discard, nil)))
	var mu sync.Mutex
	received := map[string]int64{}
	subjects := map[string]string{}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b := &assetCountingBody{ReadCloser: r.Body}
		r.Body = b
		handler.ServeHTTP(w, r)
		mu.Lock()
		received[r.URL.Path] = b.n
		subjects[r.URL.Path] = r.Header.Get("X-VF-Login-Subject")
		mu.Unlock()
	}))
	defer api.Close()
	auth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "vf_session=validation" {
			w.WriteHeader(401)
			return
		}
		w.Header().Set("X-VF-Login-Subject", subject)
		w.WriteHeader(200)
	}))
	defer auth.Close()
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "index.html"), []byte("isolated gateway"), 0600)
	listener, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	address := listener.Addr().String()
	_ = listener.Close()
	replacements := []string{"http://verdantflare-service-control.verdantflare.svc.cluster.local:8080", api.URL, "http://verdantflare-login-api.verdantflare.svc.cluster.local:8088", auth.URL, "listen 8087;", "listen " + address + ";", "root /usr/share/nginx/html;", "root " + dir + ";"}
	for i := 0; i < len(replacements); i += 2 {
		if !strings.Contains(string(snippet), replacements[i]) {
			t.Fatalf("gateway configuration drift: missing %s", replacements[i])
		}
	}
	snippet = []byte(strings.NewReplacer(replacements...).Replace(string(snippet)))
	prefix := "daemon off;\npid " + dir + "/nginx.pid;\nerror_log stderr warn;\nevents {}\nhttp {\nlog_format evidence '$request_uri in=$request_length body=$http_content_length status=$status';\naccess_log " + dir + "/access.log evidence;\n"
	for _, name := range []string{"client_body", "proxy", "fastcgi", "uwsgi", "scgi"} {
		prefix += name + "_temp_path " + dir + "/" + name + ";\n"
	}
	conf := filepath.Join(dir, "nginx.conf")
	_ = os.WriteFile(conf, []byte(prefix+string(snippet)+"\n}\n"), 0600)
	stderr, e := os.Create(filepath.Join(dir, "stderr.log"))
	if e != nil {
		t.Fatal(e)
	}
	defer stderr.Close()
	readStderr := func() string { b, _ := os.ReadFile(stderr.Name()); return string(b) }
	cmd := exec.Command("/work/nginx/lib/ld-musl-x86_64.so.1", "--library-path", "/work/nginx/lib", "/work/nginx/bin/nginx", "-p", dir, "-c", conf)
	if binary, err := exec.LookPath("nginx"); err == nil {
		cmd = exec.Command(binary, "-p", dir, "-c", conf)
	}
	cmd.Stdout = stderr
	cmd.Stderr = stderr
	cmd.WaitDelay = 2 * time.Second
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if e = cmd.Start(); e != nil {
		t.Fatal(e)
	}
	defer func() {
		_ = cmd.Process.Signal(syscall.SIGQUIT)
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case <-done:
		case <-time.After(4 * time.Second):
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			<-done
		}
	}()
	client := http.Client{Timeout: 60 * time.Second}
	defer client.CloseIdleConnections()
	ready := false
	for i := 0; i < 40; i++ {
		r, e := client.Post("http://"+address+"/mcp", "application/json", nil)
		if e == nil {
			r.Body.Close()
			if r.StatusCode == http.StatusUnauthorized {
				ready = true
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !ready {
		t.Fatalf("nginx startup: %s", readStderr())
	}
	actor := domain.AssetActor{Subject: subject}
	draft, e := svc.AssetPublishing(ctx, actor, "draft.create", domain.AssetCommand{RequestID: "nginx-draft", MediaType: "image", Title: "gateway", PublicationKind: "vf_original", RightsStatement: "isolated CPU fixture"})
	if e != nil {
		t.Fatal(e)
	}
	var created struct {
		Resource domain.CreativeResource `json:"resource"`
	}
	b, _ := json.Marshal(draft)
	_ = json.Unmarshal(b, &created)
	var pngData bytes.Buffer
	_ = png.Encode(&pngData, image.NewRGBA(image.Rect(0, 0, 2, 2)))
	data := make([]byte, domain.AssetMaxBytes)
	copy(data, pngData.Bytes())
	sum := sha256.Sum256(data)
	for _, bearer := range []bool{false, true} {
		lane := "session"
		actor.TokenID = ""
		if bearer {
			lane = "bearer"
			actor.TokenID = token.ID
		}
		args := domain.AssetCommand{ResourceID: created.Resource.ResourceID, ExpectedRevision: 1, RequestID: "nginx-prepare-" + lane, MediaRole: "cover", MIME: "image/png", SizeBytes: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}
		var upload domain.AssetUpload
		if bearer {
			body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "asset_publish.upload.prepare", "arguments": args}})
			if err != nil {
				t.Fatal(err)
			}
			req, err := http.NewRequest("POST", "http://"+address+"/mcp", bytes.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+token.Secret)
			req.Header.Set("Content-Type", "application/json")
			res, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			var rpc struct {
				Result struct {
					Upload domain.AssetUpload `json:"structuredContent"`
				}
			}
			err = json.NewDecoder(res.Body).Decode(&rpc)
			res.Body.Close()
			upload = rpc.Result.Upload
			if err != nil || res.StatusCode != 200 || upload.UploadID == "" || upload.UploadURL != "/asset-publishing/uploads/"+upload.UploadID {
				t.Fatalf("unexpected MCP upload handle: HTTP %d, decode %v", res.StatusCode, err)
			}
		} else {
			v, err := svc.AssetPublishing(ctx, actor, "upload.prepare", args)
			if err != nil {
				t.Fatal(err)
			}
			b, _ = json.Marshal(v)
			if err = json.Unmarshal(b, &upload); err != nil {
				t.Fatal(err)
			}
		}
		req, _ := http.NewRequest("PUT", "http://"+address+upload.UploadURL, bytes.NewReader(data))
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set("Content-Type", "image/png")
		req.Header.Set("X-VF-Login-Subject", "spoofed-subject")
		if bearer {
			req.Header.Set("Authorization", "Bearer "+token.Secret)
			req.Header.Set("Cookie", "vf_session=invalid")
		} else {
			req.Header.Set("Cookie", "vf_session=validation")
			req.Header.Set("Authorization", "Bearer invalid-must-be-cleared")
		}
		r, e := client.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		out, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode != 200 {
			t.Fatalf("%s gateway HTTP%d %s, nginx=%s", lane, r.StatusCode, out, readStderr())
		}
		status, e := svc.AssetPublishing(ctx, actor, "upload.status", domain.AssetCommand{ResourceID: created.Resource.ResourceID, UploadID: upload.UploadID})
		if e != nil {
			t.Fatal(e)
		}
		b, _ = json.Marshal(status)
		_ = json.Unmarshal(b, &upload)
		if upload.Status != "verified" || upload.SHA256 != hex.EncodeToString(sum[:]) {
			t.Fatal("gateway lost or changed upload bytes")
		}
		backendPath := "/api/control/asset-publishing/uploads/" + upload.UploadID
		mu.Lock()
		n, gotSubject := received[backendPath], subjects[backendPath]
		mu.Unlock()
		if n != int64(len(data)) {
			t.Fatal("Control received wrong byte count", n)
		}
		if !bearer && gotSubject != subject || bearer && gotSubject != "" {
			t.Fatal("gateway identity/header separation failed")
		}
		t.Logf("%s bytes_in_control=%d sha256=%s verified", lane, n, hex.EncodeToString(sum[:]))
	}
	req, _ := http.NewRequest("POST", "http://"+address+"/api/control/context", bytes.NewReader(make([]byte, 3<<20)))
	req.Header.Set("Cookie", "vf_session=validation")
	r, e := client.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	r.Body.Close()
	if r.StatusCode != 413 {
		t.Fatalf("generic 2MiB limit widened: %d", r.StatusCode)
	}
	logs, e := os.ReadFile(filepath.Join(dir, "access.log"))
	if e != nil {
		t.Fatal(e)
	}
	if strings.Count(string(logs), fmt.Sprintf("body=%d status=200", len(data))) != 2 {
		t.Fatalf("gateway ingress evidence mismatch: %s", logs)
	}
	t.Logf("Hub nginx.conf sha256=%s; actual session auth_request and bearer PUT both reach real Control; generic JSON remains 2MiB; access=%s", hex.EncodeToString(confHash[:]), logs)
}
