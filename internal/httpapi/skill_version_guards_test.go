package httpapi_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/verdantflarehub/verdantflare-service-control/internal/config"
	"github.com/verdantflarehub/verdantflare-service-control/internal/control"
	"github.com/verdantflarehub/verdantflare-service-control/internal/httpapi"
	"github.com/verdantflarehub/verdantflare-service-control/internal/store"
)

func TestDisabledSkillVersionContractKeepsLegacyReadMode(t *testing.T) {
	svc := control.NewService(store.NewMemorySkillCatalogDemo())
	server := httptest.NewServer(httpapi.New(config.Config{Environment: "test", DevLoginSubject: "00000000-0000-4000-8000-000000000001"}, svc, slog.New(slog.NewTextHandler(io.Discard, nil))))
	defer server.Close()
	response := request(t, server, http.MethodGet, "/api/control/market/skill-versions", nil)
	if response.StatusCode != 200 {
		t.Fatalf("pre-cutover legacy mode status %d", response.StatusCode)
	}
	var mode struct {
		VersioningState string `json:"versioningState"`
	}
	if err := json.NewDecoder(response.Body).Decode(&mode); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if mode.VersioningState != "legacy" {
		t.Fatal("disabled contract did not explicitly preserve legacy reads")
	}
	response = request(t, server, http.MethodGet, "/readyz/skill-version-contract", nil)
	response.Body.Close()
	if response.StatusCode != 503 {
		t.Fatal("disabled replica advertised v4 readiness")
	}
	response = request(t, server, http.MethodGet, "/api/control/ops/v2/skills/verdantflare-image/versions", nil)
	response.Body.Close()
	if response.StatusCode != 403 {
		t.Fatal("non-operator reached version metadata")
	}
}
