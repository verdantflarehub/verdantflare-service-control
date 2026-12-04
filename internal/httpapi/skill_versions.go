package httpapi

import (
	"mime"
	"net/http"
	"strconv"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

func (s *Server) skillVersionContract(w http.ResponseWriter, r *http.Request) {
	state, err := s.service.SkillVersionContract(r.Context())
	if err != nil {
		http.Error(w, "skill version contract unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"contract": "vf-skill-versions/v1", "state": state})
}

func (s *Server) skillVersionSummaries(w http.ResponseWriter, r *http.Request) {
	subject, ok := s.subject(w, r)
	if !ok {
		return
	}
	result, err := s.service.SkillVersionSummaries(r.Context(), subject)
	w.Header().Set("Cache-Control", "private, no-store")
	s.respond(w, r, result, err, http.StatusOK)
}

func (s *Server) memberSkillVersions(w http.ResponseWriter, r *http.Request) {
	s.skillVersions(w, r, false)
}
func (s *Server) managedSkillVersions(w http.ResponseWriter, r *http.Request) {
	s.skillVersions(w, r, true)
}
func (s *Server) skillVersions(w http.ResponseWriter, r *http.Request, managed bool) {
	subject, ok := s.subject(w, r)
	if !ok {
		return
	}
	result, err := s.service.SkillVersions(r.Context(), subject, r.PathValue("entryID"), managed)
	w.Header().Set("Cache-Control", "private, no-store")
	s.respond(w, r, result, err, http.StatusOK)
}

func (s *Server) skillVersionInstallPlan(w http.ResponseWriter, r *http.Request) {
	subject, ok := s.subject(w, r)
	if !ok {
		return
	}
	result, err := s.service.SkillVersionInstallPlan(r.Context(), subject, r.PathValue("entryID"), r.PathValue("version"), r.PathValue("releaseID"))
	w.Header().Set("Cache-Control", "private, no-store")
	s.respond(w, r, result, err, http.StatusOK)
}

func (s *Server) downloadSkillVersionFile(w http.ResponseWriter, r *http.Request) {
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
	file, err := s.service.DownloadSkillVersionFile(r.Context(), subject, r.PathValue("entryID"), r.PathValue("version"), r.PathValue("name"))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	contentType := "application/zip"
	if file.Kind == "guide" {
		contentType = "text/markdown; charset=utf-8"
	} else if file.Kind == "manifest" {
		contentType = "application/json"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.FormatInt(file.Size, 10))
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": file.Name}))
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-SHA256", file.SHA256)
	w.Header().Set("X-VF-Skill-Version", r.PathValue("version"))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(file.Data)
}
