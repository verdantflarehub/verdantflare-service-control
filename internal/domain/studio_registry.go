package domain

import (
	"encoding/json"
	"time"
)

// StudioBackend describes the platform-registered internal HTTP backend for an
// app dashboard. The host must resolve to a Service rendered by the app's own
// Helm Chart in verdantflare-app.
type StudioBackend struct {
	Origin          string `json:"origin"`
	TokenEnv        string `json:"tokenEnv"`
	DeclarationPath string `json:"declarationPath"`
	IndexPath       string `json:"indexPath"`
	AssetPath       string `json:"assetPath"`
	AssetPrefix     string `json:"assetPrefix"`
}

type StudioRule struct {
	Method         string `json:"method"`
	Path           string `json:"path"`
	UpstreamPath   string `json:"upstreamPath"`
	MaxBody        int    `json:"maxBody"`
	TimeoutSeconds int    `json:"timeoutSeconds,omitempty"`
	RequireManage  bool   `json:"requireManage,omitempty"`
}

type StudioInstanceEntry struct {
	EntryID        string       `json:"entryId"`
	ResolvePath    string       `json:"resolvePath"`
	EntryRef       string       `json:"entryRef"`
	IndexPath      string       `json:"indexPath"`
	AssetPath      string       `json:"assetPath"`
	ArtifactDigest string       `json:"artifactDigest"`
	Rules          []StudioRule `json:"rules"`
	PublicAssets   bool         `json:"publicAssets"`
}

type StudioMCP struct {
	Service string   `json:"service"`
	Tools   []string `json:"tools"`
}

type StudioDashboardRegistration struct {
	AppID             string                `json:"appId"`
	AppVersion        string                `json:"appVersion"`
	DeclarationDigest string                `json:"declarationDigest"`
	ArtifactDigest    string                `json:"artifactDigest"`
	AppAPIPolicyRef   string                `json:"appApiPolicyRef"`
	Backend           StudioBackend         `json:"backend"`
	Grants            []string              `json:"grants"`
	Rules             []StudioRule          `json:"rules"`
	InstanceEntries   []StudioInstanceEntry `json:"instanceEntries,omitempty"`
}

type StudioNavigationRegistration struct {
	AppID             string          `json:"appId"`
	AppVersion        string          `json:"appVersion"`
	ArtifactDigest    string          `json:"artifactDigest"`
	DeclarationDigest string          `json:"declarationDigest"`
	Declaration       json.RawMessage `json:"declaration"`
	// DeclarationBytes is the exact packaged file. Declaration above is a
	// compacted JSON copy (jsonb storage and json.Marshal both rewrite it), so
	// only these bytes match DeclarationDigest.
	DeclarationBytes []byte `json:"declarationBytes,omitempty"`
}

// AppVersionStudio holds immutable, Control-verified Studio registration data
// extracted from the Chart archive's studio/ directory.
type AppVersionStudio struct {
	SchemaVersion        int                          `json:"schemaVersion"`
	Dashboard            *StudioDashboardRegistration `json:"dashboard,omitempty"`
	DashboardDeclaration json.RawMessage              `json:"dashboardDeclaration,omitempty"`
	// DashboardDeclarationBytes is the exact packaged file matching
	// Dashboard.DeclarationDigest; DashboardDeclaration is a compacted copy.
	DashboardDeclarationBytes []byte                        `json:"dashboardDeclarationBytes,omitempty"`
	Navigation                *StudioNavigationRegistration `json:"navigation,omitempty"`
	MCP                       *StudioMCP                    `json:"mcp,omitempty"`
	Digest                    string                        `json:"digest"`
}

// StudioCapabilityPolicy defines the platform ceiling for one appId's in-chart
// studio/ registration. MCP tool patterns across different appIds must never
// overlap.
type StudioCapabilityPolicy struct {
	AppID           string   `json:"appId"`
	AllowedGrants   []string `json:"allowedGrants"`
	AllowedServices []string `json:"allowedServices"`
	AllowedMCPTools []string `json:"allowedMcpTools"`
	AllowNavigation bool     `json:"allowNavigation"`
	Revision        int      `json:"revision"`
	UpdatedAt       string   `json:"updatedAt,omitempty"`
	UpdatedBy       string   `json:"updatedBy,omitempty"`
}

type StudioCapabilityPolicyAuditEvent struct {
	ID        string                 `json:"id"`
	AppID     string                 `json:"appId"`
	Actor     string                 `json:"actor"`
	Action    string                 `json:"action"`
	Revision  int                    `json:"revision"`
	Policy    StudioCapabilityPolicy `json:"policy"`
	CreatedAt time.Time              `json:"createdAt"`
}
