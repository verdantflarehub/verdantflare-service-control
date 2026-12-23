package store

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

func defaultStudioCapabilityPolicies() map[string]domain.StudioCapabilityPolicy {
	policies := map[string]domain.StudioCapabilityPolicy{
		"world": {
			AppID: "world",
			AllowedGrants: []string{
				"app.request",
				"navigation.request",
				"navigation.openApp",
				"artifact.read",
				"artifact.write",
			},
			AllowedServices: []string{"app-world"},
			AllowedMCPTools: []string{
				"world.register",
				"world.get",
				"world.list",
				"world.commit_status",
				"world.grant",
				"world.revoke",
				"world.analyze",
				"world.draft",
				"world.draft.*",
				"world.review_*",
			},
			AllowNavigation: true,
			Revision:        1,
		},
		"world-mcp": {
			AppID: "world-mcp",
			AllowedGrants: []string{
				"app.request",
				"navigation.request",
				"navigation.openApp",
				"artifact.read",
				"artifact.write",
			},
			AllowedServices: []string{"world-mcp-server"},
			AllowedMCPTools: []string{
				"world.reconstruct",
				"world.job_*",
				"world.publish",
				"world.stage.*",
			},
			AllowNavigation: false,
			Revision:        1,
		},
		"image-mcp": {
			AppID: "image-mcp",
			AllowedGrants: []string{
				"app.request",
				"navigation.request",
				"navigation.openApp",
				"context.read",
				"artifact.read",
				"artifact.write",
				"image.creation",
			},
			AllowedServices: []string{"image-mcp-server"},
			AllowedMCPTools: []string{
				"image.*",
			},
			AllowNavigation: false,
			Revision:        1,
		},
		"video-mcp": {
			AppID: "video-mcp",
			AllowedGrants: []string{
				"app.request",
				"navigation.request",
				"navigation.openApp",
				"context.read",
				"artifact.read",
				"artifact.write",
				"video.creation",
			},
			AllowedServices: []string{"video-mcp-server"},
			AllowedMCPTools: []string{
				"video.*",
			},
			AllowNavigation: false,
			Revision:        1,
		},
		"speech-mcp": {
			AppID: "speech-mcp",
			AllowedGrants: []string{
				"app.request",
				"navigation.request",
				"navigation.openApp",
				"context.read",
				"artifact.read",
				"artifact.write",
				"speech.creation",
			},
			AllowedServices: []string{"speech-mcp-server"},
			AllowedMCPTools: []string{
				"speech.*",
			},
			AllowNavigation: false,
			Revision:        1,
		},
		"music-mcp": {
			AppID: "music-mcp",
			AllowedGrants: []string{
				"app.request",
				"navigation.request",
				"navigation.openApp",
				"context.read",
				"artifact.read",
				"artifact.write",
				"music.creation",
			},
			AllowedServices: []string{"music-mcp-server"},
			AllowedMCPTools: []string{
				"music.*",
				"duet.*",
				"stems.*",
				"voice.*",
				"lyrics.*",
				"mix.*",
				"workflow.preflight",
				"asset.import",
			},
			AllowNavigation: false,
			Revision:        1,
		},
	}
	for appID, tool := range map[string]string{
		"image-sr": "imagesr.*", "image-moss": "imagemoss.*", "image-face-fusion": "facefusion.*",
		"photocraft": "photocraft.*", "speech-indextts2": "indextts2.*", "speech-cosyvoice3": "cosyvoice3.*",
		"world-mirror": "worldmirror.*", "world-3dgs": "world3dgs.*", "world-dlss5": "worlddlss5.*",
		"music-minimax-music3": "music3.*", "music-ace-step": "acestep.*", "music-uvr5": "uvr5.*",
		"music-rvc": "rvc.*", "music-yue2": "yue2.*", "video-lipsync": "videolipsync.*",
		"video-minimax-h3-character-swap": "h3charswap.*", "video-minimax-h3-motion-transfer": "h3motion.*", "video-engine-cluster": "videoh3.*",
	} {
		services := []string{appID + "-control"}
		if appID == "photocraft" {
			services = append(services, "photocraft-mcp-server")
		}
		policies[appID] = domain.StudioCapabilityPolicy{AppID: appID, AllowedGrants: []string{"app.request", "artifact.read", "artifact.write"}, AllowedServices: services, AllowedMCPTools: []string{tool}, AllowNavigation: false, Revision: 1}
	}
	return policies
}

// Persisted administrator revisions replace entire defaults, including empty grants.
func mergedStudioPolicies(stored map[string]domain.StudioCapabilityPolicy) map[string]domain.StudioCapabilityPolicy {
	out := defaultStudioCapabilityPolicies()
	for id, policy := range stored {
		// Snapshots also contain the original, unedited built-ins. Only those
		// exact seeds inherit the new grant; never merge into an admin policy.
		switch id {
		case "image-mcp", "video-mcp", "speech-mcp", "music-mcp":
			seed := out[id]
			grant := strings.TrimSuffix(id, "-mcp") + ".creation"
			seed.AllowedGrants = slices.DeleteFunc(slices.Clone(seed.AllowedGrants), func(g string) bool { return g == grant })
			if reflect.DeepEqual(policy, seed) {
				continue
			}
		}
		out[id] = cloneStudioPolicy(policy)
	}
	return out
}

func cloneStudioPolicy(p domain.StudioCapabilityPolicy) domain.StudioCapabilityPolicy {
	p.AllowedGrants = slices.Clone(p.AllowedGrants)
	if p.AllowedGrants == nil {
		p.AllowedGrants = []string{}
	}
	p.AllowedServices = slices.Clone(p.AllowedServices)
	if p.AllowedServices == nil {
		p.AllowedServices = []string{}
	}
	p.AllowedMCPTools = slices.Clone(p.AllowedMCPTools)
	if p.AllowedMCPTools == nil {
		p.AllowedMCPTools = []string{}
	}
	return p
}

func cloneAppVersionStudio(s *domain.AppVersionStudio) *domain.AppVersionStudio {
	if s == nil {
		return nil
	}
	out := &domain.AppVersionStudio{
		SchemaVersion:             s.SchemaVersion,
		DashboardDeclaration:      slices.Clone(s.DashboardDeclaration),
		DashboardDeclarationBytes: slices.Clone(s.DashboardDeclarationBytes),
		Digest:                    s.Digest,
	}
	if s.Dashboard != nil {
		d := *s.Dashboard
		d.Grants = slices.Clone(s.Dashboard.Grants)
		d.Rules = slices.Clone(s.Dashboard.Rules)
		if len(s.Dashboard.InstanceEntries) > 0 {
			entries := make([]domain.StudioInstanceEntry, len(s.Dashboard.InstanceEntries))
			for i, e := range s.Dashboard.InstanceEntries {
				e.Rules = slices.Clone(e.Rules)
				entries[i] = e
			}
			d.InstanceEntries = entries
		}
		out.Dashboard = &d
	}
	if s.Navigation != nil {
		n := *s.Navigation
		n.Declaration = slices.Clone(s.Navigation.Declaration)
		n.DeclarationBytes = slices.Clone(s.Navigation.DeclarationBytes)
		out.Navigation = &n
	}
	if s.MCP != nil {
		m := *s.MCP
		m.Tools = slices.Clone(s.MCP.Tools)
		out.MCP = &m
	}
	return out
}

func (m *Memory) ensureStudioPoliciesLocked() {
	m.studioPolicies = mergedStudioPolicies(m.studioPolicies)
}

func (m *Memory) ListStudioCapabilityPolicies(_ context.Context) ([]domain.StudioCapabilityPolicy, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	src := mergedStudioPolicies(m.studioPolicies)
	items := make([]domain.StudioCapabilityPolicy, 0, len(src))
	for _, p := range src {
		items = append(items, cloneStudioPolicy(p))
	}
	sort.Slice(items, func(i, j int) bool { return items[i].AppID < items[j].AppID })
	return items, nil
}

func (m *Memory) StudioCapabilityPolicy(_ context.Context, appID string) (domain.StudioCapabilityPolicy, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	src := mergedStudioPolicies(m.studioPolicies)
	p, ok := src[appID]
	if !ok {
		return domain.StudioCapabilityPolicy{}, false, nil
	}
	return cloneStudioPolicy(p), true, nil
}

func (m *Memory) UpsertStudioCapabilityPolicy(_ context.Context, policy domain.StudioCapabilityPolicy, actor string) (domain.StudioCapabilityPolicy, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureStudioPoliciesLocked()
	action := "create"
	rev := 1
	if prev, ok := m.studioPolicies[policy.AppID]; ok {
		action = "update"
		rev = prev.Revision + 1
	}
	now := time.Now().UTC()
	stored := cloneStudioPolicy(policy)
	stored.Revision = rev
	stored.UpdatedAt = now.Format(time.RFC3339)
	stored.UpdatedBy = actor
	m.studioPolicies[stored.AppID] = stored
	m.studioPolicyAudit = append(m.studioPolicyAudit, domain.StudioCapabilityPolicyAuditEvent{
		ID:        fmt.Sprintf("spaudit_%s_%d", stored.AppID, rev),
		AppID:     stored.AppID,
		Actor:     actor,
		Action:    action,
		Revision:  rev,
		Policy:    cloneStudioPolicy(stored),
		CreatedAt: now,
	})
	return cloneStudioPolicy(stored), nil
}

func (m *Memory) ListStudioCapabilityPolicyAudit(_ context.Context, appID string) ([]domain.StudioCapabilityPolicyAuditEvent, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]domain.StudioCapabilityPolicyAuditEvent, 0)
	for _, ev := range m.studioPolicyAudit {
		if appID == "" || ev.AppID == appID {
			ev.Policy = cloneStudioPolicy(ev.Policy)
			out = append(out, ev)
		}
	}
	return out, nil
}

func (p *Postgres) ListStudioCapabilityPolicies(ctx context.Context) ([]domain.StudioCapabilityPolicy, error) {
	m, err := p.read(ctx)
	if err != nil {
		return nil, err
	}
	return m.ListStudioCapabilityPolicies(ctx)
}

func (p *Postgres) StudioCapabilityPolicy(ctx context.Context, appID string) (domain.StudioCapabilityPolicy, bool, error) {
	m, err := p.read(ctx)
	if err != nil {
		return domain.StudioCapabilityPolicy{}, false, err
	}
	return m.StudioCapabilityPolicy(ctx, appID)
}

func (p *Postgres) UpsertStudioCapabilityPolicy(ctx context.Context, policy domain.StudioCapabilityPolicy, actor string) (result domain.StudioCapabilityPolicy, err error) {
	err = p.mutate(ctx, func(m *Memory) error {
		var e error
		result, e = m.UpsertStudioCapabilityPolicy(ctx, policy, actor)
		return e
	})
	return
}

func (p *Postgres) ListStudioCapabilityPolicyAudit(ctx context.Context, appID string) ([]domain.StudioCapabilityPolicyAuditEvent, error) {
	m, err := p.read(ctx)
	if err != nil {
		return nil, err
	}
	return m.ListStudioCapabilityPolicyAudit(ctx, appID)
}
