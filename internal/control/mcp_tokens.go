package control

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

const mcpTokenPrefix = "vfhub_"
const MCPTokenPurposeApp = "app_publish"
const MCPTokenPurposeModel = "model_publish"

// MCPTokenPurposeSkill tokens work only on the skill publishing MCP entry.
const MCPTokenPurposeSkill = "skill_publish"
const MCPTokenPurposeAsset = "asset_publish"

type CreateMCPTokenInput struct {
	AssetUploadLimitMiB *int       `json:"assetUploadLimitMiB,omitempty"`
	Scopes              []string   `json:"scopes,omitempty"`
	ExpiresAt           *time.Time `json:"expiresAt,omitempty"`
	Name                string     `json:"name"`
	ExpiresInDays       int        `json:"expiresInDays,omitempty"`
	Purpose             string     `json:"purpose,omitempty"`
}

type MCPIdentity struct {
	AssetUploadLimitMiB int
	Scopes              []string
	Subject             string
	Purpose             string
	TokenID             string
}

func mcpTokenPurpose(value string) (string, string, error) {
	if value == "" || value == MCPTokenPurposeApp {
		return MCPTokenPurposeApp, MCPTokenPurposeApp, nil
	}
	if value == MCPTokenPurposeModel {
		return MCPTokenPurposeModel, MCPTokenPurposeModel, nil
	}
	if value == MCPTokenPurposeAsset {
		return MCPTokenPurposeAsset, MCPTokenPurposeAsset, nil
	}
	if value == MCPTokenPurposeSkill {
		return MCPTokenPurposeSkill, MCPTokenPurposeSkill, nil
	}
	return "", "", domain.NewError(400, "mcp_token_purpose_invalid", "不支持的 MCP 令牌用途")
}

type CreateMCPTokenResult struct {
	domain.MCPToken
	Secret string `json:"secret"`
}

// requireMCPPurposeRole checks the role a token purpose needs. Skill tokens
// also need an unfrozen organization, like the skill operations page.
func (s *Service) requireMCPPurposeRole(ctx context.Context, subject, purpose, role string) error {
	if purpose == MCPTokenPurposeAsset {
		_, err := s.requireAssetOperator(ctx, subject)
		return err
	}
	if purpose == MCPTokenPurposeSkill {
		_, err := s.requireSkillOperator(ctx, subject)
		return err
	}
	return s.requireOperationsRole(ctx, subject, role)
}

// MCP tokens reuse the Hub operations role: whoever may publish from the Hub
// operations page may issue a token that publishes on their behalf.
func (s *Service) ListMCPTokens(ctx context.Context, subject, purposeInput string) ([]domain.MCPToken, error) {
	org, _, _, err := s.activeOrganization(ctx, subject)
	if err != nil {
		return nil, err
	}
	purpose := purposeInput
	if purposeInput != "all" {
		var role string
		purpose, role, err = mcpTokenPurpose(purposeInput)
		if err != nil {
			return nil, err
		}
		if err := s.requireMCPPurposeRole(ctx, subject, purpose, role); err != nil {
			return nil, err
		}
	}
	tokens, err := s.repository.ListMCPTokens(ctx, subject)
	if err != nil {
		return nil, err
	}
	filtered := make([]domain.MCPToken, 0, len(tokens))
	for _, token := range tokens {
		if (token.OrganizationID == "" || token.OrganizationID == org.OrganizationID) && (purpose == "all" || slices.Contains(token.Scopes, purpose)) {
			filtered = append(filtered, token)
		}
	}
	return filtered, nil
}

func (s *Service) validateTokenScopes(ctx context.Context, subject string, scopes []string) error {
	if len(scopes) == 0 || len(scopes) > 4 {
		return domain.NewError(400, "mcp_token_scopes_invalid", "请指定一至四项业务权限")
	}
	for i, scope := range scopes {
		if scope == "" || slices.Contains(scopes[:i], scope) {
			return domain.NewError(400, "mcp_token_scopes_invalid", "权限不得为空或重复")
		}
		_, role, err := mcpTokenPurpose(scope)
		if err != nil {
			return err
		}
		if err := s.requireMCPPurposeRole(ctx, subject, scope, role); err != nil {
			return err
		}
	}
	return nil
}

func validateAssetUploadLimit(scopes []string, limit *int) error {
	if limit != nil && (!slices.Contains(scopes, MCPTokenPurposeAsset) || *limit < 1 || int64(*limit) > domain.AssetMaxBytes>>20) {
		return domain.NewError(400, "asset_upload_limit_invalid", "素材上传上限须属于资产发布权限，范围为 1–32 MiB")
	}
	return nil
}

func (s *Service) UpdateMCPToken(ctx context.Context, subject, id string, input domain.MCPTokenUpdate) (domain.MCPToken, error) {
	input.Name = strings.TrimSpace(input.Name)
	if length := utf8.RuneCountInString(input.Name); length < 2 || length > 50 || input.ExpectedRevision == 0 || (!input.ExpiresAt.IsZero() && !input.ExpiresAt.After(time.Now().UTC())) {
		return domain.MCPToken{}, domain.NewError(400, "mcp_token_invalid", "请提供名称、当前修订及未来的到期时间")
	}
	if err := s.validateTokenScopes(ctx, subject, input.Scopes); err != nil {
		return domain.MCPToken{}, err
	}
	org, _, _, err := s.activeOrganization(ctx, subject)
	if err != nil {
		return domain.MCPToken{}, err
	}
	if err := validateAssetUploadLimit(input.Scopes, input.AssetUploadLimitMiB); err != nil {
		return domain.MCPToken{}, err
	}
	return s.repository.UpdateMCPToken(ctx, subject, org.OrganizationID, id, input)
}

func (s *Service) CreateMCPToken(ctx context.Context, subject string, input CreateMCPTokenInput) (CreateMCPTokenResult, error) {
	scopes := slices.Clone(input.Scopes)
	if scopes == nil {
		purpose, _, err := mcpTokenPurpose(input.Purpose)
		if err != nil {
			return CreateMCPTokenResult{}, err
		}
		scopes = []string{purpose}
	} else if len(scopes) == 0 || len(scopes) > 4 || input.Purpose != "" {
		return CreateMCPTokenResult{}, domain.NewError(400, "mcp_token_scopes_invalid", "请指定一至四项业务权限")
	}
	if err := s.validateTokenScopes(ctx, subject, scopes); err != nil {
		return CreateMCPTokenResult{}, err
	}
	name := strings.TrimSpace(input.Name)
	if utf8.RuneCountInString(name) < 2 || utf8.RuneCountInString(name) > 50 || input.ExpiresInDays < 0 || input.ExpiresInDays > 365 {
		return CreateMCPTokenResult{}, domain.NewError(400, "mcp_token_invalid", "名称须为 2–50 个字符，有效期为 0–365 天（0 表示不过期）")
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return CreateMCPTokenResult{}, domain.NewError(503, "mcp_token_unavailable", "暂时无法生成访问令牌")
	}
	secret := mcpTokenPrefix + base64.RawURLEncoding.EncodeToString(raw)
	now := time.Now().UTC()
	if input.ExpiresAt != nil && (input.ExpiresInDays != 0 || !input.ExpiresAt.After(now)) {
		return CreateMCPTokenResult{}, domain.NewError(400, "mcp_token_expiry_invalid", "到期时间须晚于当前时间，且仅可指定一种期限")
	}
	org, _, _, err := s.activeOrganization(ctx, subject)
	if err != nil {
		return CreateMCPTokenResult{}, err
	}
	token := domain.MCPToken{ID: newID("mcp"), LoginSubject: subject, OrganizationID: org.OrganizationID, Scopes: scopes, ExpiresAt: input.ExpiresAt, Name: name,
		Prefix: secret[:10] + "••••" + secret[len(secret)-4:], CreatedAt: now, SecretHash: sha256.Sum256([]byte(secret))}
	if err := validateAssetUploadLimit(scopes, input.AssetUploadLimitMiB); err != nil {
		return CreateMCPTokenResult{}, err
	}
	if input.AssetUploadLimitMiB != nil {
		token.AssetUploadLimitMiB = *input.AssetUploadLimitMiB
	}
	if len(scopes) == 1 {
		token.Purpose = scopes[0]
	}
	if input.ExpiresInDays > 0 {
		expires := now.AddDate(0, 0, input.ExpiresInDays)
		token.ExpiresAt = &expires
	}
	if s.tokenVault != nil {
		token.SealedSecret = s.tokenVault.seal(token, secret)
	}
	created, err := s.repository.CreateMCPToken(ctx, token)
	if err != nil {
		return CreateMCPTokenResult{}, err
	}
	return CreateMCPTokenResult{MCPToken: created, Secret: secret}, nil
}

func (s *Service) RevokeMCPToken(ctx context.Context, subject, tokenID string) error {
	org, _, _, err := s.activeOrganization(ctx, subject)
	if err != nil {
		return err
	}
	return s.repository.RevokeMCPToken(ctx, subject, org.OrganizationID, tokenID, time.Now().UTC())
}

// AuthenticateMCPToken resolves a bearer secret to its Login subject for one
// MCP entry: a token whose purpose is not among allowed is refused before any
// tool runs. Role checks still run on every business call, so a revoked role
// disables the token immediately.
func (s *Service) AuthenticateMCPToken(ctx context.Context, secret string, allowed ...string) (MCPIdentity, error) {
	invalid := domain.NewError(401, "mcp_token_invalid", "MCP 访问令牌无效、已过期或已吊销")
	if !strings.HasPrefix(secret, mcpTokenPrefix) || len(secret) > 128 {
		return MCPIdentity{}, invalid
	}
	token, err := s.repository.MCPTokenBySecretHash(ctx, sha256.Sum256([]byte(secret)))
	if err != nil || token.Status != "有效" {
		return MCPIdentity{}, invalid
	}
	var effective []string
	if token.OrganizationID != "" {
		org, _, _, err := s.activeOrganization(ctx, token.LoginSubject)
		if err != nil {
			return MCPIdentity{}, err
		}
		if org.OrganizationID != token.OrganizationID {
			return MCPIdentity{}, domain.NewError(403, "mcp_token_wrong_organization", "令牌不属于当前组织")
		}
	}
	var denied error = domain.NewError(403, "mcp_token_wrong_entry", "该令牌用途不能用于此 MCP 入口")
	for _, scope := range token.Scopes {
		if !slices.Contains(allowed, scope) || scope == "" {
			continue
		}
		_, role, err := mcpTokenPurpose(scope)
		if err != nil {
			return MCPIdentity{}, invalid
		}
		if err := s.requireMCPPurposeRole(ctx, token.LoginSubject, scope, role); err != nil {
			var failure *domain.Error
			if !errors.As(err, &failure) || failure.Status != 403 {
				return MCPIdentity{}, err
			}
			denied = err
			continue
		}
		effective = append(effective, scope)
	}
	if len(effective) == 0 {
		return MCPIdentity{}, denied
	}
	now := time.Now().UTC()
	if token.LastUsedAt == nil || now.Sub(*token.LastUsedAt) > time.Hour {
		_ = s.repository.TouchMCPToken(ctx, token.ID, now)
	}
	identity := MCPIdentity{AssetUploadLimitMiB: token.AssetUploadLimitMiB, Subject: token.LoginSubject, Scopes: effective, TokenID: token.ID}
	if len(effective) == 1 {
		identity.Purpose = effective[0]
	}
	return identity, nil
}
