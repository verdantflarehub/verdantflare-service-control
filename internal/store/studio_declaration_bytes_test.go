package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

// jsonbRoundTrip approximates PostgreSQL jsonb normalization: whitespace is
// dropped and object keys are reordered.
func jsonbRoundTrip(t *testing.T, raw []byte) []byte {
	t.Helper()
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(generic)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func digestOf(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func TestStudioDeclarationBytesSurviveJSONBRoundTrip(t *testing.T) {
	ctx := context.Background()
	decl := []byte("{\n  \"schemaVersion\": 1,\n  \"appId\": \"world\",\n  \"dashboard\": {\"entryRef\": \"dashboard/index.html\"}\n}\n")
	nav := []byte("{\n  \"schemaVersion\": 2,\n  \"appId\": \"world\",\n  \"entry\": {\"title\": \"数字世界\", \"entryId\": \"main\"}\n}\n")
	m := NewMemoryBootstrap()
	if _, err := m.CreateManagedApp(ctx, domain.App{ID: "world", Name: "World", Version: "0.1.0"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CreateAppVersion(ctx, domain.AppVersion{
		AppID: "world", Version: "0.1.0",
		Chart: &domain.AppVersionChart{PackageDigest: "sha256:pkg"},
		Studio: &domain.AppVersionStudio{
			SchemaVersion:             1,
			Dashboard:                 &domain.StudioDashboardRegistration{AppID: "world", DeclarationDigest: digestOf(decl)},
			DashboardDeclaration:      append(json.RawMessage(nil), decl...),
			DashboardDeclarationBytes: append([]byte(nil), decl...),
			Navigation: &domain.StudioNavigationRegistration{
				AppID: "world", DeclarationDigest: digestOf(nav),
				Declaration: append(json.RawMessage(nil), nav...), DeclarationBytes: append([]byte(nil), nav...),
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := encodeMemory(m)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := decodeMemory(jsonbRoundTrip(t, raw))
	if err != nil {
		t.Fatal(err)
	}
	got, err := loaded.AppVersion(ctx, "world", "0.1.0")
	if err != nil {
		t.Fatal(err)
	}
	// The legacy RawMessage copy is the defect being fixed: it no longer
	// matches after jsonb. The byte fields must.
	if digestOf(got.Studio.DashboardDeclaration) == got.Studio.Dashboard.DeclarationDigest {
		t.Fatal("round trip did not normalize the legacy copy; test is not exercising jsonb behaviour")
	}
	// Version detail is served via json.Marshal; decode it as a client would.
	wire, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var client domain.AppVersion
	if err := json.Unmarshal(wire, &client); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(client.Studio.DashboardDeclarationBytes, decl) || digestOf(client.Studio.DashboardDeclarationBytes) != client.Studio.Dashboard.DeclarationDigest {
		t.Fatalf("dashboard declaration bytes changed: %q", client.Studio.DashboardDeclarationBytes)
	}
	if !bytes.Equal(client.Studio.Navigation.DeclarationBytes, nav) || digestOf(client.Studio.Navigation.DeclarationBytes) != client.Studio.Navigation.DeclarationDigest {
		t.Fatalf("navigation declaration bytes changed: %q", client.Studio.Navigation.DeclarationBytes)
	}
}

func TestRefreshAppVersionStudioRequiresSamePackage(t *testing.T) {
	ctx := context.Background()
	m := NewMemoryBootstrap()
	if _, err := m.CreateManagedApp(ctx, domain.App{ID: "world", Name: "World", Version: "0.1.0"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CreateAppVersion(ctx, domain.AppVersion{AppID: "world", Version: "0.1.0", Chart: &domain.AppVersionChart{PackageDigest: "sha256:pkg"}, Studio: &domain.AppVersionStudio{Digest: "old"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.RefreshAppVersionStudio(ctx, "world", "0.1.0", "sha256:other", &domain.AppVersionStudio{Digest: "new"}); err == nil {
		t.Fatal("refresh accepted a different package digest")
	}
	got, err := m.RefreshAppVersionStudio(ctx, "world", "0.1.0", "sha256:pkg", &domain.AppVersionStudio{Digest: "new", DashboardDeclarationBytes: []byte("x")})
	if err != nil || got.Studio.Digest != "new" || string(got.Studio.DashboardDeclarationBytes) != "x" {
		t.Fatalf("refresh = %+v, %v", got.Studio, err)
	}
}
