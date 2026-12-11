package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

func TestLegacyMCPTokenSnapshotMigration(t *testing.T) {
	now := time.Now().UTC()
	expired := now.Add(-time.Hour)
	for _, tc := range []struct {
		purpose          string
		scope            string
		status           string
		expires, revoked *time.Time
	}{
		{"", "app_publish", "有效", nil, nil},
		{"model_publish", "model_publish", "已过期", &expired, nil},
		{"skill_publish", "skill_publish", "已吊销", nil, &now},
		{"asset_publish", "asset_publish", "有效", nil, nil},
	} {
		t.Run(tc.scope, func(t *testing.T) {
			hash := sha256.Sum256([]byte("fixture"))
			state := persistedState{MCPTokens: map[string]persistedMCPToken{
				"original": {MCPToken: domain.MCPToken{ID: "original", Purpose: tc.purpose, CreatedAt: now, ExpiresAt: tc.expires, RevokedAt: tc.revoked}, LoginSubject: "owner", SecretHash: hash},
			}}
			raw, err := json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				m, err := decodeMemory(raw)
				if err != nil {
					t.Fatal(err)
				}
				token, err := m.MCPTokenBySecretHash(context.Background(), hash)
				if err != nil {
					t.Fatal(err)
				}
				if token.ID != "original" || token.LoginSubject != "owner" || token.Status != tc.status || token.Revision != 1 || !slices.Equal(token.Scopes, []string{tc.scope}) {
					t.Fatal("Token identity, status or scope changed during migration")
				}
				raw, err = encodeMemory(m)
				if err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestMCPTokenWritesRecheckGrantsAtCommit(t *testing.T) {
	ctx := context.Background()
	m := NewMemoryBootstrap()
	const subject = "00000000-0000-4000-8000-000000000001"
	org := domain.AssetOfficialOrganization
	if _, _, err := m.SetAssetOperator(subject, org, true); err != nil {
		t.Fatal(err)
	}
	token := domain.MCPToken{ID: "original", LoginSubject: subject, OrganizationID: org, Scopes: []string{"app_publish"}}
	original, err := m.CreateMCPToken(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.SetAssetOperator(subject, org, false); err != nil {
		t.Fatal(err)
	}
	token.ID = "denied"
	token.Scopes = []string{"asset_publish"}
	if _, err := m.CreateMCPToken(ctx, token); err == nil {
		t.Fatal("stale grant accepted at creation")
	}
	update := domain.MCPTokenUpdate{Name: "denied", ExpectedRevision: original.Revision, Scopes: token.Scopes}
	if _, err := m.UpdateMCPToken(ctx, subject, org, original.ID, update); err == nil {
		t.Fatal("stale grant accepted at update")
	}
	tokens, err := m.ListMCPTokens(ctx, subject)
	if err != nil || len(tokens) != 1 || tokens[0].Revision != original.Revision || !slices.Equal(tokens[0].Scopes, original.Scopes) {
		t.Fatal("denied write changed token state")
	}
}
