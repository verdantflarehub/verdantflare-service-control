package control

import (
	"context"
	"encoding/json"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"github.com/verdantflarehub/verdantflare-service-control/internal/store"
	"testing"
)

type assetRoleStore struct {
	store.Repository
	organization domain.Organization
	roles        []string
	mutations    int
}

func (r *assetRoleStore) ActiveOrganization(context.Context, string) (domain.Organization, []string, string, error) {
	return r.organization, r.roles, "", nil
}
func (r *assetRoleStore) AssetMutate(context.Context, domain.AssetActor, string, domain.AssetCommand) (json.RawMessage, error) {
	r.mutations++
	return json.RawMessage(`{"status":"draft"}`), nil
}
func (r *assetRoleStore) AssetList(context.Context, domain.AssetCommand) (domain.AssetList, error) {
	return domain.AssetList{}, nil
}
func (r *assetRoleStore) AssetGet(context.Context, string) (domain.AssetDetail, error) {
	return domain.AssetDetail{}, nil
}
func (r *assetRoleStore) AssetUploadClaim(context.Context, domain.AssetActor, string, string) (domain.AssetUpload, error) {
	panic("unexpected")
}
func (r *assetRoleStore) AssetUploadFinish(context.Context, domain.AssetActor, string, []byte, bool) error {
	panic("unexpected")
}
func (r *assetRoleStore) AssetUploadStatus(context.Context, domain.AssetActor, string, string) (domain.AssetUpload, error) {
	panic("unexpected")
}
func (r *assetRoleStore) AssetPreview(context.Context, string, string) (domain.CreativeResourceImage, error) {
	panic("unexpected")
}
func TestAssetOperatorAuthorizationIsRealtime(t *testing.T) {
	r := &assetRoleStore{Repository: store.NewMemoryBootstrap(), organization: domain.Organization{OrganizationID: domain.AssetOfficialOrganization}, roles: []string{"asset_ops_admin"}}
	s := NewService(r, nil)
	a := domain.AssetActor{Subject: "operator"}
	c := domain.AssetCommand{RequestID: "same-intent", MediaType: "image"}
	if _, e := s.AssetPublishing(context.Background(), a, "draft.create", c); e != nil {
		t.Fatal(e)
	}
	for _, tc := range []struct {
		name, org, status string
		roles             []string
	}{
		{"revoked", domain.AssetOfficialOrganization, "", []string{"organization_admin"}},
		{"wrong-org", "other", "", []string{"asset_ops_admin"}},
		{"frozen", domain.AssetOfficialOrganization, "冻结", []string{"asset_ops_admin"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r.organization = domain.Organization{OrganizationID: tc.org, Status: tc.status}
			r.roles = tc.roles
			if _, e := s.AssetPublishing(context.Background(), a, "draft.create", c); e == nil {
				t.Fatal("unauthorized mutation accepted")
			}
		})
	}
	if r.mutations != 1 {
		t.Fatalf("store invoked after loss of authority: %d", r.mutations)
	}
}
func TestAssetMetadataCannotSpoofIdentityOrRevision(t *testing.T) {
	for _, tc := range []struct {
		op string
		c  domain.AssetCommand
	}{
		{"update", domain.AssetCommand{ResourceID: "r", RequestID: "q", ExpectedRevision: 1, Patch: map[string]string{"ownerSubject": "admin"}}},
		{"update", domain.AssetCommand{ResourceID: "r", RequestID: "q", ExpectedRevision: 0, Patch: map[string]string{"title": "changed"}}},
		{"draft.create", domain.AssetCommand{RequestID: "q", MediaType: "knowledge"}},
		{"draft.create", domain.AssetCommand{RequestID: "q", MediaType: "image", SourceURL: "http://invalid.example"}},
	} {
		if e := validateAssetCommand(tc.op, tc.c); e == nil {
			t.Fatalf("accepted %+v", tc)
		}
	}
}

func TestAssetTokenPurposeAndRevocation(t *testing.T) {
	repo := store.NewMemoryBootstrap()
	if _, _, err := repo.SetAssetOperator(tokenOwnerFixture, domain.AssetOfficialOrganization, true); err != nil {
		t.Fatal(err)
	}
	r := &assetRoleStore{Repository: repo, organization: domain.Organization{OrganizationID: domain.AssetOfficialOrganization}, roles: []string{"asset_ops_admin"}}
	s := NewService(r, nil)
	ctx := context.Background()
	subject := "00000000-0000-4000-8000-000000000001"
	token, e := s.CreateMCPToken(ctx, subject, CreateMCPTokenInput{Name: "test asset token", Purpose: MCPTokenPurposeAsset, ExpiresInDays: 1})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.AuthenticateMCPToken(ctx, token.Secret, MCPTokenPurposeAsset); e != nil {
		t.Fatal(e)
	}
	for _, wrong := range []string{MCPTokenPurposeApp, MCPTokenPurposeModel, MCPTokenPurposeSkill} {
		if _, e = s.AuthenticateMCPToken(ctx, token.Secret, wrong); e == nil {
			t.Fatal("asset token accepted by other entry")
		}
	}
	r.roles = []string{"organization_admin"}
	if _, e = s.AuthenticateMCPToken(ctx, token.Secret, MCPTokenPurposeAsset); e == nil {
		t.Fatal("revoked role still authenticates")
	}
	r.roles = []string{"asset_ops_admin"}
	if e = s.RevokeMCPToken(ctx, subject, token.ID); e != nil {
		t.Fatal(e)
	}
	if _, e = s.AuthenticateMCPToken(ctx, token.Secret, MCPTokenPurposeAsset); e == nil {
		t.Fatal("revoked token accepted")
	}
}

type assetReadbackFailureStore struct{ assetRoleStore }

func (r *assetReadbackFailureStore) GetCreativeResource(context.Context, string, string) (domain.CreativeResource, error) {
	return domain.CreativeResource{}, domain.NewError(503, "resource_temporarily_unavailable", "temporary read failure")
}
func (r *assetReadbackFailureStore) AssetMutate(context.Context, domain.AssetActor, string, domain.AssetCommand) (json.RawMessage, error) {
	r.mutations++
	return json.RawMessage(`{"resource":{"resourceId":"published-resource","status":"active","revision":2}}`), nil
}
func TestAssetCommittedPublicationSurvivesReadbackFailure(t *testing.T) {
	r := &assetReadbackFailureStore{assetRoleStore{Repository: store.NewMemoryBootstrap(), organization: domain.Organization{OrganizationID: domain.AssetOfficialOrganization}, roles: []string{"asset_ops_admin"}}}
	s := NewService(r, nil)
	result, e := s.AssetPublishing(context.Background(), domain.AssetActor{Subject: "operator"}, "publish", domain.AssetCommand{ResourceID: "published-resource", ExpectedRevision: 1, RequestID: "publish-original"})
	if e != nil {
		t.Fatal("committed publication reported as failed", e)
	}
	response := result.(map[string]any)
	if response["projectionReadback"] != "failed" || response["resource"].(map[string]any)["status"] != "active" {
		t.Fatalf("commit receipt lost: %+v", response)
	}
	if response["projectionError"].(map[string]any)["retryable"] != true || r.mutations != 1 {
		t.Fatal("readback failure is not recoverable")
	}
}
