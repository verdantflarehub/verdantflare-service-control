package control

import (
	"context"
	"testing"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"github.com/verdantflarehub/verdantflare-service-control/internal/store"
)

type stationVersionSnapshot struct {
	store.Repository
	snapshot domain.ManagedApp
	reads    int
}

func (r *stationVersionSnapshot) ManagedApp(context.Context, string) (domain.ManagedApp, error) {
	r.reads++
	return r.snapshot, nil
}

func TestStationVersionUsesSingleVisibleSnapshot(t *testing.T) {
	const appID = "image-mcp"
	chart := &domain.AppVersionChart{PackageDigest: "pkg", ManifestDigest: "manifest"}
	repo := &stationVersionSnapshot{snapshot: domain.ManagedApp{
		App: domain.App{ID: appID, Enabled: true, Visibility: "listed", PublishedVersion: "1.0.1"},
		Versions: []domain.AppVersion{
			{AppID: "other", Version: "1.0.0", Chart: chart},
			{AppID: appID, Version: "1.0.1", Chart: chart},
			{AppID: appID, Version: "1.0.0", Chart: chart},
			{AppID: appID, Version: "0.9.0", Chart: &domain.AppVersionChart{PackageDigest: "pkg"}},
			{AppID: appID, Version: "0.8.0", Chart: &domain.AppVersionChart{ManifestDigest: "manifest"}},
			{AppID: appID, Version: "0.7.0"},
		},
	}}
	service := NewService(repo)
	for _, tc := range []struct {
		version, code string
		disabled      bool
	}{
		{"1.0.0", "", false}, {"1.0.1", "", false}, {"1.0.2", "app_version_not_found", false},
		{"0.9.0", "version_not_found", false}, {"0.8.0", "version_not_found", false}, {"0.7.0", "version_not_found", false},
		{"1.0.0", "app_not_found", true}, {"1.0.2", "app_not_found", true},
	} {
		repo.snapshot.App.Enabled = !tc.disabled
		repo.reads = 0
		v, err := service.StationAppVersionV2(context.Background(), appID, tc.version)
		if repo.reads != 1 {
			t.Fatalf("reads %d", repo.reads)
		}
		if tc.code != "" {
			if e, ok := err.(*domain.Error); !ok || e.Status != 404 || e.Code != tc.code || v.Chart != nil {
				t.Errorf("%s: %v, want %s", tc.version, err, tc.code)
			}
		} else if err != nil || v.AppID != appID || v.Version != tc.version || v.Chart == nil || *v.Chart != *chart {
			t.Errorf("wrong version for %s: %v", tc.version, err)
		}
	}
}
