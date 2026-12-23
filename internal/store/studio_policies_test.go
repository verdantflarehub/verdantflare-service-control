package store

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestMediaCreationGrantScopeAndSnapshotUpgrade(t *testing.T) {
	defaults := defaultStudioCapabilityPolicies()
	for _, name := range []string{"image", "video", "music", "speech"} {
		id, grant := name+"-mcp", name+".creation"
		for app, policy := range defaults {
			if slices.Contains(policy.AllowedGrants, grant) != (app == id) {
				t.Fatalf("%s: unexpected scope for %s", app, grant)
			}
		}
		stored := defaultStudioCapabilityPolicies()
		seed := stored[id]
		seed.AllowedGrants = []string{"app.request", "navigation.request", "navigation.openApp", "context.read", "artifact.read", "artifact.write"}
		stored[id] = seed
		if got := mergedStudioPolicies(stored)[id]; !reflect.DeepEqual(got, defaults[id]) {
			t.Fatalf("%s: unedited seed was not upgraded", id)
		}
		edited := seed
		edited.Revision++
		stored[id] = edited
		if got := mergedStudioPolicies(stored)[id]; !reflect.DeepEqual(got, edited) {
			t.Fatalf("%s: admin revision was overwritten", id)
		}
		edited = seed
		edited.AllowedGrants = []string{}
		stored[id] = edited
		if got := mergedStudioPolicies(stored)[id]; !reflect.DeepEqual(got, edited) {
			t.Fatalf("%s: empty policy was expanded", id)
		}
	}
}

func testToolPatternsOverlap(a, b string) bool {
	aWild := strings.HasSuffix(a, "*")
	bWild := strings.HasSuffix(b, "*")
	switch {
	case !aWild && !bWild:
		return a == b
	case aWild && !bWild:
		return strings.HasPrefix(b, strings.TrimSuffix(a, "*"))
	case !aWild && bWild:
		return strings.HasPrefix(a, strings.TrimSuffix(b, "*"))
	default:
		pa := strings.TrimSuffix(a, "*")
		pb := strings.TrimSuffix(b, "*")
		return strings.HasPrefix(pa, pb) || strings.HasPrefix(pb, pa)
	}
}

func testToolMatchesAny(toolName string, patterns []string) bool {
	for _, p := range patterns {
		if strings.HasSuffix(p, "*") {
			if strings.HasPrefix(toolName, strings.TrimSuffix(p, "*")) {
				return true
			}
		} else if toolName == p {
			return true
		}
	}
	return false
}

func TestDefaultStudioCapabilityPoliciesCoverFiveMCPHubsWithoutOverlap(t *testing.T) {
	ctx := context.Background()
	mem := NewMemoryBootstrap()

	expectedHubs := map[string]struct {
		service     string
		sampleTools []string
	}{
		"image-mcp": {
			service:     "image-mcp-server",
			sampleTools: []string{"image.generate", "image.edit", "image.inpaint", "image.faceswap", "image.rate_content"},
		},
		"video-mcp": {
			service:     "video-mcp-server",
			sampleTools: []string{"video.generate", "video.regenerate_2k", "video.character_swap", "video.motion_transfer", "video.status", "video.result", "video.cancel"},
		},
		"speech-mcp": {
			service:     "speech-mcp-server",
			sampleTools: []string{"speech.capabilities", "speech.voices", "speech.create", "speech.status", "speech.result"},
		},
		"music-mcp": {
			service:     "music-mcp-server",
			sampleTools: []string{"music.generate", "duet.plan", "stems.separate", "voice.convert", "lyrics.align", "mix.master", "workflow.preflight"},
		},
		"world-mcp": {
			service: "world-mcp-server",
			sampleTools: []string{
				"world.reconstruct",
				"world.job_status",
				"world.job_cancel",
				"world.job_result",
				"world.publish",
				"world.stage.open",
				"world.stage.status",
				"world.stage.control_light",
				"world.stage.sequence_lights",
				"world.stage.set_camera",
				"world.stage.enhancer.set",
				"world.stage.record_take",
				"world.stage.close",
				"world.stage.replay_render",
			},
		},
	}

	for appID, want := range expectedHubs {
		policy, ok, err := mem.StudioCapabilityPolicy(ctx, appID)
		if err != nil {
			t.Fatalf("StudioCapabilityPolicy(%s): %v", appID, err)
		}
		if !ok {
			t.Fatalf("missing default StudioCapabilityPolicy for %s", appID)
		}
		if policy.AllowNavigation {
			t.Fatalf("%s AllowNavigation = true, want false", appID)
		}
		for _, grant := range []string{"app.request", "navigation.openApp", "artifact.read"} {
			if !slices.Contains(policy.AllowedGrants, grant) {
				t.Fatalf("%s missing grant %q in %v", appID, grant, policy.AllowedGrants)
			}
		}
		if !slices.Contains(policy.AllowedServices, want.service) {
			t.Fatalf("%s missing service %q in %v", appID, want.service, policy.AllowedServices)
		}
		for _, tool := range want.sampleTools {
			if !testToolMatchesAny(tool, policy.AllowedMCPTools) {
				t.Fatalf("%s tool %q not permitted by %v", appID, tool, policy.AllowedMCPTools)
			}
		}
	}

	all, err := mem.ListStudioCapabilityPolicies(ctx)
	if err != nil {
		t.Fatalf("ListStudioCapabilityPolicies: %v", err)
	}
	for i := 0; i < len(all); i++ {
		for j := i + 1; j < len(all); j++ {
			for _, a := range all[i].AllowedMCPTools {
				for _, b := range all[j].AllowedMCPTools {
					if testToolPatternsOverlap(a, b) {
						t.Fatalf("default policy overlap between %s (%q) and %s (%q)", all[i].AppID, a, all[j].AppID, b)
					}
				}
			}
		}
	}
}
