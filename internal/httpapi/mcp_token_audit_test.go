package httpapi_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/verdantflarehub/verdantflare-service-control/internal/control"
	"github.com/verdantflarehub/verdantflare-service-control/internal/httpapi"
	"github.com/verdantflarehub/verdantflare-service-control/internal/store"
)

func TestMCPTokenLifecycleAudit(t *testing.T) {
	var logs bytes.Buffer
	svc := control.NewService(store.NewMemorySeeded(time.Now()))
	if err := svc.SetMCPTokenEncryptionKey(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32))); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(httpapi.New(testConfig(), svc, slog.New(slog.NewJSONHandler(&logs, nil))))
	defer server.Close()
	id, secret := issueMCPToken(t, server)
	path := "/api/control/settings/mcp-tokens/" + id
	for _, step := range []struct {
		method, path string
		body         any
		status       int
	}{
		{"POST", path + "/reveal", nil, http.StatusOK},
		{"PATCH", path, map[string]any{"name": "audit fixture", "scopes": []string{"app_publish"}, "expiresAt": time.Now().Add(time.Hour), "expectedRevision": 1}, http.StatusOK},
		{"DELETE", path, nil, http.StatusNoContent},
		{"POST", path + "/reveal", nil, http.StatusConflict},
	} {
		response := request(t, server, step.method, step.path, step.body)
		response.Body.Close()
		if response.StatusCode != step.status {
			t.Fatalf("%s returned %d", step.method, response.StatusCode)
		}
	}
	server.Close()
	if strings.Contains(logs.String(), secret) {
		t.Fatal("secret in HTTP logs")
	}
	got := []string{}
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		if event["msg"] != "mcp_token_audit" {
			continue
		}
		if event["token_id"] != id || event["subject"] != testConfig().DevLoginSubject || event["request_id"] == "" {
			t.Fatal("missing audit identity")
		}
		got = append(got, event["action"].(string)+"/"+event["result"].(string))
	}
	if strings.Join(got, ",") != "create/success,reveal/success,update/success,revoke/success,reveal/mcp_token_not_copyable" {
		t.Fatalf("unexpected audit events: %v", got)
	}
}
