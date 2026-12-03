package config

import (
	"strings"
	"testing"
)

func TestCatalogUpdatePreviewRequiresPersistentNonProductionStorage(t *testing.T) {
	t.Setenv("CONTROL_CATALOG_UPDATE_PREVIEW", "true")
	t.Setenv("CONTROL_ENV", "production")
	t.Setenv("CONTROL_DATABASE_URL", "postgres://localhost/control")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "CONTROL_CATALOG_UPDATE_PREVIEW") {
		t.Fatalf("unexpected production preview validation: %v", err)
	}
	t.Setenv("CONTROL_ENV", "test")
	t.Setenv("CONTROL_DATABASE_URL", "")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "CONTROL_CATALOG_UPDATE_PREVIEW") {
		t.Fatalf("unexpected in-memory preview validation: %v", err)
	}
	t.Setenv("CONTROL_DATABASE_URL", "postgres://localhost/control_test")
	cfg, err := Load()
	if err != nil || !cfg.CatalogUpdatePreview {
		t.Fatalf("disposable preview configuration rejected: %v", err)
	}
}

func TestProductionRejectsDevelopmentSubject(t *testing.T) {
	t.Setenv("CONTROL_ENV", "production")
	t.Setenv("CONTROL_DEV_LOGIN_SUBJECT", "logto_dev")
	t.Setenv("CONTROL_TRUST_AUTH_HEADERS", "true")
	if _, err := Load(); err == nil {
		t.Fatal("expected production configuration to reject development login subject")
	}
}

func TestProductionRequiresTrustedAuthBoundary(t *testing.T) {
	t.Setenv("CONTROL_ENV", "production")
	t.Setenv("CONTROL_DEV_LOGIN_SUBJECT", "")
	t.Setenv("CONTROL_TRUST_AUTH_HEADERS", "false")
	if _, err := Load(); err == nil {
		t.Fatal("expected production configuration to require trusted auth headers")
	}
}

func TestProductionRejectsInsecureGatewayURL(t *testing.T) {
	t.Setenv("CONTROL_ENV", "production")
	t.Setenv("CONTROL_DEV_LOGIN_SUBJECT", "")
	t.Setenv("CONTROL_TRUST_AUTH_HEADERS", "true")
	t.Setenv("CONTROL_DATABASE_URL", "postgres://localhost/control")
	t.Setenv("CONTROL_GATEWAY_BASE_URL", "HTTP://example.test")
	t.Setenv("CONTROL_GATEWAY_TOKEN", "test-token")
	if _, err := Load(); err == nil {
		t.Fatal("expected insecure gateway URL to be rejected")
	}
}

func TestPartialGatewayConfigurationRejected(t *testing.T) {
	t.Setenv("CONTROL_ENV", "development")
	t.Setenv("CONTROL_GATEWAY_BASE_URL", "https://example.test")
	t.Setenv("CONTROL_GATEWAY_TOKEN", "")
	if _, err := Load(); err == nil {
		t.Fatal("expected partial gateway configuration to be rejected")
	}
}

func TestModelOpsCredentialIsDistinctAndRequiresGateway(t *testing.T) {
	serviceToken := strings.Repeat("m", 32)
	t.Setenv("CONTROL_ENV", "development")
	t.Setenv("CONTROL_GATEWAY_BASE_URL", "")
	t.Setenv("CONTROL_GATEWAY_TOKEN", "")
	t.Setenv("CONTROL_GATEWAY_MODEL_OPS_TOKEN", serviceToken)
	if _, err := Load(); err == nil {
		t.Fatal("model operations token without gateway origin accepted")
	}
	t.Setenv("CONTROL_GATEWAY_BASE_URL", "https://example.test")
	t.Setenv("CONTROL_GATEWAY_TOKEN", serviceToken)
	if _, err := Load(); err == nil {
		t.Fatal("model operations token reused client token")
	}
	t.Setenv("CONTROL_GATEWAY_TOKEN", "client-token")
	t.Setenv("CONTROL_GATEWAY_ADMIN_TOKEN", serviceToken)
	if _, err := Load(); err == nil {
		t.Fatal("model operations token reused organization token")
	}
	t.Setenv("CONTROL_GATEWAY_ADMIN_TOKEN", strings.Repeat("a", 32))
	configuration, err := Load()
	if err != nil || configuration.GatewayModelOpsToken != serviceToken {
		t.Fatalf("distinct model operations token rejected: %v", err)
	}
}

func TestStationMTLSRequiresCompleteSeparateListener(t *testing.T) {
	t.Setenv("CONTROL_ENV", "development")
	t.Setenv("CONTROL_STATION_MTLS_ADDRESS", "127.0.0.1:8443")
	if _, err := Load(); err == nil {
		t.Fatal("partial Station mTLS configuration accepted")
	}
	t.Setenv("CONTROL_STATION_MTLS_CA_FILE", "/run/secrets/station-ca.pem")
	t.Setenv("CONTROL_STATION_MTLS_CERT_FILE", "/run/secrets/control.pem")
	t.Setenv("CONTROL_STATION_MTLS_KEY_FILE", "/run/secrets/control-key.pem")
	if _, err := Load(); err != nil {
		t.Fatalf("complete Station mTLS configuration rejected: %v", err)
	}
	t.Setenv("CONTROL_STATION_MTLS_ADDRESS", ":8080")
	if _, err := Load(); err == nil {
		t.Fatal("Station mTLS listener shared the browser address")
	}
}

func TestAgentHandoffRequiresDedicatedPersistentListener(t *testing.T) {
	t.Setenv("CONTROL_ENV", "development")
	t.Setenv("CONTROL_HANDOFF_MTLS_ADDRESS", "127.0.0.1:9443")
	if _, err := Load(); err == nil {
		t.Fatal("partial handoff configuration accepted")
	}
	t.Setenv("CONTROL_HANDOFF_MTLS_CA_FILE", "/run/secrets/handoff-ca.pem")
	t.Setenv("CONTROL_HANDOFF_MTLS_CERT_FILE", "/run/secrets/control.pem")
	t.Setenv("CONTROL_HANDOFF_MTLS_KEY_FILE", "/run/secrets/control-key.pem")
	t.Setenv("CONTROL_HANDOFF_REGISTRY_FILE", "/run/secrets/handoff-registry.json")
	t.Setenv("CONTROL_HANDOFF_ISSUER", "https://hub.example.test")
	t.Setenv("CONTROL_HANDOFF_LOGIN_BASE_URL", "http://login-api:8088")
	t.Setenv("CONTROL_HANDOFF_LOGIN_TOKEN", strings.Repeat("h", 32))
	t.Setenv("CONTROL_HANDOFF_IDENTITY_FLOOR", "1")
	t.Setenv("CONTROL_HANDOFF_EPOCH_FLOOR", "1")
	if _, err := Load(); err == nil {
		t.Fatal("handoff accepted without persistent database")
	}
	t.Setenv("CONTROL_DATABASE_URL", "postgres://localhost/control_test")
	if _, err := Load(); err != nil {
		t.Fatalf("complete handoff rejected: %v", err)
	}
	t.Setenv("CONTROL_HANDOFF_EPOCH_FLOOR", "0")
	if _, err := Load(); err == nil {
		t.Fatal("zero external epoch high-water floor accepted")
	}
	t.Setenv("CONTROL_HANDOFF_EPOCH_FLOOR", "1")
	t.Setenv("CONTROL_HANDOFF_MTLS_ADDRESS", ":8080")
	if _, err := Load(); err == nil {
		t.Fatal("handoff shared public listener")
	}
}

func TestInstallGrantPolicyIsParsed(t *testing.T) {
	t.Setenv("CONTROL_ENV", "development")
	t.Setenv("CONTROL_INSTALL_GRANT_REQUIRED_APPS", "private-admin,internal-tool")
	configuration, err := Load()
	if err != nil || len(configuration.RequiredInstallGrantApps) != 2 {
		t.Fatalf("configured policy = %+v, %v", configuration.RequiredInstallGrantApps, err)
	}
}

func TestSkillCatalogDemoRequiresNonProductionMemory(t *testing.T) {
	t.Setenv("CONTROL_ENV", "development")
	t.Setenv("CONTROL_DATABASE_URL", "")
	t.Setenv("CONTROL_SKILL_CATALOG_DEMO", "true")
	configuration, err := Load()
	if err != nil || !configuration.SkillCatalogDemo {
		t.Fatalf("non-production in-memory demo rejected: %+v, %v", configuration, err)
	}
	t.Setenv("CONTROL_DATABASE_URL", "postgres://localhost/control_test")
	if _, err := Load(); err == nil {
		t.Fatal("demo accepted with database")
	}
	t.Setenv("CONTROL_DATABASE_URL", "")
	t.Setenv("CONTROL_ENV", "production")
	if _, err := Load(); err == nil {
		t.Fatal("demo accepted in production")
	}
}

func TestAssistantAssetAdapterRequiresExplicitOrganization(t *testing.T) {
	t.Setenv("CONTROL_ENV", "test")
	t.Setenv("CONTROL_ASSISTANT_ASSET_ADAPTER", "true")
	t.Setenv("CONTROL_ASSISTANT_ASSET_ORGANIZATIONS", "")
	if _, err := Load(); err == nil {
		t.Fatal("adapter enabled without verified organization scope")
	}
	t.Setenv("CONTROL_ASSISTANT_ASSET_ADAPTER", "invalid")
	if _, err := Load(); err == nil {
		t.Fatal("invalid adapter switch ignored")
	}
}
