package httpapi

import (
	"net/http/httptest"
	"testing"

	"github.com/verdantflarehub/verdantflare-service-control/internal/config"
)

func TestSkillWriteGuardAllowsConfiguredHubAndNonBrowserJSON(t *testing.T) {
	s := Server{config: config.Config{AllowedOrigins: []string{"https://hub.example.test"}}}
	for _, origin := range []string{"", "https://hub.example.test"} {
		r := httptest.NewRequest("POST", "/", nil)
		r.Header.Set("Content-Type", "application/json; charset=utf-8")
		r.Header.Set("Origin", origin)
		if err := s.checkSkillWriteRequest(r); err != nil {
			t.Fatalf("origin=%q: %v", origin, err)
		}
	}
}
