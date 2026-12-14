package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/verdantflarehub/verdantflare-service-control/internal/config"
	"github.com/verdantflarehub/verdantflare-service-control/internal/control"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

const maxBodyBytes = 1 << 20
const maxPublicationBodyBytes = 5 << 20

type Server struct {
	config       config.Config
	service      *control.Service
	logger       *slog.Logger
	handler      http.Handler
	agentHandoff *AgentHandoffProvider
}

func New(config config.Config, service *control.Service, logger *slog.Logger) *Server {
	service.ConfigureCatalogUpdateWorkflow(config.Environment, config.CatalogUpdatePreview || config.CatalogUpdateEnforce)
	service.ConfigureSkillVersions(config.SkillVersions)
	service.SetChartRegistryDefaults(config.ChartRegistryHost, config.ChartRegistryInternalURL)
	server := &Server{config: config, service: service, logger: logger}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", server.health)
	mux.HandleFunc("GET /readyz", server.health)
	mux.HandleFunc("GET /readyz/skill-version-contract", server.skillVersionContract)
	mux.HandleFunc("GET /readyz/catalog-update-enforced", func(w http.ResponseWriter, r *http.Request) {
		if !config.CatalogUpdateEnforce || !service.CatalogUpdateEnforced() {
			http.Error(w, "catalog update enforcement required", http.StatusServiceUnavailable)
			return
		}
		server.health(w, r)
	})
	mux.HandleFunc("GET /api/control/public/surveys/{surveyID}/captcha", server.surveyCaptcha)
	mux.HandleFunc("GET /api/control/public/surveys/{surveyID}/metadata", server.surveyMetadata)
	mux.HandleFunc("POST /api/control/public/surveys/{surveyID}/session", server.surveySession)
	mux.HandleFunc("GET /api/control/public/surveys/{surveyID}", server.surveyPage)
	mux.HandleFunc("POST /api/control/public/surveys/{surveyID}/draft", server.surveyDraft)
	mux.HandleFunc("POST /api/control/public/surveys/{surveyID}/responses", server.surveySubmit)
	mux.HandleFunc("GET /api/control/ops/surveys/{surveyID}/stats", server.surveyStats)
	mux.HandleFunc("GET /api/control/ops/surveys", server.surveyList)
	mux.HandleFunc("POST /api/control/ops/surveys", server.surveyCreate)
	mux.HandleFunc("PUT /api/control/ops/surveys/{surveyID}/settings", server.surveySettings)
	mux.HandleFunc("GET /api/control/ops/surveys/{surveyID}/responses", server.surveyResponses)
	mux.HandleFunc("GET /api/control/ops/surveys/{surveyID}/responses/{responseID}", server.surveyResponse)

	mux.HandleFunc("GET /api/control/context", server.getContext)
	mux.HandleFunc("POST /api/control/agent-handoff/v1/intents/view", server.agentHandoffBrowser)
	mux.HandleFunc("POST /api/control/agent-handoff/v1/intents/confirm", server.agentHandoffBrowser)
	mux.HandleFunc("PUT /api/control/context/active-organization", server.setActiveOrganization)
	mux.HandleFunc("GET /api/control/overview", server.getOverview)

	mux.HandleFunc("GET /api/control/market/apps", server.listApps)
	mux.HandleFunc("GET /api/control/market/apps/{appID}", server.getApp)
	mux.HandleFunc("GET /api/control/market/skills", server.listSkills)
	mux.HandleFunc("GET /api/control/market/skills/{entryID}", server.getSkill)
	mux.HandleFunc("GET /api/control/market/skill-versions", server.skillVersionSummaries)
	mux.HandleFunc("GET /api/control/market/skills/{entryID}/versions", server.memberSkillVersions)
	mux.HandleFunc("GET /api/control/market/skills/{entryID}/install-plan", server.skillVersionInstallPlan)
	mux.HandleFunc("GET /api/control/market/skills/{entryID}/versions/{version}/install-plan", server.skillVersionInstallPlan)
	mux.HandleFunc("GET /api/control/market/skills/{entryID}/legacy/{releaseID}/install-plan", server.skillVersionInstallPlan)
	mux.HandleFunc("GET /api/control/market/skills/{entryID}/versions/{version}/files/{name}", server.downloadSkillVersionFile)
	mux.HandleFunc("GET /api/control/ops/v2/skills/{entryID}/versions", server.managedSkillVersions)
	mux.HandleFunc("GET /api/control/market/skill-release", server.currentSkillRelease)
	mux.HandleFunc("GET /api/control/market/skill-releases/{releaseID}/files/{name}", server.downloadSkillReleaseFile)
	mux.HandleFunc("GET /api/control/styles", server.memberStyles)
	mux.HandleFunc("GET /api/control/styles/{styleID}", server.memberStyles)
	mux.HandleFunc("GET /api/control/resources", server.listCreativeResources)
	mux.HandleFunc("GET /api/control/resources/{resourceID}", server.getCreativeResource)
	mux.HandleFunc("PATCH /api/control/resources/{resourceID}", server.updateCreativeResource)
	mux.HandleFunc("GET /api/control/resources/{resourceID}/image", server.boundedCreativeMedia(server.getCreativeResourceImage))
	mux.HandleFunc("GET /api/control/resources/{resourceID}/video", server.boundedCreativeMedia(server.getCreativeResourceVideo))
	mux.HandleFunc("GET /api/control/resources/{resourceID}/items/{itemID}/image", server.boundedCreativeMedia(server.getCreativeResourceItemImage))
	mux.HandleFunc("POST /api/control/resources/{resourceID}/items/{itemID}/cover", server.setCreativeResourceCover)
	mux.HandleFunc("DELETE /api/control/resources/{resourceID}/items/{itemID}", server.deleteCreativeResourceItem)
	mux.HandleFunc("POST /api/control/resources/{resourceID}/withdraw", server.withdrawCreativeResource)
	mux.HandleFunc("GET /api/control/unfurl", server.unfurlLink)

	// Bearer-authenticated read-only creative resource endpoints for local AI agents.
	mux.HandleFunc("GET /api/control/mcp/resources", server.mcpListCreativeResources)
	mux.HandleFunc("GET /api/control/mcp/resources/{resourceID}", server.mcpGetCreativeResource)
	mux.HandleFunc("GET /api/control/mcp/resources/{resourceID}/image", server.boundedCreativeMedia(server.mcpGetCreativeResourceImage))
	mux.HandleFunc("GET /api/control/mcp/resources/{resourceID}/video", server.boundedCreativeMedia(server.mcpGetCreativeResourceVideo))
	mux.HandleFunc("GET /api/control/mcp/resources/{resourceID}/items/{itemID}/image", server.boundedCreativeMedia(server.mcpGetCreativeResourceItemImage))

	mux.HandleFunc("GET /api/control/experience/sessions", server.listExperienceSessions)
	mux.HandleFunc("POST /api/control/experience/sessions", server.createExperienceSession)
	mux.HandleFunc("DELETE /api/control/experience/sessions/{sessionID}", server.closeExperienceSession)
	mux.HandleFunc("GET /api/control/experience/model-runs", server.listModelExperienceRuns)
	mux.HandleFunc("POST /api/control/experience/model-runs", server.createModelExperienceRun)
	mux.HandleFunc("GET /api/control/experience/model-runs/{runID}", server.getModelExperienceRun)

	mux.HandleFunc("GET /api/control/api-keys", server.listAPIKeys)
	mux.HandleFunc("POST /api/control/api-keys", server.createAPIKey)
	mux.HandleFunc("DELETE /api/control/api-keys/{keyID}", server.revokeAPIKey)
	mux.HandleFunc("GET /api/control/api-keys/{keyID}/probe", server.probeAPIKey)
	mux.HandleFunc("GET /api/control/api/models", server.listModels)
	mux.HandleFunc("GET /api/control/api/tasks", server.listAPITasks)
	mux.HandleFunc("GET /api/control/api/usage", server.getUsage)

	mux.HandleFunc("GET /api/control/settings/organization", server.getOrganization)
	mux.HandleFunc("PATCH /api/control/settings/organization", server.updateOrganization)
	mux.HandleFunc("GET /api/control/settings/members", server.listMembers)
	mux.HandleFunc("POST /api/control/settings/members", server.inviteMember)
	mux.HandleFunc("GET /api/control/settings/guests", server.listCurrentOrganizationGuests)
	mux.HandleFunc("POST /api/control/settings/members/bind", server.bindCurrentOrganizationMember)
	mux.HandleFunc("POST /api/control/settings/members/{memberID}/transfer", server.transferCurrentOrganizationMember)
	mux.HandleFunc("PATCH /api/control/settings/members/{memberID}", server.updateMember)
	mux.HandleFunc("GET /api/control/settings/billing", server.getBilling)
	mux.HandleFunc("GET /api/control/settings/mcp-tokens", server.listMCPTokens)
	mux.HandleFunc("POST /api/control/settings/mcp-tokens", server.createMCPToken)
	mux.HandleFunc("DELETE /api/control/settings/mcp-tokens/{tokenID}", server.revokeMCPToken)
	mux.HandleFunc("PATCH /api/control/settings/mcp-tokens/{tokenID}", server.updateMCPToken)
	mux.HandleFunc("POST /api/control/settings/mcp-tokens/{tokenID}/reveal", server.revealMCPToken)

	mux.HandleFunc("GET /api/control/ops/update-specialists", server.catalogActionStatus)
	mux.HandleFunc("POST /api/control/ops/update-specialists/{kind}", server.catalogActionREST)
	mux.HandleFunc("GET /api/control/ops/update-specialists/{kind}/{taskID}", server.catalogActionREST)
	mux.HandleFunc("GET /api/control/ops/update-specialists/{kind}/by-request/{requestID}", server.catalogActionREST)
	mux.HandleFunc("POST /api/control/ops/update-specialists/{kind}/{taskID}", server.catalogActionREST)
	mux.HandleFunc("GET /api/control/ops/model-gateway-snapshot", server.catalogGatewaySnapshot)
	mux.HandleFunc("GET /api/control/ops/releases", server.listReleases)
	mux.HandleFunc("GET /api/control/public/catalog", server.publicCatalog)
	mux.HandleFunc("GET /api/control/public/knowledge/{resourceID}/og", server.publicKnowledgeOGHTML)
	mux.HandleFunc("GET /api/control/public/knowledge/{resourceID}/og.png", server.publicKnowledgeOGImage)
	mux.HandleFunc("GET /api/control/guest/catalog", server.guestCatalog)
	mux.HandleFunc("GET /api/control/public/model-icons/{digest}", server.publicModelProviderIcon)
	mux.HandleFunc("GET /api/control/ops/models", server.listManagedModels)
	mux.HandleFunc("POST /api/control/ops/model-icons", server.uploadModelProviderIcon)
	mux.HandleFunc("GET /api/control/ops/gateway-models", server.listGatewayModels)
	mux.HandleFunc("POST /api/control/ops/models", server.createManagedModel)
	mux.HandleFunc("PATCH /api/control/ops/models/{modelID}", server.updateManagedModel)
	mux.HandleFunc("GET /api/control/ops/organizations", server.listOperationsOrganizations)
	mux.HandleFunc("POST /api/control/ops/apps", server.createManagedApp)
	mux.HandleFunc("GET /api/control/ops/apps/{appID}", server.getManagedApp)
	mux.HandleFunc("PATCH /api/control/ops/apps/{appID}", server.updateManagedApp)
	mux.HandleFunc("POST /api/control/ops/apps/{appID}/chart-audits", server.auditAppChart)
	mux.HandleFunc("POST /api/control/ops/apps/{appID}/versions", server.createAppVersion)
	mux.HandleFunc("GET /api/control/ops/apps/{appID}/versions", server.listAppVersions)
	mux.HandleFunc("GET /api/control/ops/apps/{appID}/versions/{version}", server.getAppVersion)
	mux.HandleFunc("POST /api/control/ops/apps/{appID}/versions/{version}/station-grants", server.createStationTestGrant)
	mux.HandleFunc("GET /api/control/ops/apps/{appID}/station-grants", server.listStationTestGrants)
	mux.HandleFunc("DELETE /api/control/ops/apps/{appID}/versions/{version}/station-grants/{stationID}", server.revokeStationTestGrant)

	mux.HandleFunc("GET /api/control/ops/v2/apps", server.listManagedAppsV2)
	mux.HandleFunc("POST /api/control/ops/v2/apps", server.createManagedAppV2)
	mux.HandleFunc("GET /api/control/ops/v2/apps/{appID}", server.getManagedAppV2)
	mux.HandleFunc("GET /api/control/ops/v2/apps/{appID}/readiness", server.getAppPublicationReadinessV2)
	mux.HandleFunc("PATCH /api/control/ops/v2/apps/{appID}", server.patchManagedAppV2)
	mux.HandleFunc("POST /api/control/ops/v2/apps/{appID}/versions", server.createAppVersionV2)
	mux.HandleFunc("GET /api/control/ops/v2/apps/{appID}/versions", server.listAppVersionsV2)
	mux.HandleFunc("GET /api/control/ops/v2/apps/{appID}/versions/{version}", server.getAppVersionV2)
	mux.HandleFunc("PUT /api/control/ops/v2/apps/{appID}/release", server.selectAppReleaseV2)
	mux.HandleFunc("GET /api/control/ops/v2/apps.yaml", server.opsAppsYAMLV2)
	mux.HandleFunc("GET /api/control/ops/v2/studio-policies", server.listStudioPoliciesV2)
	mux.HandleFunc("GET /api/control/ops/v2/studio-policies/{appID}", server.getStudioPolicyV2)
	mux.HandleFunc("PUT /api/control/ops/v2/studio-policies/{appID}", server.putStudioPolicyV2)
	mux.HandleFunc("GET /api/control/ops/v2/studio-policies/{appID}/audit", server.listStudioPolicyAuditV2)
	mux.HandleFunc("GET /api/control/ops/v2/skills", server.listManagedSkills)
	mux.HandleFunc("POST /api/control/ops/v2/skills", server.createManagedSkill)
	mux.HandleFunc("GET /api/control/ops/v2/skills/{entryID}", server.getManagedSkill)
	mux.HandleFunc("PATCH /api/control/ops/v2/skills/{entryID}", server.patchManagedSkill)
	mux.HandleFunc("GET /api/control/ops/v2/skills/{entryID}/audit", server.skillAudit)
	mux.HandleFunc("GET /api/control/ops/v2/skill-releases", server.listSkillReleases)
	mux.HandleFunc("GET /api/control/ops/v2/skill-releases/{releaseID}", server.getSkillRelease)
	mux.HandleFunc("POST /api/control/ops/v2/skill-releases/{releaseID}/publish", server.publishSkillRelease)
	mux.HandleFunc("POST /api/control/ops/v2/skill-releases/{releaseID}/withdraw", server.withdrawSkillRelease)

	mux.HandleFunc("GET /api/control/station/v2/apps.yaml", server.stationAppsYAMLV2)
	mux.HandleFunc("GET /api/control/station/v2/apps/{appID}/versions/{version}", server.stationAppVersionV2)
	mux.HandleFunc("GET /api/control/station/v2/apps/{appID}/versions/{version}/install-grant/{organizationID}", server.stationInstallGrantV2)
	mux.HandleFunc("POST /api/control/mcp", server.hubMCP)
	mux.HandleFunc("POST /api/control/ops/v2/assets/{operation}", server.assetPublishingREST)
	mux.HandleFunc("PUT /api/control/asset-publishing/uploads/{uploadID}", server.assetUpload)
	mux.HandleFunc("GET /api/control/ops/v2/assets/{resourceID}/preview/{role}", server.boundedCreativeMedia(server.assetPreview))
	mux.HandleFunc("PUT /api/control/mcp/credentials/{handle}", server.uploadModelCredential)
	mux.HandleFunc("PUT /api/control/mcp/update-specialists/{taskID}/credentials/{handle}", server.uploadModelCredential)

	mux.HandleFunc("POST /api/control/ops/organizations", server.createManagedOrganization)
	mux.HandleFunc("GET /api/control/ops/organizations/{organizationID}", server.getManagedOrganization)
	mux.HandleFunc("PATCH /api/control/ops/organizations/{organizationID}", server.updateManagedOrganization)
	mux.HandleFunc("GET /api/control/ops/organizations/{organizationID}/api-credit", server.getOrganizationAPICredit)
	mux.HandleFunc("GET /api/control/ops/organizations/{organizationID}/api-credit/quote", server.quoteOrganizationAPICredit)
	mux.HandleFunc("POST /api/control/ops/organizations/{organizationID}/api-credit", server.grantOrganizationAPICredit)
	mux.HandleFunc("POST /api/control/ops/organizations/{organizationID}/members", server.createManagedMember)
	mux.HandleFunc("GET /api/control/ops/guests", server.listGuests)
	mux.HandleFunc("POST /api/control/ops/organizations/{organizationID}/members/bind", server.bindManagedMember)
	mux.HandleFunc("POST /api/control/ops/organizations/{organizationID}/members/{memberID}/transfer", server.transferManagedMember)
	mux.HandleFunc("PATCH /api/control/ops/organizations/{organizationID}/members/{memberID}", server.updateManagedMember)

	server.handler = server.middleware(mux)
	return server
}

func (s *Server) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	s.handler.ServeHTTP(writer, request)
}

func (s *Server) SetAgentHandoff(provider *AgentHandoffProvider) { s.agentHandoff = provider }

func (s *Server) agentHandoffBrowser(writer http.ResponseWriter, request *http.Request) {
	if s.agentHandoff == nil {
		http.NotFound(writer, request)
		return
	}
	s.agentHandoff.BrowserIntentHandler(writer, request)
}

func (s *Server) health(writer http.ResponseWriter, _ *http.Request) {
	writeJSON(writer, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) getContext(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	result, err := s.service.Context(request.Context(), subject)
	s.respond(writer, request, result, err, http.StatusOK)
}

func (s *Server) setActiveOrganization(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	var input struct {
		OrganizationID string `json:"organizationId"`
	}
	if !s.decode(writer, request, &input) {
		return
	}
	result, err := s.service.SetActiveOrganization(request.Context(), subject, input.OrganizationID)
	s.respond(writer, request, result, err, http.StatusOK)
}

func (s *Server) getOverview(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	result, err := s.service.Overview(request.Context(), subject)
	s.respond(writer, request, result, err, http.StatusOK)
}

func (s *Server) listApps(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	result, err := s.service.ListApps(request.Context(), subject)
	s.respond(writer, request, result, err, http.StatusOK)
}

func (s *Server) getApp(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	result, err := s.service.GetApp(request.Context(), subject, request.PathValue("appID"))
	s.respond(writer, request, result, err, http.StatusOK)
}

func (s *Server) listExperienceSessions(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	result, err := s.service.ListExperienceSessions(request.Context(), subject)
	s.respond(writer, request, result, err, http.StatusOK)
}

func (s *Server) createExperienceSession(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	var input control.CreateExperienceInput
	if !s.decode(writer, request, &input) {
		return
	}
	result, err := s.service.CreateExperienceSession(request.Context(), subject, input)
	s.respond(writer, request, result, err, http.StatusCreated)
}

func (s *Server) closeExperienceSession(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	_, err := s.service.CloseExperienceSession(request.Context(), subject, request.PathValue("sessionID"))
	if err != nil {
		s.writeError(writer, request, err)
		return
	}
	writer.WriteHeader(http.StatusNoContent)
}

func (s *Server) listAPIKeys(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	result, err := s.service.ListAPIKeys(request.Context(), subject)
	s.respond(writer, request, result, err, http.StatusOK)
}

func (s *Server) createAPIKey(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	var input control.CreateAPIKeyInput
	if !s.decode(writer, request, &input) {
		return
	}
	result, err := s.service.CreateAPIKey(request.Context(), subject, input)
	s.respond(writer, request, result, err, http.StatusCreated)
}

func (s *Server) revokeAPIKey(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	if err := s.service.RevokeAPIKey(request.Context(), subject, request.PathValue("keyID")); err != nil {
		s.writeError(writer, request, err)
		return
	}
	writer.WriteHeader(http.StatusNoContent)
}

func (s *Server) listModels(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	result, err := s.service.ListModels(request.Context(), subject)
	s.respond(writer, request, result, err, http.StatusOK)
}

func (s *Server) listAPITasks(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	result, err := s.service.ListAPITasks(request.Context(), subject)
	s.respond(writer, request, result, err, http.StatusOK)
}

func (s *Server) getUsage(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	result, err := s.service.Usage(request.Context(), subject)
	s.respond(writer, request, result, err, http.StatusOK)
}

func (s *Server) getOrganization(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	result, err := s.service.Organization(request.Context(), subject)
	s.respond(writer, request, result, err, http.StatusOK)
}

func (s *Server) updateOrganization(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	var input control.UpdateOrganizationInput
	if !s.decode(writer, request, &input) {
		return
	}
	result, err := s.service.UpdateOrganization(request.Context(), subject, input)
	s.respond(writer, request, result, err, http.StatusOK)
}

func (s *Server) listMembers(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	result, err := s.service.ListMembers(request.Context(), subject)
	s.respond(writer, request, result, err, http.StatusOK)
}

func (s *Server) inviteMember(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	var input control.InviteMemberInput
	if !s.decode(writer, request, &input) {
		return
	}
	result, err := s.service.InviteMember(request.Context(), subject, input)
	s.respond(writer, request, result, err, http.StatusCreated)
}

func (s *Server) getBilling(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	result, err := s.service.Billing(request.Context(), subject)
	s.respond(writer, request, result, err, http.StatusOK)
}

func (s *Server) listReleases(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	result, err := s.service.ListReleases(request.Context(), subject)
	s.respond(writer, request, result, err, http.StatusOK)
}

func (s *Server) listOperationsOrganizations(writer http.ResponseWriter, request *http.Request) {
	subject, ok := s.subject(writer, request)
	if !ok {
		return
	}
	result, err := s.service.ListOperationsOrganizations(request.Context(), subject)
	s.respond(writer, request, result, err, http.StatusOK)
}

func (s *Server) subject(writer http.ResponseWriter, request *http.Request) (string, bool) {
	subject := ""
	if s.config.TrustAuthHeaders {
		subject = strings.TrimSpace(request.Header.Get("X-VF-Login-Subject"))
	}
	if subject == "" {
		subject = s.config.DevLoginSubject
	}
	if subject == "" {
		s.writeError(writer, request, domain.NewError(401, "unauthorized", "未建立 Login 会话"))
		return "", false
	}
	return subject, true
}

func (s *Server) decode(writer http.ResponseWriter, request *http.Request, target any) bool {
	request.Body = http.MaxBytesReader(writer, request.Body, maxBodyBytes)
	decoder := json.NewDecoder(request.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		s.writeError(writer, request, domain.NewError(400, "invalid_json", "请求体不是有效 JSON 或包含未知字段"))
		return false
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		s.writeError(writer, request, domain.NewError(400, "invalid_json", "请求体只能包含一个 JSON 对象"))
		return false
	}
	return true
}

func (s *Server) respond(writer http.ResponseWriter, request *http.Request, result any, err error, status int) {
	if err != nil {
		s.writeError(writer, request, err)
		return
	}
	writeJSON(writer, status, result)
}

func (s *Server) writeError(writer http.ResponseWriter, request *http.Request, err error) {
	status := http.StatusInternalServerError
	code := "internal_error"
	message := "服务暂时不可用"
	var domainError *domain.Error
	if errors.As(err, &domainError) {
		status = domainError.Status
		code = domainError.Code
		message = domainError.Message
	} else {
		s.logger.Error("request failed", "request_id", requestID(request.Context()), "method", request.Method, "path", request.URL.Path, "error", err)
	}
	reqID := requestID(request.Context())
	retryable := status == http.StatusTooManyRequests || status == http.StatusBadGateway || status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout
	body := map[string]any{
		"code":      code,
		"message":   message,
		"requestId": reqID,
		"retryable": retryable,
		"error": map[string]string{
			"code":      code,
			"message":   message,
			"requestId": reqID,
		},
	}
	if domainError != nil && domainError.Details != nil {
		body["details"] = domainError.Details
	}
	var taskFailure *domain.CatalogTaskFailure
	if errors.As(err, &taskFailure) {
		body["taskId"] = taskFailure.TaskID
		body["stage"] = taskFailure.Stage
	}
	writeJSON(writer, status, body)
}

func (s *Server) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		started := time.Now()
		requestID := strings.TrimSpace(request.Header.Get("X-Request-ID"))
		if requestID == "" || len(requestID) > 100 {
			requestID = newRequestID()
		}
		request = request.WithContext(context.WithValue(request.Context(), requestIDKey{}, requestID))
		writer.Header().Set("X-Request-ID", requestID)
		writer.Header().Set("X-Content-Type-Options", "nosniff")
		writer.Header().Set("Referrer-Policy", "same-origin")
		writer.Header().Set("Cache-Control", "no-store")

		if origin := request.Header.Get("Origin"); origin != "" && slices.Contains(s.config.AllowedOrigins, origin) {
			writer.Header().Set("Access-Control-Allow-Origin", origin)
			writer.Header().Set("Access-Control-Allow-Credentials", "true")
			writer.Header().Set("Vary", "Origin")
			writer.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-Request-ID, If-Match, If-None-Match, Authorization")
			writer.Header().Set("Access-Control-Expose-Headers", "ETag, X-Request-ID")
			writer.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
			if request.Method == http.MethodOptions {
				writer.WriteHeader(http.StatusNoContent)
				return
			}
		}

		recorder := &statusRecorder{ResponseWriter: writer, status: http.StatusOK}
		defer func() {
			if recovered := recover(); recovered != nil {
				s.logger.Error("panic recovered", "request_id", requestID, "method", request.Method, "path", request.URL.Path)
				if !recorder.wroteHeader {
					s.writeError(recorder, request, errors.New("panic recovered"))
				}
			}
			s.logger.Info("request", "request_id", requestID, "method", request.Method, "path", request.URL.Path, "status", recorder.status, "duration_ms", time.Since(started).Milliseconds())
		}()
		next.ServeHTTP(recorder, request)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

// Preserve ResponseController support through the logging middleware so route
// deadlines reach the actual net/http connection rather than returning unsupported.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
	r.wroteHeader = true
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Write(body []byte) (int, error) {
	if !r.wroteHeader {
		r.WriteHeader(http.StatusOK)
	}
	return r.ResponseWriter.Write(body)
}

type requestIDKey struct{}

func requestID(ctx context.Context) string {
	value, _ := ctx.Value(requestIDKey{}).(string)
	return value
}

func newRequestID() string {
	bytes := make([]byte, 12)
	if _, err := rand.Read(bytes); err != nil {
		return time.Now().UTC().Format("20060102150405.000000000")
	}
	return hex.EncodeToString(bytes)
}

func writeJSON(writer http.ResponseWriter, status int, value any) {
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(value)
}
