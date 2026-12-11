package control

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"github.com/verdantflarehub/verdantflare-service-control/internal/store"
)

const tokenOwnerFixture = "00000000-0000-4000-8000-000000000001"

func TestMCPTokenCopyLifecycle(t *testing.T) {
	ctx := context.Background()
	r := &assetRoleStore{Repository: store.NewMemoryBootstrap(), organization: domain.Organization{OrganizationID: domain.AssetOfficialOrganization}, roles: []string{"app_ops_admin"}}
	s := NewService(r, nil)
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	if err := s.SetMCPTokenEncryptionKey(key); err != nil {
		t.Fatal(err)
	}
	token, err := s.CreateMCPToken(ctx, tokenOwnerFixture, CreateMCPTokenInput{Name: "copy test"})
	if err != nil {
		t.Fatal(err)
	}
	list, err := s.ListMCPTokens(ctx, tokenOwnerFixture, "all")
	if err != nil || len(list) != 1 || !list[0].CanCopy {
		t.Fatal("copyable token missing")
	}
	body, err := json.Marshal(list)
	if err != nil || bytes.Contains(body, []byte(token.Secret)) || bytes.Contains(body, []byte(token.SealedSecret)) {
		t.Fatal("secret material in list")
	}
	if raw, err := s.RevealMCPToken(ctx, tokenOwnerFixture, token.ID); err != nil || raw != token.Secret {
		t.Fatal("owner could not copy original token")
	}
	if _, err := s.RevealMCPToken(ctx, "other", token.ID); err == nil {
		t.Fatal("cross-owner copy")
	}
	r.roles = nil
	if _, err := s.RevealMCPToken(ctx, tokenOwnerFixture, token.ID); err == nil {
		t.Fatal("copy after role removal")
	}
	r.roles = []string{"app_publish"}
	if err := s.RevokeMCPToken(ctx, tokenOwnerFixture, token.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RevealMCPToken(ctx, tokenOwnerFixture, token.ID); err == nil {
		t.Fatal("copy after revoke")
	}
}

func TestMCPTokenEffectiveScopesFollowRoleChanges(t *testing.T) {
	ctx := context.Background()
	r := &assetRoleStore{Repository: store.NewMemoryBootstrap(), organization: domain.Organization{OrganizationID: domain.AssetOfficialOrganization}, roles: []string{"app_ops_admin", "api_ops_admin"}}
	service := NewService(r, nil)
	input := CreateMCPTokenInput{Name: "scope test", Scopes: []string{MCPTokenPurposeApp, MCPTokenPurposeModel}}
	token, err := service.CreateMCPToken(ctx, tokenOwnerFixture, input)
	if err != nil {
		t.Fatal(err)
	}
	auth := func() MCPIdentity {
		t.Helper()
		id, err := service.AuthenticateMCPToken(ctx, token.Secret, input.Scopes...)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	if !slices.Equal(auth().Scopes, input.Scopes) {
		t.Fatal("missing effective scopes")
	}
	r.roles = []string{"app_ops_admin"}
	id := auth()
	if !slices.Equal(id.Scopes, []string{MCPTokenPurposeApp}) || id.Purpose != MCPTokenPurposeApp {
		t.Fatal("role removal did not narrow access to the remaining scope")
	}
	if _, err := service.CreateMCPToken(ctx, tokenOwnerFixture, input); err == nil {
		t.Fatal("unauthorized scope issued")
	}
	if _, err := service.AuthenticateMCPToken(ctx, token.Secret, MCPTokenPurposeModel); err == nil {
		t.Fatal("removed scope accepted")
	}
}

func TestMCPTokenEditPreservesSecretAndRejectsStaleWrites(t *testing.T) {
	ctx := context.Background()
	r := &assetRoleStore{Repository: store.NewMemoryBootstrap(), organization: domain.Organization{OrganizationID: domain.AssetOfficialOrganization}, roles: []string{"app_ops_admin", "api_ops_admin"}}
	s := NewService(r, nil)
	token, err := s.CreateMCPToken(ctx, tokenOwnerFixture, CreateMCPTokenInput{Name: "original", Purpose: MCPTokenPurposeApp})
	if err != nil {
		t.Fatal(err)
	}
	update := domain.MCPTokenUpdate{Name: "updated", Scopes: []string{MCPTokenPurposeModel}, ExpiresAt: time.Now().UTC().Add(time.Hour), ExpectedRevision: token.Revision}
	if _, err := s.UpdateMCPToken(ctx, "other", token.ID, update); err == nil {
		t.Fatal("other owner edited token")
	}
	edited, err := s.UpdateMCPToken(ctx, tokenOwnerFixture, token.ID, update)
	if err != nil || edited.Revision != token.Revision+1 || !edited.ExpiresAt.Equal(update.ExpiresAt) {
		t.Fatalf("edit failed: %v", err)
	}
	if _, err := s.AuthenticateMCPToken(ctx, token.Secret, MCPTokenPurposeModel); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AuthenticateMCPToken(ctx, token.Secret, MCPTokenPurposeApp); err == nil {
		t.Fatal("removed scope accepted")
	}
	if _, err := s.UpdateMCPToken(ctx, tokenOwnerFixture, token.ID, update); err == nil {
		t.Fatal("stale update accepted")
	}
	if err := s.RevokeMCPToken(ctx, tokenOwnerFixture, token.ID); err != nil {
		t.Fatal(err)
	}
	update.ExpectedRevision = edited.Revision + 1
	if _, err := s.UpdateMCPToken(ctx, tokenOwnerFixture, token.ID, update); err == nil {
		t.Fatal("revoked token edited")
	}
}

func TestMCPTokenEditPreservesOriginalExpiration(t *testing.T) {
	ctx := context.Background()
	s := NewService(&assetRoleStore{Repository: store.NewMemoryBootstrap(), organization: domain.Organization{OrganizationID: domain.AssetOfficialOrganization}, roles: []string{"app_publish"}})
	date := time.Now().UTC().Add(time.Hour)
	for _, expiry := range []*time.Time{nil, &date} {
		token, err := s.CreateMCPToken(ctx, tokenOwnerFixture, CreateMCPTokenInput{Name: "original", ExpiresAt: expiry})
		if err != nil {
			t.Fatal(err)
		}
		saved, err := s.UpdateMCPToken(ctx, tokenOwnerFixture, token.ID, domain.MCPTokenUpdate{Name: "renamed", Scopes: token.Scopes, ExpectedRevision: token.Revision})
		if err != nil || (saved.ExpiresAt == nil) != (expiry == nil) || (expiry != nil && !saved.ExpiresAt.Equal(*expiry)) {
			t.Fatalf("expiry changed during rename: %v", err)
		}
	}
}

func TestMCPTokenBoundToIssuingOrganization(t *testing.T) {
	ctx := context.Background()
	r := &assetRoleStore{Repository: store.NewMemoryBootstrap(), organization: domain.Organization{OrganizationID: domain.AssetOfficialOrganization}, roles: []string{"app_ops_admin"}}
	s := NewService(r, nil)
	token, err := s.CreateMCPToken(ctx, tokenOwnerFixture, CreateMCPTokenInput{Name: "org test", Purpose: MCPTokenPurposeApp})
	if err != nil {
		t.Fatal(err)
	}
	r.organization.OrganizationID = "org-b"
	list, err := s.ListMCPTokens(ctx, tokenOwnerFixture, "all")
	if err != nil || len(list) != 0 {
		t.Fatalf("unexpected token list: %v", err)
	}
	if _, err := s.AuthenticateMCPToken(ctx, token.Secret, MCPTokenPurposeApp); err == nil {
		t.Fatal("token accepted in another organization")
	}
	if err := s.RevokeMCPToken(ctx, tokenOwnerFixture, token.ID); err == nil {
		t.Fatal("cross-organization revoke")
	}
	input := domain.MCPTokenUpdate{Name: "changed", Scopes: token.Scopes, ExpiresAt: time.Now().Add(time.Hour), ExpectedRevision: token.Revision}
	if _, err := s.UpdateMCPToken(ctx, tokenOwnerFixture, token.ID, input); err == nil {
		t.Fatal("cross-organization edit")
	}
	r.organization.OrganizationID = domain.AssetOfficialOrganization
	if _, err := s.AuthenticateMCPToken(ctx, token.Secret, MCPTokenPurposeApp); err != nil {
		t.Fatal(err)
	}
}
