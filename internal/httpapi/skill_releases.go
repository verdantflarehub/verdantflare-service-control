package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/verdantflarehub/verdantflare-service-control/internal/control"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

// Releases are registered only through the skill publishing MCP; the page
// lists, inspects, publishes and withdraws them through the same services.
func (s *Server) listSkillReleases(w http.ResponseWriter, r *http.Request) {
	subject, ok := s.subject(w, r)
	if !ok {
		return
	}
	list, err := s.service.ListManagedSkillReleases(r.Context(), subject)
	w.Header().Set("Cache-Control", "private, no-store")
	s.respond(w, r, list, err, http.StatusOK)
}

func (s *Server) getSkillRelease(w http.ResponseWriter, r *http.Request) {
	r, finish := s.skillByteResponse(w, r)
	defer finish()
	subject, ok := s.subject(w, r)
	if !ok {
		return
	}
	detail, err := s.service.SkillReleaseDetailFor(r.Context(), subject, r.PathValue("releaseID"))
	w.Header().Set("Cache-Control", "private, no-store")
	s.respond(w, r, detail, err, http.StatusOK)
}

type skillReleaseChange struct {
	ExpectedArchiveSHA256 string `json:"expectedArchiveSha256"`
	Reason                string `json:"reason"`
}

// Shared by catalog edits and publication: neither may accept simple cross-origin forms.
func (s *Server) checkSkillWriteRequest(r *http.Request) error {
	media, _, mediaErr := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaErr != nil || media != "application/json" {
		return domain.NewError(415, "skill_release_json_required", "请提交 JSON 请求")
	}
	if origin := r.Header.Get("Origin"); origin != "" && !slices.Contains(s.config.AllowedOrigins, origin) {
		return domain.NewError(403, "skill_release_origin_forbidden", "请求来源不被允许")
	}
	return nil
}

func (s *Server) readSkillReleaseChange(r *http.Request) (skillReleaseChange, error) {
	var change skillReleaseChange
	if err := s.checkSkillWriteRequest(r); err != nil {
		return change, err
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 4097))
	if err != nil || len(body) > 4096 {
		return change, domain.NewError(400, "INVALID_REQUEST", "请求体无效")
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return change, domain.NewError(400, "INVALID_REQUEST", "请求体须为非空 JSON 对象")
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&change); err != nil || bytes.Equal(bytes.TrimSpace(body), []byte("null")) {
		return change, domain.NewError(400, "INVALID_REQUEST", "请求体须为 JSON 对象")
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return change, domain.NewError(400, "INVALID_REQUEST", "请求体只允许一个 JSON 对象")
	}
	return change, nil
}

func (s *Server) publishSkillRelease(w http.ResponseWriter, r *http.Request) {
	r, finish := s.skillByteResponse(w, r)
	defer finish()
	subject, ok := s.subject(w, r)
	if !ok {
		return
	}
	change, err := s.readSkillReleaseChange(r)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	release, err := s.service.PublishSkillRelease(r.Context(), control.SkillActor{Subject: subject}, r.PathValue("releaseID"), change.ExpectedArchiveSHA256)
	w.Header().Set("Cache-Control", "private, no-store")
	s.respond(w, r, release, err, http.StatusOK)
}

func (s *Server) withdrawSkillRelease(w http.ResponseWriter, r *http.Request) {
	subject, ok := s.subject(w, r)
	if !ok {
		return
	}
	change, err := s.readSkillReleaseChange(r)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	release, err := s.service.WithdrawSkillRelease(r.Context(), control.SkillActor{Subject: subject}, r.PathValue("releaseID"), change.ExpectedArchiveSHA256, change.Reason)
	w.Header().Set("Cache-Control", "private, no-store")
	s.respond(w, r, release, err, http.StatusOK)
}

func (s *Server) currentSkillRelease(w http.ResponseWriter, r *http.Request) {
	subject, ok := s.subject(w, r)
	if !ok {
		return
	}
	view, err := s.service.CurrentSkillRelease(r.Context(), subject)
	w.Header().Set("Cache-Control", "private, no-store")
	s.respond(w, r, view, err, http.StatusOK)
}

func (s *Server) downloadSkillReleaseFile(w http.ResponseWriter, r *http.Request) {
	r, finish := s.skillByteResponse(w, r)
	defer finish()
	subject, ok := s.subject(w, r)
	if !ok {
		return
	}
	if r.Header.Get("Range") != "" {
		s.writeError(w, r, domain.NewError(416, "range_not_supported", "技能文件不支持分段下载"))
		return
	}
	releaseID, name := r.PathValue("releaseID"), r.PathValue("name")
	file, err := s.service.DownloadSkillReleaseFile(r.Context(), subject, releaseID, name)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	contentType := "application/zip"
	switch file.Kind {
	case "guide":
		contentType = "text/markdown; charset=utf-8"
	case "manifest":
		contentType = "application/json"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.FormatInt(file.Size, 10))
	w.Header().Set("Content-Disposition", `attachment; filename="`+file.Name+`"`)
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-VF-Skill-Release", releaseID)
	w.Header().Set("X-Content-SHA256", file.SHA256)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(file.Data)
}

// Extend only byte-heavy skill responses past the default 15 s write timeout.
// The shared service scope acquires only after authorization, and is released
// after the final write (also on errors/disconnects), never before it.
func (s *Server) skillByteResponse(w http.ResponseWriter, r *http.Request) (*http.Request, func()) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(control.SkillByteOperationTimeout))
	ctx, finish := s.service.WithSkillByteResponse(r.Context())
	return r.WithContext(ctx), finish
}
