package store

import (
	"context"
	"slices"
	"testing"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

func expectedOperatorPolicyTools() map[string]string {
	return map[string]string{
		"image-sr":                         "imagesr.*",
		"image-moss":                       "imagemoss.*",
		"image-face-fusion":                "facefusion.*",
		"photocraft":                       "photocraft.*",
		"speech-indextts2":                 "indextts2.*",
		"speech-cosyvoice3":                "cosyvoice3.*",
		"world-mirror":                     "worldmirror.*",
		"world-3dgs":                       "world3dgs.*",
		"world-dlss5":                      "worlddlss5.*",
		"music-minimax-music3":             "music3.*",
		"music-ace-step":                   "acestep.*",
		"music-uvr5":                       "uvr5.*",
		"music-rvc":                        "rvc.*",
		"music-yue2":                       "yue2.*",
		"video-lipsync":                    "videolipsync.*",
		"video-minimax-h3-character-swap":  "h3charswap.*",
		"video-minimax-h3-motion-transfer": "h3motion.*",
		"video-engine-cluster":             "videoh3.*",
	}
}

func assertOperatorDefaultPolicies(t *testing.T, m *Memory, skipped string) {
	t.Helper()
	for id, tool := range expectedOperatorPolicyTools() {
		if id == skipped {
			continue
		}
		p, ok, err := m.StudioCapabilityPolicy(context.Background(), id)
		if err != nil || !ok || p.AllowNavigation || !slices.Equal(p.AllowedMCPTools, []string{tool}) || !slices.Equal(p.AllowedGrants, []string{"app.request", "artifact.read", "artifact.write"}) {
			t.Fatalf("bad default %s: ok=%v err=%v policy=%+v", id, ok, err, p)
		}
		services := []string{id + "-control"}
		if id == "photocraft" {
			services = append(services, "photocraft-mcp-server")
		}
		if !slices.Equal(p.AllowedServices, services) {
			t.Fatalf("bad services for %s: %v", id, p.AllowedServices)
		}
	}
}

func TestOperatorDefaultsMergeWithoutReplacingAdministrator(t *testing.T) {
	m := &Memory{studioPolicies: map[string]domain.StudioCapabilityPolicy{}}
	assertOperatorDefaultPolicies(t, m, "")
	m.studioPolicies["image-sr"] = domain.StudioCapabilityPolicy{AppID: "image-sr", Revision: 9, AllowedGrants: []string{}}
	p, ok, err := m.StudioCapabilityPolicy(context.Background(), "image-sr")
	if !ok || err != nil || p.Revision != 9 || len(p.AllowedGrants) != 0 || len(p.AllowedServices) != 0 {
		t.Fatal("administrator denial overwritten", p)
	}
	list, err := m.ListStudioCapabilityPolicies(context.Background())
	if err != nil || len(list) != len(defaultStudioCapabilityPolicies()) {
		t.Fatal("defaults missing from persisted snapshot", err)
	}
	for _, p := range list {
		if p.AppID == "image-sr" && p.Revision != 9 {
			t.Fatal("list overwrites revision")
		}
	}
}

func TestLegacyPersistedSnapshotBackfillsAllOperatorDefaults(t *testing.T) {
	ctx := context.Background()
	defaults := defaultStudioCapabilityPolicies()
	legacy := NewMemoryBootstrap()
	legacy.studioPolicies = map[string]domain.StudioCapabilityPolicy{
		"world": {
			AppID:           "world",
			AllowedGrants:   []string{"app.request"},
			AllowedServices: []string{"app-world"},
			AllowedMCPTools: []string{"world.get"},
			AllowNavigation: false,
			Revision:        4,
			UpdatedBy:       "admin_ops",
		},
		"world-mcp": defaults["world-mcp"],
	}
	raw, err := encodeMemory(legacy)
	if err != nil {
		t.Fatalf("encode legacy snapshot: %v", err)
	}
	reloaded, err := decodeMemory(raw)
	if err != nil {
		t.Fatalf("decode legacy snapshot: %v", err)
	}
	if len(reloaded.studioPolicies) != 2 {
		t.Fatalf("expected raw decoded map to start with 2 legacy entries, got %d", len(reloaded.studioPolicies))
	}

	assertOperatorDefaultPolicies(t, reloaded, "")

	world, ok, err := reloaded.StudioCapabilityPolicy(ctx, "world")
	if err != nil || !ok || world.Revision != 4 || world.AllowNavigation || !slices.Equal(world.AllowedGrants, []string{"app.request"}) {
		t.Fatalf("legacy admin override for world lost after decode: ok=%v err=%v policy=%+v", ok, err, world)
	}

	list, err := reloaded.ListStudioCapabilityPolicies(ctx)
	if err != nil || len(list) != len(defaults) {
		t.Fatalf("expected %d merged policies from legacy snapshot, got %d (err=%v)", len(defaults), len(list), err)
	}

	updated, err := reloaded.UpsertStudioCapabilityPolicy(ctx, domain.StudioCapabilityPolicy{
		AppID:           "image-sr",
		AllowedGrants:   []string{"app.request"},
		AllowedServices: []string{"image-sr-control"},
		AllowedMCPTools: []string{"imagesr.upscale"},
	}, "admin_ops")
	if err != nil {
		t.Fatalf("upsert backfilled operator policy: %v", err)
	}
	if updated.Revision != 2 {
		t.Fatalf("expected revision 2 when updating default operator policy from legacy snapshot, got %d", updated.Revision)
	}
	assertOperatorDefaultPolicies(t, reloaded, "image-sr")
}
