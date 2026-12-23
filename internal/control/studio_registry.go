package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/template"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"gopkg.in/yaml.v3"
)

const (
	maxStudioRegistrationBytes = 256 << 10
	maxStudioDeclarationBytes  = 64 << 10
	maxStudioAssetIndexBytes   = 64 << 10
	maxStudioGrants            = 128
	maxStudioRules             = 128
	maxStudioIndexFiles        = 256
)

var (
	studioIdentifierPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	studioServiceNamePattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	studioTokenEnvPattern    = regexp.MustCompile(`^STUDIO_APP_[A-Z0-9_]+_TOKEN$`)
	studioHexDigestPattern   = regexp.MustCompile(`^[a-f0-9]{64}$`)
	studioParamNamePattern   = regexp.MustCompile(`^[A-Za-z0-9_]{1,64}$`)
	studioEntryCharsPattern  = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
	studioMCPToolPattern     = regexp.MustCompile(`^[a-z][a-z0-9_-]*\.[a-z0-9][a-z0-9._-]*$`)
	studioMCPPolicyPattern   = regexp.MustCompile(`^[a-z][a-z0-9_-]*\.[a-z0-9._-]*\*?$`)
)

type studioRegistrationFile struct {
	AppAPIPolicyRef string                       `json:"appApiPolicyRef"`
	Backend         domain.StudioBackend         `json:"backend"`
	Grants          []string                     `json:"grants"`
	Rules           []domain.StudioRule          `json:"rules"`
	InstanceEntries []domain.StudioInstanceEntry `json:"instanceEntries,omitempty"`
	MCP             *domain.StudioMCP            `json:"mcp,omitempty"`
}

type studioAssetIndexFile struct {
	SchemaVersion int               `json:"schemaVersion"`
	Files         map[string]string `json:"files"`
}

type studioDashboardDeclarationFile struct {
	SchemaVersion int    `json:"schemaVersion"`
	AppID         string `json:"appId"`
	AppVersion    string `json:"appVersion"`
	Dashboard     *struct {
		EntryRef             string   `json:"entryRef"`
		ArtifactDigest       string   `json:"artifactDigest"`
		Adapter              string   `json:"adapter"`
		SDKMajor             int      `json:"sdkMajor"`
		MinimumSDKVersion    string   `json:"minimumSdkVersion"`
		RequiredCapabilities []string `json:"requiredCapabilities"`
		OptionalCapabilities []string `json:"optionalCapabilities"`
		AppAPIPolicyRef      string   `json:"appApiPolicyRef"`
		KeepAlive            bool     `json:"keepAlive"`
		OwnsBreadcrumb       bool     `json:"ownsBreadcrumb,omitempty"`
	} `json:"dashboard"`
}

type studioNavigationDeclarationFile struct {
	SchemaVersion  int    `json:"schemaVersion"`
	AppID          string `json:"appId"`
	AppVersion     string `json:"appVersion"`
	ArtifactDigest string `json:"artifactDigest"`
	Entry          *struct {
		EntryID       string `json:"entryId"`
		Title         string `json:"title"`
		IconRef       string `json:"iconRef"`
		Route         string `json:"route"`
		AccessRuleRef string `json:"accessRuleRef"`
		Children      []struct {
			EntryID       string `json:"entryId"`
			Title         string `json:"title"`
			Route         string `json:"route"`
			AccessRuleRef string `json:"accessRuleRef"`
			Order         int    `json:"order"`
		} `json:"children,omitempty"`
	} `json:"entry"`
}

type PutStudioCapabilityPolicyInput struct {
	AllowedGrants   []string `json:"allowedGrants"`
	AllowedServices []string `json:"allowedServices"`
	AllowedMCPTools []string `json:"allowedMcpTools"`
	AllowNavigation bool     `json:"allowNavigation"`
}

func (s *Service) ListStudioCapabilityPolicies(ctx context.Context, subject string) ([]domain.StudioCapabilityPolicy, error) {
	if err := s.requireOperationsRole(ctx, subject, "app_ops_admin"); err != nil {
		return nil, err
	}
	return s.repository.ListStudioCapabilityPolicies(ctx)
}

func (s *Service) GetStudioCapabilityPolicy(ctx context.Context, subject, appID string) (domain.StudioCapabilityPolicy, error) {
	if err := s.requireOperationsRole(ctx, subject, "app_ops_admin"); err != nil {
		return domain.StudioCapabilityPolicy{}, err
	}
	appID = strings.TrimSpace(appID)
	if !appIDPattern.MatchString(appID) {
		return domain.StudioCapabilityPolicy{}, domain.NewError(400, "app_id_invalid", "应用 ID 格式无效")
	}
	policy, ok, err := s.repository.StudioCapabilityPolicy(ctx, appID)
	if err != nil {
		return domain.StudioCapabilityPolicy{}, err
	}
	if !ok {
		return domain.StudioCapabilityPolicy{}, domain.NewError(404, "STUDIO_POLICY_NOT_FOUND", "未配置该应用的 Studio 能力上限白名单")
	}
	return policy, nil
}

func (s *Service) PutStudioCapabilityPolicy(ctx context.Context, subject, appID string, input PutStudioCapabilityPolicyInput) (domain.StudioCapabilityPolicy, error) {
	if err := s.requireOperationsRole(ctx, subject, "app_ops_admin"); err != nil {
		return domain.StudioCapabilityPolicy{}, err
	}
	appID = strings.TrimSpace(appID)
	if !appIDPattern.MatchString(appID) {
		return domain.StudioCapabilityPolicy{}, domain.NewError(400, "app_id_invalid", "应用 ID 格式无效")
	}
	grants, err := normalizeUniquePatterns(input.AllowedGrants, maxStudioGrants, func(v string) bool {
		return studioIdentifierPattern.MatchString(v)
	}, "STUDIO_POLICY_INVALID", "allowedGrants 包含无效或重复项")
	if err != nil {
		return domain.StudioCapabilityPolicy{}, err
	}
	services, err := normalizeUniquePatterns(input.AllowedServices, 32, func(v string) bool {
		return studioServiceNamePattern.MatchString(v)
	}, "STUDIO_POLICY_INVALID", "allowedServices 包含无效或重复的服务名")
	if err != nil {
		return domain.StudioCapabilityPolicy{}, err
	}
	tools, err := normalizeUniquePatterns(input.AllowedMCPTools, 256, validMCPToolPolicyPattern, "STUDIO_POLICY_INVALID", "allowedMcpTools 包含无效或重复的工具名规则")
	if err != nil {
		return domain.StudioCapabilityPolicy{}, err
	}

	existing, err := s.repository.ListStudioCapabilityPolicies(ctx)
	if err != nil {
		return domain.StudioCapabilityPolicy{}, err
	}
	for _, other := range existing {
		if other.AppID == appID {
			continue
		}
		for _, candidate := range tools {
			for _, occupied := range other.AllowedMCPTools {
				if mcpToolPatternsOverlap(candidate, occupied) {
					return domain.StudioCapabilityPolicy{}, domain.NewError(
						409,
						"STUDIO_MCP_TOOL_OVERLAP",
						fmt.Sprintf("MCP 工具规则 %q 与应用 %q 的规则 %q 重叠", candidate, other.AppID, occupied),
					)
				}
			}
		}
	}

	return s.repository.UpsertStudioCapabilityPolicy(ctx, domain.StudioCapabilityPolicy{
		AppID:           appID,
		AllowedGrants:   grants,
		AllowedServices: services,
		AllowedMCPTools: tools,
		AllowNavigation: input.AllowNavigation,
	}, subject)
}

func (s *Service) ListStudioCapabilityPolicyAudit(ctx context.Context, subject, appID string) ([]domain.StudioCapabilityPolicyAuditEvent, error) {
	if err := s.requireOperationsRole(ctx, subject, "app_ops_admin"); err != nil {
		return nil, err
	}
	appID = strings.TrimSpace(appID)
	if appID != "" && !appIDPattern.MatchString(appID) {
		return nil, domain.NewError(400, "app_id_invalid", "应用 ID 格式无效")
	}
	return s.repository.ListStudioCapabilityPolicyAudit(ctx, appID)
}

func normalizeUniquePatterns(raw []string, limit int, valid func(string) bool, errCode, errMsg string) ([]string, error) {
	if len(raw) > limit {
		return nil, domain.NewError(422, errCode, errMsg)
	}
	out := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, item := range raw {
		trimmed := strings.TrimSpace(item)
		if !valid(trimmed) || seen[trimmed] {
			return nil, domain.NewError(422, errCode, errMsg)
		}
		seen[trimmed] = true
		out = append(out, trimmed)
	}
	return out, nil
}

func validMCPToolPolicyPattern(pattern string) bool {
	if pattern == "" || len(pattern) > 128 {
		return false
	}
	if strings.Contains(pattern, "*") {
		if !strings.HasSuffix(pattern, "*") || strings.Count(pattern, "*") != 1 {
			return false
		}
		prefix := strings.TrimSuffix(pattern, "*")
		// Require a domain dot before the wildcard so an app cannot claim "*".
		if !strings.Contains(prefix, ".") || strings.HasPrefix(prefix, ".") {
			return false
		}
		return studioMCPPolicyPattern.MatchString(pattern)
	}
	return studioMCPToolPattern.MatchString(pattern)
}

func mcpToolMatchesPattern(toolName, pattern string) bool {
	if strings.HasSuffix(pattern, "*") {
		return strings.HasPrefix(toolName, strings.TrimSuffix(pattern, "*"))
	}
	return toolName == pattern
}

func mcpToolPatternsOverlap(a, b string) bool {
	aWild := strings.HasSuffix(a, "*")
	bWild := strings.HasSuffix(b, "*")
	switch {
	case !aWild && !bWild:
		return a == b
	case aWild && !bWild:
		return strings.HasPrefix(b, strings.TrimSuffix(a, "*"))
	case !aWild && bWild:
		return strings.HasPrefix(a, strings.TrimSuffix(b, "*"))
	default:
		pa := strings.TrimSuffix(a, "*")
		pb := strings.TrimSuffix(b, "*")
		return strings.HasPrefix(pa, pb) || strings.HasPrefix(pb, pa)
	}
}

func sha256Digest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func decodeStrictJSON(raw []byte, limit int, dst any) error {
	if len(raw) == 0 || len(raw) > limit {
		return errors.New("size")
	}
	if err := checkDuplicateJSONKeys(raw); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("trailing")
	}
	return nil
}

func checkDuplicateJSONKeys(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	return scanJSONValue(dec)
}

func scanJSONValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := make(map[string]bool)
		for dec.More() {
			k, err := dec.Token()
			if err != nil {
				return err
			}
			key, ok := k.(string)
			if !ok || seen[key] {
				return errors.New("duplicate key")
			}
			seen[key] = true
			if err := scanJSONValue(dec); err != nil {
				return err
			}
		}
		_, err := dec.Token()
		return err
	case '[':
		for dec.More() {
			if err := scanJSONValue(dec); err != nil {
				return err
			}
		}
		_, err := dec.Token()
		return err
	default:
		return nil
	}
}

func hasStudioFiles(files map[string][]byte) bool {
	for name := range files {
		if strings.HasPrefix(name, "studio/") {
			return true
		}
	}
	return false
}

func extractAndValidateStudioPackage(
	appID, marketVersion string,
	files map[string][]byte,
	meta chartMetadataYAML,
	policy *domain.StudioCapabilityPolicy,
	allPolicies []domain.StudioCapabilityPolicy,
) (*domain.AppVersionStudio, error) {
	if !hasStudioFiles(files) {
		return nil, nil
	}

	allowedFiles := map[string]bool{
		"studio/registration.json":           true,
		"studio/dashboard-declaration.json":  true,
		"studio/asset-index.json":            true,
		"studio/navigation-declaration.json": true,
	}
	for name := range files {
		if strings.HasPrefix(name, "studio/") && !allowedFiles[name] {
			return nil, domain.NewError(422, "STUDIO_ARCHIVE_INVALID", "studio/ 目录包含未受支持的文件："+name)
		}
	}

	regBytes, hasReg := files["studio/registration.json"]
	declBytes, hasDecl := files["studio/dashboard-declaration.json"]
	indexBytes, hasIndex := files["studio/asset-index.json"]
	navBytes, hasNav := files["studio/navigation-declaration.json"]
	if !hasReg || !hasDecl || !hasIndex {
		return nil, domain.NewError(422, "STUDIO_FILES_INCOMPLETE", "Chart 包 studio/ 目录必须包含 registration.json、dashboard-declaration.json 与 asset-index.json")
	}

	if policy == nil {
		return nil, domain.NewError(422, "STUDIO_POLICY_MISSING", "应用未配置 Studio 能力上限白名单，禁止登记包内 studio/ 声明")
	}

	var reg studioRegistrationFile
	if err := decodeStrictJSON(regBytes, maxStudioRegistrationBytes, &reg); err != nil {
		return nil, domain.NewError(422, "STUDIO_REGISTRATION_INVALID", "studio/registration.json 格式无效、超限或包含禁止字段")
	}
	if !studioIdentifierPattern.MatchString(reg.AppAPIPolicyRef) || reg.Grants == nil || reg.Rules == nil || len(reg.Grants) > maxStudioGrants || len(reg.Rules) > maxStudioRules {
		return nil, domain.NewError(422, "STUDIO_REGISTRATION_INVALID", "studio/registration.json 缺少必填字段或超出条目上限")
	}

	var assetIndex studioAssetIndexFile
	if err := decodeStrictJSON(indexBytes, maxStudioAssetIndexBytes, &assetIndex); err != nil || assetIndex.SchemaVersion != 1 || len(assetIndex.Files) == 0 || len(assetIndex.Files) > maxStudioIndexFiles {
		return nil, domain.NewError(422, "STUDIO_ASSET_INDEX_INVALID", "studio/asset-index.json 无效或超出上限")
	}
	for name, digestHex := range assetIndex.Files {
		if name == "navigation-declaration.json" || strings.HasSuffix(name, "/navigation-declaration.json") {
			return nil, domain.NewError(422, "STUDIO_ASSET_INDEX_INVALID", "navigation-declaration.json 不得进入 asset-index.json")
		}
		if !studioEntryCharsPattern.MatchString(name) || !validStudioPath("/"+name) || !studioHexDigestPattern.MatchString(digestHex) {
			return nil, domain.NewError(422, "STUDIO_ASSET_INDEX_INVALID", "studio/asset-index.json 包含无效路径或摘要")
		}
	}
	// artifactDigest is strictly computed from the raw bytes of studio/asset-index.json.
	artifactDigest := sha256Digest(indexBytes)

	var dashDecl studioDashboardDeclarationFile
	if err := decodeStrictJSON(declBytes, maxStudioDeclarationBytes, &dashDecl); err != nil || dashDecl.SchemaVersion != 1 || dashDecl.Dashboard == nil {
		return nil, domain.NewError(422, "STUDIO_DECLARATION_INVALID", "studio/dashboard-declaration.json 格式无效")
	}
	if dashDecl.AppID != appID || dashDecl.AppVersion != marketVersion || dashDecl.Dashboard.ArtifactDigest != artifactDigest || dashDecl.Dashboard.AppAPIPolicyRef != reg.AppAPIPolicyRef {
		return nil, domain.NewError(422, "STUDIO_DECLARATION_MISMATCH", "studio/dashboard-declaration.json 与版本、策略或 asset-index.json 摘要不一致")
	}
	if !strings.HasPrefix(dashDecl.Dashboard.EntryRef, reg.Backend.AssetPrefix) {
		return nil, domain.NewError(422, "STUDIO_DECLARATION_MISMATCH", "dashboard entryRef 未匹配 backend.assetPrefix")
	}
	entryAsset := strings.TrimPrefix(dashDecl.Dashboard.EntryRef, reg.Backend.AssetPrefix)
	if _, ok := assetIndex.Files[entryAsset]; !ok {
		return nil, domain.NewError(422, "STUDIO_DECLARATION_MISMATCH", "dashboard entryRef 未在 asset-index.json 中索引")
	}
	declarationDigest := sha256Digest(declBytes)

	// Extract rendered Services from the Chart templates and enforce both chart ownership and policy ceiling.
	chartServices, err := extractRenderedChartServices(files, meta)
	if err != nil {
		return nil, domain.NewError(422, "STUDIO_CHART_RENDER_INVALID", "无法核对 Chart 模板中的 Service 归属："+err.Error())
	}
	backendService, ok := parseStudioBackendOriginService(reg.Backend)
	if !ok {
		return nil, domain.NewError(422, "STUDIO_BACKEND_INVALID", "backend 字段不符合受控 Service 地址与路径契约")
	}
	if !chartServices[backendService] || !slices.Contains(policy.AllowedServices, backendService) {
		return nil, domain.NewError(422, "STUDIO_BACKEND_FORBIDDEN", fmt.Sprintf("backend.origin 指向的 Service %q 不在本应用 Chart 渲染结果或能力白名单中", backendService))
	}

	// Validate grants against uniqueness and policy ceiling.
	seenGrants := make(map[string]bool, len(reg.Grants))
	for _, grant := range reg.Grants {
		if !studioIdentifierPattern.MatchString(grant) || seenGrants[grant] {
			return nil, domain.NewError(422, "STUDIO_REGISTRATION_INVALID", "grants 包含无效或重复能力")
		}
		seenGrants[grant] = true
		if !slices.Contains(policy.AllowedGrants, grant) {
			return nil, domain.NewError(422, "STUDIO_GRANT_FORBIDDEN", fmt.Sprintf("grant %q 超出应用 %q 的能力上限白名单", grant, appID))
		}
	}

	if !validStudioRules(reg.Rules) {
		return nil, domain.NewError(422, "STUDIO_RULES_INVALID", "studio/registration.json 中的 rules 格式无效或存在重叠路由")
	}
	if !validStudioInstanceEntries(reg.InstanceEntries) {
		return nil, domain.NewError(422, "STUDIO_RULES_INVALID", "studio/registration.json 中的 instanceEntries 无效")
	}

	var navReg *domain.StudioNavigationRegistration
	if hasNav {
		if !policy.AllowNavigation {
			return nil, domain.NewError(422, "STUDIO_NAVIGATION_FORBIDDEN", fmt.Sprintf("应用 %q 不允许登记左侧常驻导航声明", appID))
		}
		var navDecl studioNavigationDeclarationFile
		if err := decodeStrictJSON(navBytes, maxStudioDeclarationBytes, &navDecl); err != nil || (navDecl.SchemaVersion != 1 && navDecl.SchemaVersion != 2) || navDecl.Entry == nil {
			return nil, domain.NewError(422, "STUDIO_NAVIGATION_INVALID", "studio/navigation-declaration.json 格式无效")
		}
		if navDecl.AppID != appID || navDecl.AppVersion != marketVersion || navDecl.ArtifactDigest != artifactDigest {
			return nil, domain.NewError(422, "STUDIO_NAVIGATION_MISMATCH", "studio/navigation-declaration.json 与版本或 asset-index.json 摘要不一致")
		}
		if navDecl.SchemaVersion == 1 && len(navDecl.Entry.Children) > 0 {
			return nil, domain.NewError(422, "STUDIO_NAVIGATION_INVALID", "v1 导航声明不允许包含 children")
		}
		if !studioIdentifierPattern.MatchString(navDecl.Entry.EntryID) || strings.TrimSpace(navDecl.Entry.Title) == "" || !studioIdentifierPattern.MatchString(navDecl.Entry.AccessRuleRef) {
			return nil, domain.NewError(422, "STUDIO_NAVIGATION_INVALID", "导航入口标识、标题或权限规则无效")
		}
		navReg = &domain.StudioNavigationRegistration{
			AppID:             appID,
			AppVersion:        marketVersion,
			ArtifactDigest:    artifactDigest,
			DeclarationDigest: sha256Digest(navBytes),
			Declaration:       append(json.RawMessage(nil), navBytes...),
			DeclarationBytes:  append([]byte(nil), navBytes...),
		}
	}

	var mcpReg *domain.StudioMCP
	if reg.MCP != nil {
		svc := strings.TrimSpace(reg.MCP.Service)
		if !studioServiceNamePattern.MatchString(svc) || !chartServices[svc] || !slices.Contains(policy.AllowedServices, svc) {
			return nil, domain.NewError(422, "STUDIO_BACKEND_FORBIDDEN", fmt.Sprintf("mcp.service %q 不在本应用 Chart 渲染结果或能力白名单中", svc))
		}
		if len(reg.MCP.Tools) == 0 || len(reg.MCP.Tools) > 256 {
			return nil, domain.NewError(422, "STUDIO_MCP_TOOL_FORBIDDEN", "mcp.tools 不能为空且最多 256 项")
		}
		seenTools := make(map[string]bool, len(reg.MCP.Tools))
		tools := make([]string, 0, len(reg.MCP.Tools))
		for _, tool := range reg.MCP.Tools {
			tName := strings.TrimSpace(tool)
			if !studioMCPToolPattern.MatchString(tName) || seenTools[tName] {
				return nil, domain.NewError(422, "STUDIO_MCP_TOOL_FORBIDDEN", fmt.Sprintf("mcp.tools 包含无效或重复工具名 %q", tool))
			}
			seenTools[tName] = true
			if !matchesAnyMCPPolicy(tName, policy.AllowedMCPTools) {
				return nil, domain.NewError(422, "STUDIO_MCP_TOOL_FORBIDDEN", fmt.Sprintf("MCP 工具 %q 超出应用 %q 的工具名白名单", tName, appID))
			}
			for _, other := range allPolicies {
				if other.AppID == appID {
					continue
				}
				if matchesAnyMCPPolicy(tName, other.AllowedMCPTools) {
					return nil, domain.NewError(422, "STUDIO_MCP_TOOL_FORBIDDEN", fmt.Sprintf("MCP 工具 %q 与应用 %q 的白名单冲突", tName, other.AppID))
				}
			}
			tools = append(tools, tName)
		}
		mcpReg = &domain.StudioMCP{
			Service: svc,
			Tools:   tools,
		}
	}

	studio := &domain.AppVersionStudio{
		SchemaVersion: 1,
		Dashboard: &domain.StudioDashboardRegistration{
			AppID:             appID,
			AppVersion:        marketVersion,
			DeclarationDigest: declarationDigest,
			ArtifactDigest:    artifactDigest,
			AppAPIPolicyRef:   reg.AppAPIPolicyRef,
			Backend:           reg.Backend,
			Grants:            slices.Clone(reg.Grants),
			Rules:             slices.Clone(reg.Rules),
			InstanceEntries:   slices.Clone(reg.InstanceEntries),
		},
		DashboardDeclaration:      append(json.RawMessage(nil), declBytes...),
		DashboardDeclarationBytes: append([]byte(nil), declBytes...),
		Navigation:                navReg,
		MCP:                       mcpReg,
	}
	digestRaw, err := json.Marshal(studio)
	if err != nil {
		return nil, domain.NewError(500, "STUDIO_ENCODE_FAILED", "计算 Studio 登记摘要失败")
	}
	studio.Digest = sha256Digest(digestRaw)
	return studio, nil
}

func matchesAnyMCPPolicy(toolName string, patterns []string) bool {
	for _, p := range patterns {
		if mcpToolMatchesPattern(toolName, p) {
			return true
		}
	}
	return false
}

func studioEqual(a, b *domain.AppVersionStudio) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.Digest == b.Digest
}

func parseStudioBackendOriginService(b domain.StudioBackend) (string, bool) {
	u, err := url.Parse(b.Origin)
	if err != nil {
		return "", false
	}
	if strings.Contains(u.Host, ":") {
		port, err := strconv.Atoi(u.Port())
		if err != nil || port < 1 || port > 65535 || strconv.Itoa(port) != u.Port() {
			return "", false
		}
	}
	host := u.Hostname()
	labels := strings.Split(host, ".")
	if len(labels) != 5 || labels[1] != "verdantflare-app" || labels[2] != "svc" || labels[3] != "cluster" || labels[4] != "local" {
		return "", false
	}
	service := labels[0]
	if !studioServiceNamePattern.MatchString(service) {
		return "", false
	}
	ok := (u.Scheme == "http" || u.Scheme == "https") &&
		u.User == nil && u.Path == "" && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" &&
		!strings.ContainsAny(b.Origin, "\\ \t\r\n#?") &&
		studioTokenEnvPattern.MatchString(b.TokenEnv) &&
		validStudioPath(b.DeclarationPath) && validStudioPath(b.IndexPath) &&
		!strings.Contains(b.DeclarationPath+b.IndexPath+b.AssetPath, ":") &&
		strings.HasSuffix(b.AssetPath, "/") && validStudioPath(strings.TrimSuffix(b.AssetPath, "/")) &&
		strings.HasSuffix(b.AssetPrefix, "/") && studioEntryCharsPattern.MatchString(b.AssetPrefix) && validStudioPath("/"+strings.TrimSuffix(b.AssetPrefix, "/"))
	if !ok {
		return "", false
	}
	return service, true
}

func validStudioPath(p string) bool {
	if !strings.HasPrefix(p, "/") || len(p) > 512 || strings.ContainsAny(p, "?#\\ \t\r\n%") {
		return false
	}
	if p == "/" {
		return true
	}
	if strings.HasSuffix(p, "/") || strings.Contains(p, "//") {
		return false
	}
	for _, seg := range strings.Split(p[1:], "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
		if strings.HasPrefix(seg, ":") {
			if !studioParamNamePattern.MatchString(seg[1:]) {
				return false
			}
			continue
		}
		if strings.Contains(seg, ":") {
			return false
		}
		for _, r := range seg {
			if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-') {
				return false
			}
		}
	}
	return true
}

func validStudioRules(rules []domain.StudioRule) bool {
	if len(rules) > maxStudioRules {
		return false
	}
	for i, r := range rules {
		if !slices.Contains([]string{"GET", "POST", "PUT", "PATCH", "DELETE"}, r.Method) ||
			!validStudioPath(r.Path) || !validStudioPath(r.UpstreamPath) ||
			r.MaxBody < 0 || r.MaxBody > (4<<20) || (r.Method == "GET" && r.MaxBody != 0) ||
			(r.TimeoutSeconds != 0 && (r.TimeoutSeconds < 1 || r.TimeoutSeconds > 60)) ||
			!sameStudioRuleParams(r.Path, r.UpstreamPath) {
			return false
		}
		for j := i + 1; j < len(rules); j++ {
			if rules[j].Method == r.Method && studioPathsOverlap(r.Path, rules[j].Path) {
				return false
			}
		}
	}
	return true
}

func sameStudioRuleParams(p1, p2 string) bool {
	extract := func(p string) (map[string]bool, bool) {
		out := make(map[string]bool)
		for _, part := range strings.Split(p, "/") {
			if strings.HasPrefix(part, ":") {
				name := strings.TrimPrefix(part, ":")
				if !studioParamNamePattern.MatchString(name) || out[name] {
					return nil, false
				}
				out[name] = true
			} else if strings.Contains(part, ":") {
				return nil, false
			}
		}
		return out, true
	}
	a, okA := extract(p1)
	b, okB := extract(p2)
	if !okA || !okB || len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

func studioPathsOverlap(a, b string) bool {
	pa := strings.Split(a, "/")
	pb := strings.Split(b, "/")
	if len(pa) != len(pb) {
		return false
	}
	for i := range pa {
		if strings.HasPrefix(pa[i], ":") || strings.HasPrefix(pb[i], ":") {
			continue
		}
		if pa[i] != pb[i] {
			return false
		}
	}
	return true
}

func validStudioInstanceEntries(entries []domain.StudioInstanceEntry) bool {
	if len(entries) > 32 {
		return false
	}
	seen := make(map[string]bool, len(entries))
	for _, e := range entries {
		if !e.PublicAssets || !studioIdentifierPattern.MatchString(e.EntryID) || seen[e.EntryID] ||
			!imageDigestPattern.MatchString(e.ArtifactDigest) ||
			!validStudioPath(e.ResolvePath) || strings.Contains(e.ResolvePath, ":") ||
			!validStudioPath(e.IndexPath) || strings.Contains(e.IndexPath, ":") ||
			!strings.HasSuffix(e.AssetPath, "/") || !validStudioPath(strings.TrimSuffix(e.AssetPath, "/")) ||
			!studioEntryCharsPattern.MatchString(e.EntryRef) || !validStudioPath("/"+e.EntryRef) ||
			!validStudioRules(e.Rules) {
			return false
		}
		seen[e.EntryID] = true
	}
	return true
}

// extractRenderedChartServices renders the chart's templates with its bundled
// values.yaml using a restricted read-only template engine and returns the set
// of Kubernetes Service metadata.name values declared by the Chart.
func extractRenderedChartServices(files map[string][]byte, meta chartMetadataYAML) (map[string]bool, error) {
	valuesMap := map[string]any{}
	if rawValues, ok := files["values.yaml"]; ok && len(bytes.TrimSpace(rawValues)) > 0 {
		if err := yaml.Unmarshal(rawValues, &valuesMap); err != nil {
			return nil, errors.New("values.yaml 解析失败")
		}
	}
	root := template.New("chart")
	var funcMap template.FuncMap
	funcMap = template.FuncMap{
		"default": func(def, val any) any {
			if isTemplateEmpty(val) {
				return def
			}
			return val
		},
		"quote": func(v any) string {
			return strconv.Quote(fmt.Sprint(v))
		},
		"squote": func(v any) string {
			return "'" + strings.ReplaceAll(fmt.Sprint(v), "'", "''") + "'"
		},
		"trim":       strings.TrimSpace,
		"trimSuffix": func(suffix, s string) string { return strings.TrimSuffix(s, suffix) },
		"trimPrefix": func(prefix, s string) string { return strings.TrimPrefix(s, prefix) },
		"lower":      strings.ToLower,
		"upper":      strings.ToUpper,
		"replace":    func(old, newStr, s string) string { return strings.ReplaceAll(s, old, newStr) },
		"trunc": func(c int, s string) string {
			if c >= 0 && len(s) > c {
				return s[:c]
			}
			return s
		},
		"indent": func(spaces int, s string) string {
			pad := strings.Repeat(" ", max(0, spaces))
			return pad + strings.ReplaceAll(s, "\n", "\n"+pad)
		},
		"nindent": func(spaces int, s string) string {
			pad := strings.Repeat(" ", max(0, spaces))
			return "\n" + pad + strings.ReplaceAll(s, "\n", "\n"+pad)
		},
		"toYaml": func(v any) string {
			raw, err := yaml.Marshal(v)
			if err != nil {
				return ""
			}
			return strings.TrimSuffix(string(raw), "\n")
		},
		"toJson": func(v any) string {
			raw, err := json.Marshal(v)
			if err != nil {
				return ""
			}
			return string(raw)
		},
		"b64enc": func(s string) string {
			return base64.StdEncoding.EncodeToString([]byte(s))
		},
		"include": func(name string, data any) (string, error) {
			var buf bytes.Buffer
			if err := root.ExecuteTemplate(&buf, name, data); err != nil {
				return "", err
			}
			return buf.String(), nil
		},
		"tpl": func(tplStr string, data any) (string, error) {
			t, err := root.Clone()
			if err != nil {
				return "", err
			}
			t, err = t.New("inline").Parse(tplStr)
			if err != nil {
				return "", err
			}
			var buf bytes.Buffer
			if err := t.Execute(&buf, data); err != nil {
				return "", err
			}
			return buf.String(), nil
		},
		"required": func(msg string, val any) (any, error) {
			if isTemplateEmpty(val) {
				return nil, errors.New(msg)
			}
			return val, nil
		},
		"empty": isTemplateEmpty,
		"ternary": func(tVal, fVal any, cond bool) any {
			if cond {
				return tVal
			}
			return fVal
		},
		"dict": func(values ...any) map[string]any {
			m := make(map[string]any, len(values)/2)
			for i := 0; i+1 < len(values); i += 2 {
				m[fmt.Sprint(values[i])] = values[i+1]
			}
			return m
		},
		"list": func(values ...any) []any { return values },
		"hasKey": func(m map[string]any, k string) bool {
			_, ok := m[k]
			return ok
		},
		"coalesce": func(vals ...any) any {
			for _, v := range vals {
				if !isTemplateEmpty(v) {
					return v
				}
			}
			return nil
		},
		"dig": func(args ...any) any {
			if len(args) < 2 {
				return nil
			}
			def := args[len(args)-2]
			cur := args[len(args)-1]
			for _, keyArg := range args[:len(args)-2] {
				key := fmt.Sprint(keyArg)
				m, ok := cur.(map[string]any)
				if !ok {
					return def
				}
				next, exists := m[key]
				if !exists || next == nil {
					return def
				}
				cur = next
			}
			return cur
		},
		"kindIs": func(want string, val any) bool {
			if val == nil {
				return want == "invalid"
			}
			switch val.(type) {
			case string:
				return want == "string"
			case bool:
				return want == "bool"
			case int, int64, float64:
				return want == "int" || want == "int64" || want == "float64"
			case map[string]any:
				return want == "map"
			case []any:
				return want == "slice"
			default:
				return false
			}
		},
		"sha256sum": func(s string) string {
			sum := sha256.Sum256([]byte(s))
			return hex.EncodeToString(sum[:])
		},
	}
	root = root.Funcs(funcMap).Option("missingkey=zero")

	// Parse helper templates first.
	for name, raw := range files {
		if strings.HasPrefix(name, "templates/") && strings.HasSuffix(name, ".tpl") {
			if _, err := root.New(name).Parse(string(raw)); err != nil {
				return nil, fmt.Errorf("helper %s: %w", name, err)
			}
		}
	}

	ctxData := map[string]any{
		"Values": valuesMap,
		"Chart": map[string]any{
			"Name":       meta.Name,
			"Version":    meta.Version,
			"AppVersion": meta.AppVersion,
		},
		"Release": map[string]any{
			"Name":      meta.Name,
			"Namespace": "verdantflare-app",
			"Service":   "Helm",
		},
	}

	services := make(map[string]bool)
	for name, raw := range files {
		if !strings.HasPrefix(name, "templates/") {
			continue
		}
		ext := strings.ToLower(path.Ext(name))
		if ext != ".yaml" && ext != ".yml" {
			continue
		}
		// Only render files that can declare a Service (or try rendering all yaml templates).
		if !bytes.Contains(raw, []byte("Service")) {
			continue
		}
		rendered := string(raw)
		if strings.Contains(rendered, "{{") {
			t, err := root.Clone()
			if err != nil {
				return nil, err
			}
			t, err = t.New(name).Parse(rendered)
			if err != nil {
				return nil, fmt.Errorf("template %s: %w", name, err)
			}
			var buf bytes.Buffer
			if err := t.Execute(&buf, ctxData); err != nil {
				return nil, fmt.Errorf("render %s: %w", name, err)
			}
			rendered = buf.String()
		}
		dec := yaml.NewDecoder(strings.NewReader(rendered))
		for {
			var doc struct {
				Kind     string `yaml:"kind"`
				Metadata struct {
					Name string `yaml:"name"`
				} `yaml:"metadata"`
			}
			err := dec.Decode(&doc)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return nil, fmt.Errorf("yaml %s: %w", name, err)
			}
			if doc.Kind == "Service" && studioServiceNamePattern.MatchString(strings.TrimSpace(doc.Metadata.Name)) {
				services[strings.TrimSpace(doc.Metadata.Name)] = true
			}
		}
	}
	return services, nil
}

func isTemplateEmpty(v any) bool {
	if v == nil {
		return true
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x) == ""
	case bool:
		return !x
	case int:
		return x == 0
	case int64:
		return x == 0
	case float64:
		return x == 0
	case []any:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	default:
		return false
	}
}
