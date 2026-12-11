package control

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"github.com/verdantflarehub/verdantflare-service-control/internal/store"
)

func TestAssetTokenUploadGrant(t *testing.T) {
	ctx := context.Background()
	repo := store.NewMemoryBootstrap()
	const subject = "00000000-0000-4000-8000-000000000001"
	if _, _, err := repo.SetAssetOperator(subject, domain.AssetOfficialOrganization, true); err != nil {
		t.Fatal(err)
	}
	svc := NewService(repo)
	scopes := []string{MCPTokenPurposeAsset}
	token, err := svc.CreateMCPToken(ctx, subject, CreateMCPTokenInput{Name: "quota test", Scopes: scopes})
	if err != nil || token.AssetUploadLimitMiB != 32 {
		t.Fatalf("default quota: %d, %v", token.AssetUploadLimitMiB, err)
	}
	revision := token.Revision
	for _, value := range []int{0, 33, 1, -1, 32} {
		update := domain.MCPTokenUpdate{Name: "quota test", Scopes: scopes, ExpectedRevision: revision}
		if value != -1 {
			update.AssetUploadLimitMiB = &value
		}
		edited, err := svc.UpdateMCPToken(ctx, subject, token.ID, update)
		if value == 0 || value == 33 {
			if err == nil {
				t.Fatalf("accepted quota %d", value)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		revision = edited.Revision
		expected := value
		if value == -1 {
			expected = 1
		}
		id, err := svc.AuthenticateMCPToken(ctx, token.Secret, MCPTokenPurposeAsset)
		if err != nil || id.AssetUploadLimitMiB != expected {
			t.Fatalf("same key quota: %d, %v", id.AssetUploadLimitMiB, err)
		}
	}
	var fractional domain.MCPTokenUpdate
	if json.Unmarshal([]byte(`{"assetUploadLimitMiB":1.5}`), &fractional) == nil {
		t.Fatal("accepted fractional quota")
	}
}
