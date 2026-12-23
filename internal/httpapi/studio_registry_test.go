package httpapi_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"testing"

	"github.com/verdantflarehub/verdantflare-service-control/internal/control"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

func buildChartArchiveWithExtra(t *testing.T, chartName, chartVersion, appVersion, serviceName string, extra map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	files := map[string][]byte{
		chartName + "/Chart.yaml": []byte(fmt.Sprintf(`apiVersion: v2
name: %s
type: application
version: %s
appVersion: %q
description: "Test Studio Chart"
`, chartName, chartVersion, appVersion)),
		chartName + "/values.yaml": []byte(`image:
  repository: registry.verdantflare.ai/apps/test
  tag: 0.1.0
  digest: sha256:3333333333333333333333333333333333333333333333333333333333333333
  pullPolicy: Always
resources:
  requests:
    nvidia.com/gpu: 1
  limits:
    nvidia.com/gpu: 1
storage:
  existingClaim: test-pvc
`),
		chartName + "/templates/deployment.yaml": []byte(fmt.Sprintf(`apiVersion: apps/v1
kind: Deployment
metadata:
  name: %s
`, serviceName)),
		chartName + "/templates/service.yaml": []byte(fmt.Sprintf(`apiVersion: v1
kind: Service
metadata:
  name: %s
  namespace: {{ .Release.Namespace }}
spec:
  type: ClusterIP
  ports:
    - name: business
      port: 8443
`, serviceName)),
		chartName + "/values.schema.json": []byte(`{"type":"object"}`),
	}
	for k, v := range extra {
		files[chartName+"/"+k] = v
	}

	for name, raw := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(raw))}); err != nil {
			t.Fatalf("write tar header %s: %v", name, err)
		}
		if _, err := tw.Write(raw); err != nil {
			t.Fatalf("write tar content %s: %v", name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	return buf.Bytes()
}

func makeOCIArtifactFromPackage(t *testing.T, chartName, chartVersion string, pkgBytes []byte) testOCIRegistryArtifact {
	t.Helper()
	pkgSum := sha256.Sum256(pkgBytes)
	pkgDigest := "sha256:" + hex.EncodeToString(pkgSum[:])

	configBytes := []byte(`{"name":"` + chartName + `","version":"` + chartVersion + `"}`)
	cfgSum := sha256.Sum256(configBytes)
	cfgDigest := "sha256:" + hex.EncodeToString(cfgSum[:])

	manifestMap := map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.manifest.v1+json",
		"config": map[string]any{
			"mediaType": "application/vnd.cncf.helm.config.v1+json",
			"digest":    cfgDigest,
			"size":      len(configBytes),
		},
		"layers": []map[string]any{
			{
				"mediaType": "application/vnd.cncf.helm.chart.content.v1.tar+gzip",
				"digest":    pkgDigest,
				"size":      len(pkgBytes),
			},
		},
	}
	manifestBytes, err := json.Marshal(manifestMap)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	manifestSum := sha256.Sum256(manifestBytes)
	manifestDigest := "sha256:" + hex.EncodeToString(manifestSum[:])

	return testOCIRegistryArtifact{
		ManifestBytes:  manifestBytes,
		ManifestDigest: manifestDigest,
		PackageBytes:   pkgBytes,
		PackageDigest:  pkgDigest,
	}
}

func buildStudioFiles(t *testing.T, appID, version, origin, mcpService string, grants, tools []string, includeNav bool) (map[string][]byte, string, string) {
	t.Helper()
	// Use non-canonical whitespace in asset-index.json to verify raw-byte SHA-256 is preserved.
	indexRaw := []byte("{\n  \"schemaVersion\": 1,\n  \"files\": {\n    \"index.html\": \"1111111111111111111111111111111111111111111111111111111111111111\"\n  }\n}\n")
	indexSum := sha256.Sum256(indexRaw)
	artifactDigest := "sha256:" + hex.EncodeToString(indexSum[:])

	// Non-canonical whitespace and key order: jsonb and json.Marshal would both rewrite these bytes.
	declRaw := []byte(fmt.Sprintf(`{"schemaVersion":1, "appVersion":%q, "appId":%q, "dashboard":{"entryRef":"dashboard/index.html","artifactDigest":%q,"adapter":"wujie","sdkMajor":1,"minimumSdkVersion":"1.1.0","requiredCapabilities":["app.request"],"optionalCapabilities":[],"appApiPolicyRef":"world-test-v1","keepAlive":true,"ownsBreadcrumb":true}}`+"\n", version, appID, artifactDigest))
	declSum := sha256.Sum256(declRaw)
	declDigest := "sha256:" + hex.EncodeToString(declSum[:])

	regObj := map[string]any{
		"appApiPolicyRef": "world-test-v1",
		"backend": map[string]any{
			"origin":          origin,
			"tokenEnv":        "STUDIO_APP_WORLD_TOKEN",
			"declarationPath": "/internal/dashboard/declaration",
			"indexPath":       "/internal/dashboard/index",
			"assetPath":       "/internal/dashboard/assets/",
			"assetPrefix":     "dashboard/",
		},
		"grants": grants,
		"rules": []map[string]any{
			{
				"method":       "POST",
				"path":         "/api/v1/world/list",
				"upstreamPath": "/api/v1/world/list",
				"maxBody":      16384,
			},
		},
		"mcp": map[string]any{
			"service": mcpService,
			"tools":   tools,
		},
	}
	regRaw, err := json.Marshal(regObj)
	if err != nil {
		t.Fatalf("marshal registration: %v", err)
	}
	out := map[string][]byte{
		"studio/asset-index.json":           indexRaw,
		"studio/dashboard-declaration.json": declRaw,
		"studio/registration.json":          regRaw,
	}
	if includeNav {
		navRaw := []byte(fmt.Sprintf(`{"schemaVersion":1,"appId":%q,"appVersion":%q,"artifactDigest":%q,"entry":{"entryId":"main","title":"数字世界","iconRef":"globe","route":"/","accessRuleRef":"world-read"}}`, appID, version, artifactDigest))
		out["studio/navigation-declaration.json"] = navRaw
	}
	return out, artifactDigest, declDigest
}

func TestStudioPackageRegistrationAndCapabilityCeilingsS5(t *testing.T) {
	// Valid world-mcp package
	validFiles, validArtifactDigest, validDeclDigest := buildStudioFiles(
		t, "world-mcp", "0.2.0",
		"https://world-mcp-server.verdantflare-app.svc.cluster.local:8443",
		"world-mcp-server",
		[]string{"app.request", "artifact.read"},
		[]string{"world.reconstruct", "world.job_status", "world.publish"},
		false,
	)
	validPkg := buildChartArchiveWithExtra(t, "world-mcp", "0.2.0", "0.2.0", "world-mcp-server", validFiles)
	validArt := makeOCIArtifactFromPackage(t, "world-mcp", "0.2.0", validPkg)

	// Valid world package with navigation
	validWorldFiles, worldArtifactDigest, _ := buildStudioFiles(
		t, "world", "0.1.78",
		"https://app-world.verdantflare-app.svc.cluster.local:8443",
		"app-world",
		[]string{"app.request", "navigation.request"},
		[]string{"world.get", "world.list"},
		true,
	)
	validWorldPkg := buildChartArchiveWithExtra(t, "world", "0.1.78", "0.1.78", "app-world", validWorldFiles)
	validWorldArt := makeOCIArtifactFromPackage(t, "world", "0.1.78", validWorldPkg)

	// Unauthorized #1: backend points to another app's Service
	badBackendFiles, _, _ := buildStudioFiles(
		t, "world-mcp", "0.2.1",
		"https://app-project.verdantflare-app.svc.cluster.local:8443",
		"world-mcp-server",
		[]string{"app.request"},
		[]string{"world.reconstruct"},
		false,
	)
	badBackendPkg := buildChartArchiveWithExtra(t, "world-mcp", "0.2.1", "0.2.1", "world-mcp-server", badBackendFiles)
	badBackendArt := makeOCIArtifactFromPackage(t, "world-mcp", "0.2.1", badBackendPkg)

	// Unauthorized #2: grants outside whitelist
	badGrantFiles, _, _ := buildStudioFiles(
		t, "world-mcp", "0.2.2",
		"https://world-mcp-server.verdantflare-app.svc.cluster.local:8443",
		"world-mcp-server",
		[]string{"app.request", "platform.root"},
		[]string{"world.reconstruct"},
		false,
	)
	badGrantPkg := buildChartArchiveWithExtra(t, "world-mcp", "0.2.2", "0.2.2", "world-mcp-server", badGrantFiles)
	badGrantArt := makeOCIArtifactFromPackage(t, "world-mcp", "0.2.2", badGrantPkg)

	// Unauthorized #3: MCP tool prefix outside whitelist
	badToolFiles, _, _ := buildStudioFiles(
		t, "world-mcp", "0.2.3",
		"https://world-mcp-server.verdantflare-app.svc.cluster.local:8443",
		"world-mcp-server",
		[]string{"app.request"},
		[]string{"world.reconstruct", "project.commit"},
		false,
	)
	badToolPkg := buildChartArchiveWithExtra(t, "world-mcp", "0.2.3", "0.2.3", "world-mcp-server", badToolFiles)
	badToolArt := makeOCIArtifactFromPackage(t, "world-mcp", "0.2.3", badToolPkg)

	artifacts := map[string]testOCIRegistryArtifact{
		"world-mcp:0.2.0": validArt,
		"world:0.1.78":    validWorldArt,
		"world-mcp:0.2.1": badBackendArt,
		"world-mcp:0.2.2": badGrantArt,
		"world-mcp:0.2.3": badToolArt,
	}
	blobs := map[string][]byte{
		"world-mcp:" + validArt.PackageDigest:      validArt.PackageBytes,
		"world:" + validWorldArt.PackageDigest:     validWorldArt.PackageBytes,
		"world-mcp:" + badBackendArt.PackageDigest: badBackendArt.PackageBytes,
		"world-mcp:" + badGrantArt.PackageDigest:   badGrantArt.PackageBytes,
		"world-mcp:" + badToolArt.PackageDigest:    badToolArt.PackageBytes,
	}

	server := newTestServerWithOCIRegistry(t, artifacts, blobs)
	worldMCP := createTestAppV2(t, server, "world-mcp", "World MCP", "video")
	createTestAppV2(t, server, "world", "数字世界", "system")

	countVersions := func(appID string) int {
		t.Helper()
		res := request(t, server, http.MethodGet, "/api/control/ops/v2/apps/"+appID+"/versions", nil)
		defer res.Body.Close()
		var out struct {
			Items []domain.AppVersion `json:"items"`
		}
		decode(t, res, &out)
		return len(out.Items)
	}

	// 1. Register three unauthorized packages across both normal (/ops/apps) and OCI (/ops/v2/apps) endpoints,
	//    plus retry; every attempt must be rejected with distinct code and persist 0 AppVersions.
	badCases := []struct {
		name     string
		version  string
		art      testOCIRegistryArtifact
		wantCode string
	}{
		{"backend_out_of_chart", "0.2.1", badBackendArt, "STUDIO_BACKEND_FORBIDDEN"},
		{"grant_out_of_ceiling", "0.2.2", badGrantArt, "STUDIO_GRANT_FORBIDDEN"},
		{"mcp_tool_out_of_ceiling", "0.2.3", badToolArt, "STUDIO_MCP_TOOL_FORBIDDEN"},
	}
	for _, tc := range badCases {
		payload := map[string]any{
			"version": tc.version,
			"chart": map[string]any{
				"ociRef":         "oci://registry.verdantflare.ai/charts/world-mcp",
				"version":        tc.version,
				"manifestDigest": tc.art.ManifestDigest,
				"packageDigest":  tc.art.PackageDigest,
			},
			"releaseNotes": "unauthorized test " + tc.name,
		}
		for _, endpoint := range []string{
			"/api/control/ops/apps/world-mcp/versions",
			"/api/control/ops/v2/apps/world-mcp/versions",
			"/api/control/ops/v2/apps/world-mcp/versions", // retry
		} {
			res := request(t, server, http.MethodPost, endpoint, payload)
			body := readBody(t, res)
			res.Body.Close()
			if res.StatusCode != http.StatusUnprocessableEntity {
				t.Fatalf("%s via %s status = %d, want 422, body = %s", tc.name, endpoint, res.StatusCode, body)
			}
			var errResp struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			if err := json.Unmarshal([]byte(body), &errResp); err != nil || errResp.Error.Code != tc.wantCode {
				t.Fatalf("%s via %s code = %q, want %q (body=%s)", tc.name, endpoint, errResp.Error.Code, tc.wantCode, body)
			}
			// Verify version detail is absent
			getRes := request(t, server, http.MethodGet, "/api/control/ops/v2/apps/world-mcp/versions/"+tc.version, nil)
			getRes.Body.Close()
			if getRes.StatusCode != http.StatusNotFound {
				t.Fatalf("%s persisted unexpectedly, GET status = %d", tc.name, getRes.StatusCode)
			}
		}
	}
	if got := countVersions("world-mcp"); got != 0 {
		t.Fatalf("world-mcp stored versions after rejections = %d, want 0", got)
	}

	// 2. Register valid world-mcp via OCI endpoint, then retry idempotently.
	validPayload := map[string]any{
		"version": "0.2.0",
		"chart": map[string]any{
			"ociRef":         "oci://registry.verdantflare.ai/charts/world-mcp",
			"version":        "0.2.0",
			"manifestDigest": validArt.ManifestDigest,
			"packageDigest":  validArt.PackageDigest,
		},
		"releaseNotes": "valid world-mcp",
	}
	res := request(t, server, http.MethodPost, "/api/control/ops/v2/apps/world-mcp/versions", validPayload)
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("valid OCI register status = %d, body = %s", res.StatusCode, readBody(t, res))
	}
	var created domain.AppVersion
	decode(t, res, &created)
	res.Body.Close()
	if created.Studio == nil || created.Studio.Dashboard == nil || created.Studio.MCP == nil {
		t.Fatalf("missing studio block: %+v", created.Studio)
	}
	if created.Studio.Dashboard.ArtifactDigest != validArtifactDigest || created.Studio.Dashboard.DeclarationDigest != validDeclDigest {
		t.Fatalf("digests mismatch: got artifact=%s decl=%s", created.Studio.Dashboard.ArtifactDigest, created.Studio.Dashboard.DeclarationDigest)
	}
	if created.Studio.Navigation != nil || created.Studio.Digest == "" {
		t.Fatalf("unexpected navigation or empty digest: %+v", created.Studio)
	}

	// Same-version retry must succeed with 200 and keep count at 1.
	retryRes := request(t, server, http.MethodPost, "/api/control/ops/v2/apps/world-mcp/versions", validPayload)
	if retryRes.StatusCode != http.StatusOK {
		t.Fatalf("retry status = %d, body = %s", retryRes.StatusCode, readBody(t, retryRes))
	}
	retryRes.Body.Close()
	if got := countVersions("world-mcp"); got != 1 {
		t.Fatalf("world-mcp stored versions after valid+retry = %d, want 1", got)
	}

	// Normal registration path (/ops/apps/{appID}/versions) for world with navigation.
	worldPayload := map[string]any{
		"version": "0.1.78",
		"chart": map[string]any{
			"ociRef":         "oci://registry.verdantflare.ai/charts/world",
			"version":        "0.1.78",
			"manifestDigest": validWorldArt.ManifestDigest,
			"packageDigest":  validWorldArt.PackageDigest,
		},
		"releaseNotes": "valid world via normal endpoint",
	}
	wRes := request(t, server, http.MethodPost, "/api/control/ops/apps/world/versions", worldPayload)
	if wRes.StatusCode != http.StatusCreated {
		t.Fatalf("normal register world status = %d, body = %s", wRes.StatusCode, readBody(t, wRes))
	}
	var wCreated domain.AppVersion
	decode(t, wRes, &wCreated)
	wRes.Body.Close()
	if wCreated.Studio == nil || wCreated.Studio.Navigation == nil || wCreated.Studio.Navigation.ArtifactDigest != worldArtifactDigest {
		t.Fatalf("world studio navigation mismatch: %+v", wCreated.Studio)
	}

	// Publish world-mcp and read back via Station v2 version detail endpoint.
	patchRes := requestWithHeaders(t, server, http.MethodPatch, "/api/control/ops/v2/apps/world-mcp", map[string]any{
		"developer":     "VerdantFlare",
		"summary":       "World MCP 3D 任务中枢",
		"description":   "World MCP 负责 3D 场景重建作业与 GPU 调度。",
		"publicIconUrl": "https://cdn.verdantflare.ai/icons/world-mcp.png",
		"showcase": map[string]any{
			"screenshots": []string{"https://cdn.verdantflare.ai/shots/world-mcp-1.png"},
			"highlights":  []string{"支持 WorldMirror 重建任务"},
			"whatsNew":    "首个独立发行版本",
			"permissions": []string{"读取项目修订"},
			"websiteUrl":  "https://verdantflare.ai/apps/world-mcp",
			"docsUrl":     "https://docs.verdantflare.ai/world-mcp",
			"sourceUrl":   "https://github.com/verdantflarehub/verdantflare-app-world",
			"license":     "Apache-2.0",
			"languages":   "中文, English",
			"platforms":   "Linux amd64",
		},
	}, map[string]string{"If-Match": fmt.Sprintf("app:world-mcp:%d", worldMCP.Revision)})
	if patchRes.StatusCode != http.StatusOK {
		t.Fatalf("patch world-mcp status = %d, body = %s", patchRes.StatusCode, readBody(t, patchRes))
	}
	var patched domain.App
	decode(t, patchRes, &patched)
	patchRes.Body.Close()

	relRes := requestWithHeaders(t, server, http.MethodPut, "/api/control/ops/v2/apps/world-mcp/release", map[string]any{
		"version": "0.2.0",
	}, map[string]string{"If-Match": fmt.Sprintf("app:world-mcp:%d", patched.Revision)})
	if relRes.StatusCode != http.StatusOK {
		t.Fatalf("select release status = %d, body = %s", relRes.StatusCode, readBody(t, relRes))
	}
	relRes.Body.Close()

	stationRes := requestWithHeaders(t, server, http.MethodGet, "/api/control/station/v2/apps/world-mcp/versions/0.2.0", nil, map[string]string{
		"X-VF-Login-Subject": "logto_01vf9k2",
	})
	if stationRes.StatusCode != http.StatusOK {
		t.Fatalf("station version detail status = %d, body = %s", stationRes.StatusCode, readBody(t, stationRes))
	}
	var stationVer domain.AppVersion
	decode(t, stationRes, &stationVer)
	stationRes.Body.Close()
	if stationVer.Studio == nil || stationVer.Studio.Digest != created.Studio.Digest || len(stationVer.Studio.MCP.Tools) != 3 {
		t.Fatalf("station version studio mismatch: %+v", stationVer.Studio)
	}
	if sum := sha256.Sum256(stationVer.Studio.DashboardDeclarationBytes); "sha256:"+hex.EncodeToString(sum[:]) != stationVer.Studio.Dashboard.DeclarationDigest {
		t.Fatalf("station version detail declaration bytes do not match declarationDigest: %q", stationVer.Studio.DashboardDeclarationBytes)
	}
}

func TestStudioCapabilityPolicyOverlapRejectionAndAudit(t *testing.T) {
	server := newTestServerWithOCIRegistry(t, nil, nil)

	// Overlapping exact tool name with world-mcp ("world.reconstruct")
	overlapExact := request(t, server, http.MethodPut, "/api/control/ops/v2/studio-policies/other-app", map[string]any{
		"allowedGrants":   []string{"app.request"},
		"allowedServices": []string{"other-app"},
		"allowedMcpTools": []string{"world.reconstruct"},
		"allowNavigation": false,
	})
	body := readBody(t, overlapExact)
	overlapExact.Body.Close()
	if overlapExact.StatusCode != http.StatusConflict {
		t.Fatalf("exact overlap status = %d, want 409, body = %s", overlapExact.StatusCode, body)
	}

	// Overlapping prefix with world-mcp ("world.job_*")
	overlapPrefix := request(t, server, http.MethodPut, "/api/control/ops/v2/studio-policies/other-app", map[string]any{
		"allowedGrants":   []string{"app.request"},
		"allowedServices": []string{"other-app"},
		"allowedMcpTools": []string{"world.job_custom"},
		"allowNavigation": false,
	})
	overlapPrefix.Body.Close()
	if overlapPrefix.StatusCode != http.StatusConflict {
		t.Fatalf("prefix overlap status = %d, want 409", overlapPrefix.StatusCode)
	}

	// Broader prefix covering existing world-mcp prefix
	overlapBroad := request(t, server, http.MethodPut, "/api/control/ops/v2/studio-policies/other-app", map[string]any{
		"allowedGrants":   []string{"app.request"},
		"allowedServices": []string{"other-app"},
		"allowedMcpTools": []string{"world.*"},
		"allowNavigation": false,
	})
	overlapBroad.Body.Close()
	if overlapBroad.StatusCode != http.StatusConflict {
		t.Fatalf("broad prefix overlap status = %d, want 409", overlapBroad.StatusCode)
	}

	// Non-overlapping policy succeeds and records audit
	okRes := request(t, server, http.MethodPut, "/api/control/ops/v2/studio-policies/other-app", map[string]any{
		"allowedGrants":   []string{"app.request"},
		"allowedServices": []string{"other-app"},
		"allowedMcpTools": []string{"other.run", "other.job_*"},
		"allowNavigation": false,
	})
	if okRes.StatusCode != http.StatusOK {
		t.Fatalf("valid policy status = %d, body = %s", okRes.StatusCode, readBody(t, okRes))
	}
	okRes.Body.Close()

	auditRes := request(t, server, http.MethodGet, "/api/control/ops/v2/studio-policies/other-app/audit", nil)
	if auditRes.StatusCode != http.StatusOK {
		t.Fatalf("audit status = %d", auditRes.StatusCode)
	}
	var auditOut struct {
		Items []domain.StudioCapabilityPolicyAuditEvent `json:"items"`
	}
	decode(t, auditRes, &auditOut)
	auditRes.Body.Close()
	if len(auditOut.Items) != 1 || auditOut.Items[0].AppID != "other-app" || auditOut.Items[0].Action != "create" {
		t.Fatalf("unexpected audit events: %+v", auditOut.Items)
	}
}

func TestChartAuditInspectsStudioPackage(t *testing.T) {
	server := newTestServerWithOCIRegistry(t, nil, nil)
	createTestAppV2(t, server, "world-mcp", "World MCP", "video")

	badFiles, _, _ := buildStudioFiles(
		t, "world-mcp", "0.2.1",
		"https://app-project.verdantflare-app.svc.cluster.local:8443",
		"world-mcp-server",
		[]string{"app.request"},
		[]string{"world.reconstruct"},
		false,
	)
	pkg := buildChartArchiveWithExtra(t, "world-mcp", "0.2.1", "0.2.1", "world-mcp-server", badFiles)

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("chart", "world-mcp-0.2.1.tgz")
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, err := part.Write(pkg); err != nil {
		t.Fatalf("write pkg: %v", err)
	}
	writer.Close()

	req, _ := http.NewRequest(http.MethodPost, server.URL+"/api/control/ops/apps/world-mcp/chart-audits", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("X-VF-Login-Subject", "logto_01vf9k2")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do chart audit: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("chart audit status = %d, body = %s", resp.StatusCode, readBody(t, resp))
	}
	var report control.ChartAuditReport
	decode(t, resp, &report)
	if report.StaticChecksPassed {
		t.Fatalf("expected studio_registration audit check to block: %+v", report.Checks)
	}
	found := false
	for _, c := range report.Checks {
		if c.Code == "studio_registration" && c.Status == "blocked" {
			found = true
		}
	}
	if !found {
		t.Fatalf("studio_registration blocked check not found: %+v", report.Checks)
	}
}
