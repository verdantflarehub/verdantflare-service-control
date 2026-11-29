package httpapi_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"
)

type heldSkillWriter struct {
	*httptest.ResponseRecorder
	entered  chan struct{}
	resume   chan struct{}
	deadline time.Time
	fail     bool
}

func (w *heldSkillWriter) SetWriteDeadline(deadline time.Time) error {
	w.deadline = deadline
	return nil
}

func (w *heldSkillWriter) Write(p []byte) (int, error) {
	close(w.entered)
	<-w.resume
	if w.fail {
		return 0, os.ErrDeadlineExceeded
	}
	return w.ResponseRecorder.Write(p)
}

func TestSkillByteHTTPResponseHoldsSharedMCPAdmission(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "delivered", true: "disconnected"}[fail], func(t *testing.T) {
			h := newSkillHarness(t)
			token := issueSkillToken(t, h.server)
			id := "0.1.0-response-lease"
			digest := h.publishToGitHub(id, syntheticSkillInput(t, id))
			args := map[string]any{"releaseId": id, "expectedArchiveSha256": digest}
			for _, tool := range []string{"skill_publish.register", "skill_publish.publish"} {
				if result := skillCall(t, h.server, token, tool, args); result.IsError {
					t.Fatal(string(result.Content))
				}
			}
			file := "/api/control/market/skill-releases/" + id + "/files/verdantflare-image.zip"
			w := &heldSkillWriter{ResponseRecorder: httptest.NewRecorder(), entered: make(chan struct{}), resume: make(chan struct{}), fail: fail}
			done := make(chan struct{})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go func() {
				defer close(done)
				h.server.Config.Handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, file, nil).WithContext(ctx))
			}()
			// Always unblock before server cleanup, even if an assertion fails.
			var resumeOnce sync.Once
			resume := func() { resumeOnce.Do(func() { close(w.resume); <-done }) }
			defer resume()
			select {
			case <-w.entered:
			case <-time.After(3 * time.Second):
				t.Fatal("download did not reach response write")
			}
			if until := time.Until(w.deadline); until < 50*time.Second || until > 55*time.Second {
				t.Fatalf("wrong skill write deadline: %s", until)
			}
			expectToolError(t, skillCall(t, h.server, token, "skill_publish.readiness", map[string]any{"releaseId": id}), 429, "skill_release_busy")
			expectStatus(t, request(t, h.server, http.MethodGet, file, nil), 429)
			expectStatus(t, request(t, h.server, http.MethodGet, "/api/control/market/skill-release", nil), 200)
			if result := skillCall(t, h.server, token, "skill_publish.list", map[string]any{}); result.IsError {
				t.Fatal("metadata blocked:", string(result.Content))
			}
			// Cancellation cannot grant another slot while the socket writer is
			// still holding bytes; its deadline/error must unwind the handler first.
			cancel()
			expectToolError(t, skillCall(t, h.server, token, "skill_publish.readiness", map[string]any{"releaseId": id}), 429, "skill_release_busy")
			if result := skillCall(t, h.server, token, "skill_publish.withdraw", map[string]any{"releaseId": id, "expectedArchiveSha256": digest, "reason": "test withdrawal"}); result.IsError {
				t.Fatal("withdrawal blocked by byte operation:", string(result.Content))
			}
			resume()
			// A fresh candidate's preflight succeeds after either delivery or a
			// write failure; a withdrawn one would bypass the byte gate entirely.
			next := "0.1.0-after-response"
			nextDigest := h.publishToGitHub(next, syntheticSkillInput(t, next))
			if result := skillCall(t, h.server, token, "skill_publish.register", map[string]any{"releaseId": next, "expectedArchiveSha256": nextDigest}); result.IsError {
				t.Fatal("write completion leaked lease:", string(result.Content))
			}
		})
	}
}

// A real socket uses a deliberately short default WriteTimeout. The byte route
// must override it; a recorder alone cannot prove net/http honors the override.
func TestSkillDownloadOverridesDefaultSocketDeadline(t *testing.T) {
	h := newSkillHarness(t)
	token := issueSkillToken(t, h.server)
	id := "0.1.0-socket-deadline"
	digest := h.publishToGitHub(id, syntheticSkillInput(t, id))
	for _, tool := range []string{"skill_publish.register", "skill_publish.publish"} {
		result := skillCall(t, h.server, token, tool, map[string]any{"releaseId": id, "expectedArchiveSha256": digest})
		if result.IsError {
			t.Fatal(string(result.Content))
		}
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.server.Config.Handler.ServeHTTP(&delayedSkillWriter{ResponseWriter: w}, r)
	}))
	server.Config.WriteTimeout = 50 * time.Millisecond
	server.Start()
	defer server.Close()
	res, err := server.Client().Get(server.URL + "/api/control/market/skill-releases/" + id + "/files/verdantflare-image.zip")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != 200 || sum(data) != res.Header.Get("X-Content-SHA256") {
		t.Fatalf("socket download failed: status=%d err=%v", res.StatusCode, err)
	}
}

type delayedSkillWriter struct{ http.ResponseWriter }

func (w *delayedSkillWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *delayedSkillWriter) Write(p []byte) (int, error) {
	time.Sleep(100 * time.Millisecond)
	return w.ResponseWriter.Write(p)
}
