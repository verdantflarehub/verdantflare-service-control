package control

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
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
	Name          string `json:"name"`
	ExpiresInDays int    `json:"expiresInDays,omitempty"`
	Purpose       string `json:"purpose,omitempty"`
}

type MCPIdentity struct {
	Subject string
	Purpose string
	TokenID string
}

func mcpTokenPurpose(value string) (string, string, error) {
	if value == "" || value == MCPTokenPurposeApp {
		return MCPTokenPurposeApp, "app_ops_admin", nil
	}
	if value == MCPTokenPurposeModel {
		return MCPTokenPurposeModel, "api_ops_admin", nil
	}
	if value == MCPTokenPurposeAsset {
		return MCPTokenPurposeAsset, "asset_ops_admin", nil
	}
	if value == MCPTokenPurposeSkill {
		return MCPTokenPurposeSkill, "skill_ops_admin", nil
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
	purpose, role, err := mcpTokenPurpose(purposeInput)
	if err != nil {
		return nil, err
	}
	if err := s.requireMCPPurposeRole(ctx, subject, purpose, role); err != nil {
		return nil, err
	}
	tokens, err := s.repository.ListMCPTokens(ctx, subject)
	if err != nil {
		return nil, err
	}
	filtered := make([]domain.MCPToken, 0, len(tokens))
	for _, token := range tokens {
		tokenPurpose, _, err := mcpTokenPurpose(token.Purpose)
		if err == nil && tokenPurpose == purpose {
			token.Purpose = tokenPurpose
			filtered = append(filtered, token)
		}
	}
	return filtered, nil
}

func (s *Service) CreateMCPToken(ctx context.Context, subject string, input CreateMCPTokenInput) (CreateMCPTokenResult, error) {
	purpose, role, err := mcpTokenPurpose(input.Purpose)
	if err != nil {
		return CreateMCPTokenResult{}, err
	}
	if err := s.requireMCPPurposeRole(ctx, subject, purpose, role); err != nil {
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
	token := domain.MCPToken{ID: newID("mcp"), LoginSubject: subject, Purpose: purpose, Name: name,
		Prefix: secret[:10] + "••••" + secret[len(secret)-4:], CreatedAt: now, SecretHash: sha256.Sum256([]byte(secret))}
	if input.ExpiresInDays > 0 {
		expires := now.AddDate(0, 0, input.ExpiresInDays)
		token.ExpiresAt = &expires
	}
	created, err := s.repository.CreateMCPToken(ctx, token)
	if err != nil {
		return CreateMCPTokenResult{}, err
	}
	return CreateMCPTokenResult{MCPToken: created, Secret: secret}, nil
}

func (s *Service) RevokeMCPToken(ctx context.Context, subject, tokenID string) error {
	if _, _, _, err := s.activeOrganization(ctx, subject); err != nil {
		return err
	}
	return s.repository.RevokeMCPToken(ctx, subject, tokenID, time.Now().UTC())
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
	purpose, role, err := mcpTokenPurpose(token.Purpose)
	if err != nil {
		return MCPIdentity{}, invalid
	}
	if !slices.Contains(allowed, purpose) {
		return MCPIdentity{}, domain.NewError(403, "mcp_token_wrong_entry", "该令牌用途不能用于此 MCP 入口")
	}
	if err := s.requireMCPPurposeRole(ctx, token.LoginSubject, purpose, role); err != nil {
		return MCPIdentity{}, err
	}
	now := time.Now().UTC()
	if token.LastUsedAt == nil || now.Sub(*token.LastUsedAt) > time.Hour {
		_ = s.repository.TouchMCPToken(ctx, token.ID, now)
	}
	return MCPIdentity{Subject: token.LoginSubject, Purpose: purpose, TokenID: token.ID}, nil
}
