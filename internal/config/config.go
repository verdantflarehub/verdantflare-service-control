package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	CatalogUpdatePreview        bool
	CatalogUpdateEnforce        bool
	AssistantAssetAdapter       bool
	AssistantAssetOrganizations []string
	AssistantMTLS               AssistantMTLS
	AgentHandoff                AgentHandoff
	Environment                 string
	Address                     string
	DatabaseURL                 string
	DatabaseMaxOpen             int
	DatabaseMaxIdle             int
	SkillCatalogDemo            bool
	SkillVersions               bool
	GatewayBaseURL              string
	GatewayToken                string
	GatewayAdminToken           string
	GatewayModelOpsToken        string
	LoginDirectoryBaseURL       string
	LoginDirectoryToken         string
	DevLoginSubject             string
	TrustAuthHeaders            bool
	AllowedOrigins              []string
	StationMTLSAddress          string
	StationMTLSCAFile           string
	StationMTLSCertFile         string
	StationMTLSKeyFile          string
	StationCatalogToken         string
	ChartRegistryHost           string
	ChartRegistryInternalURL    string
	RequiredInstallGrantApps    []string
	SkillSourceAPIURL           string
	SkillSourceRepository       string
	SkillSourceToken            string
	StationOrganizationBindings []StationOrganizationBinding
	ReadTimeout                 time.Duration
	WriteTimeout                time.Duration
	ShutdownTimeout             time.Duration
}

type StationOrganizationBinding struct {
	StationOrganizationID string `json:"stationOrganizationId"`
	ControlOrganizationID string `json:"controlOrganizationId"`
}

func Load() (Config, error) {
	assetAdapter, err := strconv.ParseBool(env("CONTROL_ASSISTANT_ASSET_ADAPTER", "false"))
	if err != nil {
		return Config{}, fmt.Errorf("CONTROL_ASSISTANT_ASSET_ADAPTER: %w", err)
	}
	assetOrganizations := []string{}
	for _, v := range strings.Split(env("CONTROL_ASSISTANT_ASSET_ORGANIZATIONS", ""), ",") {
		if org := strings.TrimSpace(v); org != "" {
			assetOrganizations = append(assetOrganizations, org)
		}
	}
	if assetAdapter && len(assetOrganizations) == 0 {
		return Config{}, fmt.Errorf("CONTROL_ASSISTANT_ASSET_ORGANIZATIONS must explicitly list verified organizations before enabling the adapter")
	}
	environment := env("CONTROL_ENV", "development")
	catalogUpdatePreview, err := strconv.ParseBool(env("CONTROL_CATALOG_UPDATE_PREVIEW", "false"))
	if err != nil || (catalogUpdatePreview && (environment != "development" && environment != "test" || strings.TrimSpace(os.Getenv("CONTROL_DATABASE_URL")) == "")) {
		return Config{}, fmt.Errorf("CONTROL_CATALOG_UPDATE_PREVIEW requires a development/test PostgreSQL environment")
	}
	catalogUpdateEnforce, err := strconv.ParseBool(env("CONTROL_CATALOG_UPDATE_ENFORCE", "false"))
	if err != nil || (catalogUpdateEnforce && (environment != "production" || strings.TrimSpace(os.Getenv("CONTROL_DATABASE_URL")) == "")) {
		return Config{}, fmt.Errorf("CONTROL_CATALOG_UPDATE_ENFORCE requires a production PostgreSQL environment")
	}
	skillVersions, err := strconv.ParseBool(env("CONTROL_SKILL_VERSIONS", "false"))
	if err != nil || (skillVersions && (strings.TrimSpace(os.Getenv("CONTROL_DATABASE_URL")) == "" || !(catalogUpdatePreview || catalogUpdateEnforce))) {
		return Config{}, fmt.Errorf("CONTROL_SKILL_VERSIONS requires persistent catalog workflow storage")
	}
	databaseMaxOpen := positiveInt("CONTROL_DATABASE_MAX_OPEN", 5)
	if (catalogUpdatePreview || catalogUpdateEnforce) && databaseMaxOpen < 5 {
		return Config{}, fmt.Errorf("catalog update workflows require at least 5 database connections")
	}
	trustHeaders, err := strconv.ParseBool(env("CONTROL_TRUST_AUTH_HEADERS", "false"))
	if err != nil {
		return Config{}, fmt.Errorf("CONTROL_TRUST_AUTH_HEADERS: %w", err)
	}

	devSubject := env("CONTROL_DEV_LOGIN_SUBJECT", "00000000-0000-4000-8000-000000000001")
	if environment == "production" && devSubject != "" {
		return Config{}, fmt.Errorf("CONTROL_DEV_LOGIN_SUBJECT must be empty in production")
	}
	if environment == "production" && !trustHeaders {
		return Config{}, fmt.Errorf("CONTROL_TRUST_AUTH_HEADERS must be true in production until JWT validation is configured")
	}
	databaseURL := strings.TrimSpace(os.Getenv("CONTROL_DATABASE_URL"))
	skillCatalogDemo, err := strconv.ParseBool(env("CONTROL_SKILL_CATALOG_DEMO", "false"))
	if err != nil {
		return Config{}, fmt.Errorf("CONTROL_SKILL_CATALOG_DEMO: %w", err)
	}
	if skillCatalogDemo && (environment != "development" && environment != "test" || databaseURL != "") {
		return Config{}, fmt.Errorf("CONTROL_SKILL_CATALOG_DEMO requires a development/test in-memory Control process")
	}
	if environment == "production" && databaseURL == "" {
		return Config{}, fmt.Errorf("CONTROL_DATABASE_URL is required in production")
	}
	gatewayBaseURL := strings.TrimSpace(os.Getenv("CONTROL_GATEWAY_BASE_URL"))
	gatewayToken := strings.TrimSpace(os.Getenv("CONTROL_GATEWAY_TOKEN"))
	gatewayAdminToken := strings.TrimSpace(os.Getenv("CONTROL_GATEWAY_ADMIN_TOKEN"))
	gatewayModelOpsToken := strings.TrimSpace(os.Getenv("CONTROL_GATEWAY_MODEL_OPS_TOKEN"))
	loginDirectoryBaseURL := strings.TrimSpace(os.Getenv("CONTROL_LOGIN_DIRECTORY_BASE_URL"))
	loginDirectoryToken := strings.TrimSpace(os.Getenv("CONTROL_LOGIN_DIRECTORY_TOKEN"))
	if (loginDirectoryBaseURL == "") != (loginDirectoryToken == "") {
		return Config{}, fmt.Errorf("CONTROL_LOGIN_DIRECTORY_BASE_URL and CONTROL_LOGIN_DIRECTORY_TOKEN must be set together")
	}
	if loginDirectoryToken != "" && len(loginDirectoryToken) < 32 {
		return Config{}, fmt.Errorf("CONTROL_LOGIN_DIRECTORY_TOKEN must contain at least 32 characters")
	}
	if environment == "production" && strings.HasPrefix(strings.ToLower(gatewayBaseURL), "http://") {
		return Config{}, fmt.Errorf("CONTROL_GATEWAY_BASE_URL must use HTTPS in production")
	}
	if (gatewayBaseURL == "") != (gatewayToken == "") {
		return Config{}, fmt.Errorf("CONTROL_GATEWAY_BASE_URL and CONTROL_GATEWAY_TOKEN must be set together")
	}
	if gatewayAdminToken != "" && (gatewayBaseURL == "" || len(gatewayAdminToken) < 32) {
		return Config{}, fmt.Errorf("CONTROL_GATEWAY_ADMIN_TOKEN requires a gateway URL and at least 32 characters")
	}
	if gatewayModelOpsToken != "" && (gatewayBaseURL == "" || len(gatewayModelOpsToken) < 32 || gatewayModelOpsToken == gatewayAdminToken || gatewayModelOpsToken == gatewayToken) {
		return Config{}, fmt.Errorf("CONTROL_GATEWAY_MODEL_OPS_TOKEN requires a gateway URL, at least 32 characters and a distinct gateway credential")
	}
	stationAddress := strings.TrimSpace(os.Getenv("CONTROL_STATION_MTLS_ADDRESS"))
	stationCAFile := strings.TrimSpace(os.Getenv("CONTROL_STATION_MTLS_CA_FILE"))
	stationCertFile := strings.TrimSpace(os.Getenv("CONTROL_STATION_MTLS_CERT_FILE"))
	stationKeyFile := strings.TrimSpace(os.Getenv("CONTROL_STATION_MTLS_KEY_FILE"))
	stationFields := []string{stationAddress, stationCAFile, stationCertFile, stationKeyFile}
	configured := 0
	for _, value := range stationFields {
		if value != "" {
			configured++
		}
	}
	if configured != 0 && configured != len(stationFields) {
		return Config{}, fmt.Errorf("CONTROL_STATION_MTLS_ADDRESS, CA_FILE, CERT_FILE and KEY_FILE must be set together")
	}
	if stationAddress != "" && stationAddress == env("CONTROL_ADDRESS", ":8080") {
		return Config{}, fmt.Errorf("CONTROL_STATION_MTLS_ADDRESS must differ from CONTROL_ADDRESS")
	}
	chartRegistryHost := env("CONTROL_CHART_REGISTRY_HOST", "registry.verdantflare.ai")
	chartRegistryInternalURL := env("CONTROL_CHART_REGISTRY_INTERNAL_URL", "https://"+chartRegistryHost)
	requiredInstallGrantApps := splitCSV(os.Getenv("CONTROL_INSTALL_GRANT_REQUIRED_APPS"))
	// Skill releases are registered only from this repository's workflow-built
	// GitHub Releases. The repository is public, so the read-only token is
	// optional and only raises GitHub's rate limit.
	skillSourceAPIURL := env("CONTROL_SKILL_SOURCE_API_URL", "https://api.github.com")
	skillSourceRepository := env("CONTROL_SKILL_SOURCE_REPOSITORY", "verdantflarehub/verdantflare-skills")
	if environment == "production" && (skillSourceAPIURL != "https://api.github.com" || skillSourceRepository != "verdantflarehub/verdantflare-skills") {
		return Config{}, fmt.Errorf("CONTROL_SKILL_SOURCE_API_URL and CONTROL_SKILL_SOURCE_REPOSITORY cannot be changed in production")
	}
	var stationBindings []StationOrganizationBinding
	if raw := strings.TrimSpace(os.Getenv("CONTROL_STATION_ORGANIZATION_BINDINGS")); raw != "" {
		if err := json.Unmarshal([]byte(raw), &stationBindings); err != nil {
			return Config{}, fmt.Errorf("CONTROL_STATION_ORGANIZATION_BINDINGS must be a JSON array")
		}
		seen := map[string]bool{}
		for _, binding := range stationBindings {
			if binding.StationOrganizationID == "" || binding.ControlOrganizationID == "" || seen[binding.StationOrganizationID] {
				return Config{}, fmt.Errorf("CONTROL_STATION_ORGANIZATION_BINDINGS contains an incomplete or duplicate mapping")
			}
			seen[binding.StationOrganizationID] = true
		}
	}

	assistantMTLS, err := loadAssistantMTLS(env("CONTROL_ADDRESS", ":8080"), stationAddress, databaseURL)
	if err != nil {
		return Config{}, err
	}
	agentHandoff, err := loadAgentHandoff(env("CONTROL_ADDRESS", ":8080"), stationAddress, assistantMTLS.Address, databaseURL, loginDirectoryToken)
	if err != nil {
		return Config{}, err
	}
	return Config{
		SkillVersions:         skillVersions,
		CatalogUpdatePreview:  catalogUpdatePreview,
		CatalogUpdateEnforce:  catalogUpdateEnforce,
		AssistantMTLS:         assistantMTLS,
		AssistantAssetAdapter: assetAdapter, AssistantAssetOrganizations: assetOrganizations,
		AgentHandoff:                agentHandoff,
		Environment:                 environment,
		Address:                     env("CONTROL_ADDRESS", ":8080"),
		DatabaseURL:                 databaseURL,
		SkillCatalogDemo:            skillCatalogDemo,
		DatabaseMaxOpen:             databaseMaxOpen,
		DatabaseMaxIdle:             positiveInt("CONTROL_DATABASE_MAX_IDLE", 2),
		GatewayBaseURL:              gatewayBaseURL,
		GatewayToken:                gatewayToken,
		GatewayAdminToken:           gatewayAdminToken,
		GatewayModelOpsToken:        gatewayModelOpsToken,
		LoginDirectoryBaseURL:       loginDirectoryBaseURL,
		LoginDirectoryToken:         loginDirectoryToken,
		DevLoginSubject:             devSubject,
		TrustAuthHeaders:            trustHeaders,
		AllowedOrigins:              splitCSV(os.Getenv("CONTROL_ALLOWED_ORIGINS")),
		StationMTLSAddress:          stationAddress,
		StationMTLSCAFile:           stationCAFile,
		StationMTLSCertFile:         stationCertFile,
		StationMTLSKeyFile:          stationKeyFile,
		StationCatalogToken:         strings.TrimSpace(os.Getenv("CONTROL_STATION_CATALOG_TOKEN")),
		ChartRegistryHost:           chartRegistryHost,
		ChartRegistryInternalURL:    chartRegistryInternalURL,
		RequiredInstallGrantApps:    requiredInstallGrantApps,
		SkillSourceAPIURL:           skillSourceAPIURL,
		SkillSourceRepository:       skillSourceRepository,
		SkillSourceToken:            strings.TrimSpace(os.Getenv("CONTROL_SKILL_SOURCE_TOKEN")),
		StationOrganizationBindings: stationBindings,
		ReadTimeout:                 10 * time.Second,
		WriteTimeout:                15 * time.Second,
		ShutdownTimeout:             10 * time.Second,
	}, nil
}

func positiveInt(key string, fallback int) int {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed <= 0 {
		return fallback
	}
	return parsed
}

func env(key, fallback string) string {
	if value, ok := os.LookupEnv(key); ok {
		return strings.TrimSpace(value)
	}
	return fallback
}

func splitCSV(value string) []string {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	parts := strings.Split(value, ",")
	result := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			result = append(result, trimmed)
		}
	}
	return result
}
