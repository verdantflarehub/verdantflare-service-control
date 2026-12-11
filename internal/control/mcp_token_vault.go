package control

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

type mcpTokenVault struct{ cipher.AEAD }

func (s *Service) SetMCPTokenEncryptionKey(encoded string) error {
	key, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(key) != 32 {
		return errors.New("MCP Token encryption requires a base64 encoded 32-byte key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return err
	}
	s.tokenVault = &mcpTokenVault{aead}
	return nil
}

func tokenBinding(token domain.MCPToken) []byte {
	binding, _ := json.Marshal([3]string{token.ID, token.LoginSubject, token.OrganizationID})
	return binding
}

func (v *mcpTokenVault) seal(token domain.MCPToken, secret string) string {
	return base64.StdEncoding.EncodeToString(v.Seal(nil, nil, []byte(secret), tokenBinding(token)))
}

func (s *Service) RevealMCPToken(ctx context.Context, subject, id string) (string, error) {
	tokens, err := s.ListMCPTokens(ctx, subject, "all")
	if err != nil {
		return "", err
	}
	for _, token := range tokens {
		if token.ID != id {
			continue
		}
		if token.Status != "有效" || token.SealedSecret == "" {
			return "", domain.NewError(409, "mcp_token_not_copyable", "该令牌不可复制")
		}
		unavailable := domain.NewError(503, "mcp_token_secret_unavailable", "令牌密钥暂时不可读取")
		if s.tokenVault == nil {
			return "", unavailable
		}
		encrypted, err := base64.StdEncoding.DecodeString(token.SealedSecret)
		if err != nil {
			return "", unavailable
		}
		raw, err := s.tokenVault.Open(nil, nil, encrypted, tokenBinding(token))
		if err != nil || sha256.Sum256(raw) != token.SecretHash {
			return "", unavailable
		}
		_, err = s.AuthenticateMCPToken(ctx, string(raw), token.Scopes...)
		if err != nil {
			return "", err
		}
		return string(raw), nil
	}
	return "", domain.NewError(404, "mcp_token_not_found", "MCP 访问令牌不存在")
}
