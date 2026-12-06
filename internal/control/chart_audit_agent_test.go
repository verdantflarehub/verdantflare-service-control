package control

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"strings"
	"testing"
)

func TestChartAuditReadsGPUFromChartDeclaration(t *testing.T) {
	buildArchive := func(resourcesYAML string) []byte {
		files := map[string]string{
			"Chart.yaml":                "apiVersion: v2\nname: hermes-agent\ntype: application\nversion: 0.1.0\nappVersion: 1.0.0\n",
			"values.yaml":               "image:\n  repository: registry.example.test/hermes-agent\n  tag: 1.0.0\n  digest: sha256:" + strings.Repeat("a", 64) + "\n  pullPolicy: Always\n" + resourcesYAML + "storage:\n  create: true\n  size: 10Gi\n  storageClassName: standard\n",
			"values.schema.json":        `{"type":"object"}`,
			"templates/deployment.yaml": "kind: Deployment\n",
			"templates/service.yaml":    "kind: Service\ntype: ClusterIP\n",
			"templates/pvc.yaml":        "kind: PersistentVolumeClaim\n",
		}
		var archive bytes.Buffer
		gzipWriter := gzip.NewWriter(&archive)
		tarWriter := tar.NewWriter(gzipWriter)
		for name, content := range files {
			if err := tarWriter.WriteHeader(&tar.Header{Name: "hermes-agent/" + name, Mode: 0644, Size: int64(len(content))}); err != nil {
				t.Fatal(err)
			}
			if _, err := tarWriter.Write([]byte(content)); err != nil {
				t.Fatal(err)
			}
		}
		if err := tarWriter.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gzipWriter.Close(); err != nil {
			t.Fatal(err)
		}
		return archive.Bytes()
	}

	cases := []struct {
		name      string
		resources string
		want      string
	}{
		{
			name:      "cpu_only_chart_passes",
			resources: "resources:\n  requests: {cpu: 1}\n  limits: {cpu: 2}\n",
			want:      "passed",
		},
		{
			name:      "gpu_chart_with_requests_and_limits_passes",
			resources: "resources:\n  requests:\n    nvidia.com/gpu: 1\n  limits:\n    nvidia.com/gpu: 1\n",
			want:      "passed",
		},
		{
			name:      "gpu_chart_missing_limits_blocked",
			resources: "resources:\n  requests:\n    nvidia.com/gpu: 1\n",
			want:      "blocked",
		},
		{
			name:      "gpu_chart_zero_value_blocked",
			resources: "resources:\n  requests:\n    nvidia.com/gpu: 0\n  limits:\n    nvidia.com/gpu: 0\n",
			want:      "blocked",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			report, err := inspectChart("hermes-agent", buildArchive(tc.resources))
			if err != nil {
				t.Fatal(err)
			}
			for _, check := range report.Checks {
				if check.Code == "gpu_resources" {
					if check.Status != tc.want {
						t.Fatalf("gpu_resources check = %s, want %s (%s)", check.Status, tc.want, check.Detail)
					}
					return
				}
			}
			t.Fatalf("missing gpu_resources check")
		})
	}
}
