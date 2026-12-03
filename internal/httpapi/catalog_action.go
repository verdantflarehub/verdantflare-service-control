package httpapi

import (
	"errors"
	"io"
	"net/http"

	"github.com/verdantflarehub/verdantflare-service-control/internal/control"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

func (s *Server) catalogActionStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.subject(w, r); !ok {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusOK, map[string]bool{"enforced": s.service.CatalogUpdateEnforced()})
}

func (s *Server) catalogActionREST(w http.ResponseWriter, r *http.Request) {
	subject, ok := s.subject(w, r)
	if !ok {
		return
	}
	identity := control.MCPIdentity{Subject: subject}
	switch r.PathValue("kind") {
	case "entitlement":
		identity.Purpose = control.CatalogEntitlementSessionPurpose
	case "app":
		identity.Purpose = control.MCPTokenPurposeApp
	case "model":
		identity.Purpose = control.MCPTokenPurposeModel
	case "skill":
		identity.Purpose = control.MCPTokenPurposeSkill
	default:
		s.writeError(w, r, domain.NewError(404, "update_kind_invalid", "专员类型无效"))
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	id := r.PathValue("taskID")
	if r.Method == http.MethodGet {
		if requestID := r.PathValue("requestID"); requestID != "" {
			task, err := s.service.CatalogUpdateByRequest(r.Context(), identity, requestID)
			s.respond(w, r, map[string]any{"taskId": task.ID, "stage": task.Stage}, err, http.StatusOK)
			return
		}
		task, err := s.service.CatalogUpdate(r.Context(), identity, id)
		s.respond(w, r, task, err, http.StatusOK)
		return
	}
	if err := s.checkSkillWriteRequest(r); err != nil {
		s.writeError(w, r, err)
		return
	}
	r, finish := s.skillByteResponse(w, r)
	defer finish()
	var input control.CatalogActionInput
	if id == "" {
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 48<<10))
		if err != nil {
			s.writeError(w, r, domain.NewError(400, "update_input_invalid", "无法读取更新参数"))
			return
		}
		if err := decodeCatalogUpdateInput(raw, &input); err != nil {
			s.writeError(w, r, err)
			return
		}
	}
	task, err := s.service.RunCatalogAction(r.Context(), identity, input, id)
	if err != nil && task.ID != "" {
		var failure *domain.Error
		if errors.As(err, &failure) {
			writeJSON(w, failure.Status, map[string]any{"code": failure.Code, "message": failure.Message, "taskId": task.ID, "stage": task.Stage})
			return
		}
	}
	s.respond(w, r, task, err, http.StatusOK)
}

func (s *Server) catalogGatewaySnapshot(w http.ResponseWriter, r *http.Request) {
	subject, ok := s.subject(w, r)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	view, err := s.service.GatewayModelSnapshot(r.Context(), subject, r.URL.Query().Get("modelId"))
	s.respond(w, r, view, err, http.StatusOK)
}
