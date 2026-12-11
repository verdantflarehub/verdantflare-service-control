package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"github.com/verdantflarehub/verdantflare-service-control/internal/config"
	"github.com/verdantflarehub/verdantflare-service-control/internal/control"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"github.com/verdantflarehub/verdantflare-service-control/internal/store"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// An explicitly enabled disposable UI fixture; it never connects to a production database.
func TestAssetRuntimePreview(t *testing.T) {
	if os.Getenv("CONTROL_ASSET_PREVIEW") != "1" {
		t.Skip("interactive dev preview only")
	}
	raw, dir := os.Getenv("CONTROL_TEST_DATABASE_URL"), os.Getenv("CONTROL_ASSET_FRONTEND_DIR")
	if !strings.Contains(raw, "_test") || dir == "" {
		t.Fatal("disposable DB and built frontend required")
	}
	p, e := store.OpenPostgres(raw, 5, 2, time.Now())
	if e != nil {
		t.Fatal(e)
	}
	defer p.Close()
	subject := "00000000-0000-4000-8000-000000000001"
	if _, _, e = p.SetAssetOperator(context.Background(), subject, domain.AssetOfficialOrganization, true); e != nil {
		t.Fatal(e)
	}
	if _, _, e = p.GrantSkillOperator(context.Background(), subject, domain.AssetOfficialOrganization); e != nil {
		t.Fatal(e)
	}
	svc := control.NewService(p, nil)
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetMCPTokenEncryptionKey(base64.StdEncoding.EncodeToString(key)); err != nil {
		t.Fatal(err)
	}
	handler := New(config.Config{Environment: "test", DevLoginSubject: subject, AllowedOrigins: []string{"http://127.0.0.1:18090"}}, svc, slog.New(slog.NewTextHandler(io.Discard, nil)))
	mux := http.NewServeMux()
	mux.Handle("/api/control/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("X-Forwarded-Proto", "https")
		handler.ServeHTTP(w, r)
	}))
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = "/api/control/mcp"
		handler.ServeHTTP(w, r)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		name := filepath.Join(dir, strings.TrimPrefix(filepath.Clean("/"+r.URL.Path), "/"))
		if info, e := os.Stat(name); e == nil && !info.IsDir() {
			http.ServeFile(w, r, name)
			return
		}
		http.ServeFile(w, r, filepath.Join(dir, "index.html"))
	})
	server := &http.Server{Addr: "127.0.0.1:18090", Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- server.ListenAndServe() }()
	defer server.Close()
	t.Log("isolated source-bound preview ready")
	deadline := time.NewTimer(20 * time.Minute)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case e := <-errc:
			if e != http.ErrServerClosed {
				t.Fatal(e)
			}
			return
		case <-deadline.C:
			return
		case <-ticker.C:
			if _, e := os.Stat("/work/preview-done"); e == nil {
				return
			}
		}
	}
}
