package httpapi

import (
	"errors"
	"net/http"

	"github.com/verdantflarehub/verdantflare-service-control/internal/control"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

func (s *Server) auditMCPToken(r *http.Request, subject, action, tokenID string, err error) {
	result := "success"
	if err != nil {
		result = "failed"
		var failure *domain.Error
		if errors.As(err, &failure) {
			result = failure.Code
		}
	}
	s.logger.Info("mcp_token_audit", "request_id", requestID(r.Context()), "subject", subject, "action", action, "token_id", tokenID, "result", result)
}

func (s *Server) listMCPTokens(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	result, err := s.service.ListMCPTokens(request.Context(), subject, request.URL.Query().Get("purpose"))
	s.respond(writer, request, result, err, http.StatusOK)
}

func (s *Server) createMCPToken(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Cache-Control", "no-store")
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	var input control.CreateMCPTokenInput
	if !s.decode(writer, request, &input) {
		return
	}
	result, err := s.service.CreateMCPToken(request.Context(), subject, input)
	s.auditMCPToken(request, subject, "create", result.ID, err)
	s.respond(writer, request, result, err, http.StatusCreated)
}

func (s *Server) revealMCPToken(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Cache-Control", "no-store")
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	secret, err := s.service.RevealMCPToken(request.Context(), subject, request.PathValue("tokenID"))
	s.auditMCPToken(request, subject, "reveal", request.PathValue("tokenID"), err)
	s.respond(writer, request, map[string]string{"secret": secret}, err, http.StatusOK)
}

func (s *Server) updateMCPToken(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	var input domain.MCPTokenUpdate
	if !s.decode(writer, request, &input) {
		return
	}
	token, err := s.service.UpdateMCPToken(request.Context(), subject, request.PathValue("tokenID"), input)
	s.auditMCPToken(request, subject, "update", request.PathValue("tokenID"), err)
	s.respond(writer, request, token, err, http.StatusOK)
}

func (s *Server) revokeMCPToken(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	err := s.service.RevokeMCPToken(request.Context(), subject, request.PathValue("tokenID"))
	s.auditMCPToken(request, subject, "revoke", request.PathValue("tokenID"), err)
	if err != nil {
		s.writeError(writer, request, err)
		return
	}
	writer.WriteHeader(http.StatusNoContent)
}
