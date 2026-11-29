package httpapi_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestSkillReleasePageRejectsUnsafeWrites(t *testing.T) {
	h := newSkillHarness(t)
	token := issueSkillToken(t, h.server)
	id := "0.4.0-write-test"
	digest := h.publishToGitHub(id, syntheticSkillInput(t, id))
	if result := skillCall(t, h.server, token, "skill_publish.register", map[string]any{"releaseId": id, "expectedArchiveSha256": digest}); result.IsError {
		t.Fatal(string(result.Content))
	}
	body := `{"expectedArchiveSha256":"` + digest + `"}`
	for _, tc := range []struct {
		name, contentType, origin, body string
		status                          int
	}{
		{"form", "application/x-www-form-urlencoded", "", body, 415},
		{"plain", "text/plain", "", body, 415},
		{"unknown origin", "application/json", "https://attacker.invalid", body, 403},
		{"null origin", "application/json", "null", body, 403},
		{"empty", "application/json", "", "", 400},
		{"null", "application/json", "", "null", 400},
		{"second JSON", "application/json", "", body + `{}`, 400},
		{"trailing garbage", "application/json", "", body + `x`, 400},
		{"missing digest", "application/json", "", `{}`, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodPost, h.server.URL+"/api/control/ops/v2/skill-releases/"+id+"/publish", strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", tc.contentType)
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			expectStatus(t, res, tc.status)
			stored, err := h.repository.GetSkillRelease(context.Background(), id)
			if err != nil || stored.Status != "candidate" {
				t.Fatalf("unsafe write mutated candidate: %+v %v", stored, err)
			}
		})
	}
	path := "/api/control/ops/v2/skill-releases/" + id
	expectStatus(t, request(t, h.server, http.MethodPost, path+"/publish", map[string]string{"expectedArchiveSha256": digest}), 200)
	expectStatus(t, request(t, h.server, http.MethodPost, path+"/withdraw", map[string]string{"expectedArchiveSha256": digest}), 400)
	expectStatus(t, request(t, h.server, http.MethodPost, path+"/withdraw", map[string]string{"expectedArchiveSha256": digest, "reason": "测试完成"}), 200)
}

func TestSkillCatalogEditsUseTheSameBrowserGuard(t *testing.T) {
	h := newSkillHarness(t)
	for _, route := range []struct{ method, path string }{
		{http.MethodPost, "/api/control/ops/v2/skills"},
		{http.MethodPatch, "/api/control/ops/v2/skills/verdantflare-artifact"},
	} {
		for _, headers := range []struct {
			media, origin string
			status        int
		}{
			{"text/plain", "", 415},
			{"application/json", "https://attacker.invalid", 403},
		} {
			req, err := http.NewRequest(route.method, h.server.URL+route.path, strings.NewReader(`{"name":"not accepted"}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", headers.media)
			req.Header.Set("Origin", headers.origin)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			expectStatus(t, res, headers.status)
		}
	}
}
