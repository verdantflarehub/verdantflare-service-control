package skillrelease

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func versionFixture(t *testing.T, alter func(*versionManifest, map[string][]byte)) []byte {
	t.Helper()
	id, version := "vf-test", "1.2.3-rc.1+Build.4"
	release := VersionReleaseID(id, version)
	body := []byte("---\nname: vf-test\ndescription: test\n---\n# Test\n")
	packed := makeZIP(t, map[string][]byte{id + "/SKILL.md": body})
	fm := mustJSON(t, map[string]any{"skill_id": id, "files": []map[string]any{{"path": id + "/SKILL.md", "sha256": hash(body), "size": len(body)}}})
	lock := mustJSON(t, map[string]any{"schema_version": VersionSchema, "release_id": release, "source_repository": map[string]any{"commit": strings.Repeat("c", 40), "dirty": false}, "files": map[string]any{"skills/" + id + "/SKILL.md": map[string]any{"sha256": hash(body), "size": len(body)}}})
	c := versionManifest{SchemaVersion: VersionSchema, ReleaseID: release, ReleaseStage: "integration-candidate", Authentication: "unsigned", SourceLockSHA256: hash(lock), Packages: []versionPack{{ID: id, Version: version, Status: "assembled", Requires: []string{}, DependencyLocks: []versionDependency{}, Blockers: []string{}, Artifact: artifact{Path: "packages/" + id + ".zip", FileManifest: "manifests/" + id + ".json", SHA256: hash(packed), Size: uint64(len(packed)), FileManifestSHA256: hash(fm)}}}}
	files := map[string][]byte{"candidate/source-lock.json": lock, "candidate/packages/" + id + ".zip": packed, "candidate/manifests/" + id + ".json": fm, "guides/Install.md": []byte("install version\n"), "guides/USER-SKILLS.md": []byte("use version\n")}
	if alter != nil {
		alter(&c, files)
	}
	manifest := mustJSON(t, c)
	files["candidate/release-manifest.json"] = manifest
	g := guideManifest{ReleaseID: c.ReleaseID, CandidateManifestSHA256: hash(manifest)}
	// Marshal through a map because the guide record has an anonymous type.
	guides := map[string]any{}
	for _, name := range guideNames {
		guides[name] = map[string]any{"sha256": hash(files["guides/"+name]), "size": len(files["guides/"+name])}
	}
	files["guides/guide-manifest.json"] = mustJSON(t, map[string]any{"release_id": g.ReleaseID, "candidate_manifest_sha256": g.CandidateManifestSHA256, "files": guides})
	return makeZIP(t, files)
}

func TestVersionInputSingleTargetAndGuards(t *testing.T) {
	valid := versionFixture(t, nil)
	input, err := ParseHandoffInput(valid)
	if err != nil {
		t.Fatal(err)
	}
	if input.Version == nil || input.SchemaVersion != VersionSchema || input.Version.PackageVersion != "1.2.3-rc.1+Build.4" || len(input.Files) != 4 {
		t.Fatalf("unexpected v4 input: %+v", input)
	}
	for _, file := range input.Files {
		if file.SHA256 != hash(file.Data) {
			t.Fatal("file digest mismatch")
		}
	}
	for name, change := range map[string]func(*versionManifest, map[string][]byte){
		"two-targets":         func(c *versionManifest, _ map[string][]byte) { c.Packages = append(c.Packages, c.Packages[0]) },
		"source-id":           func(c *versionManifest, _ map[string][]byte) { c.ReleaseID = "1.2.3" },
		"semver":              func(c *versionManifest, _ map[string][]byte) { c.Packages[0].Version = "01.2.3" },
		"implicit-dependency": func(c *versionManifest, _ map[string][]byte) { c.Packages[0].Requires = []string{"vf-child"} },
		"floating-dependency": func(c *versionManifest, _ map[string][]byte) {
			c.Packages[0].Requires = []string{"vf-child"}
			c.Packages[0].DependencyLocks = []versionDependency{{SkillID: "vf-child", PackageVersion: "latest", SHA256: strings.Repeat("a", 64)}}
		},
		"extra-entry":         func(_ *versionManifest, files map[string][]byte) { files["extra.txt"] = []byte("unexpected") },
		"claims-installation": func(c *versionManifest, _ map[string][]byte) { c.Installable = true },
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseHandoffInput(versionFixture(t, change)); err == nil {
				t.Fatal("invalid v4 accepted")
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ParseHandoffInputContext(ctx, valid); err != context.Canceled {
		t.Fatalf("cancellation lost: %v", err)
	}
}

func TestVersionStrictJSONAndSemVer(t *testing.T) {
	var value struct {
		Value string `json:"value"`
	}
	for _, raw := range []string{`{"value":"a","value":"b"}`, `{"value":"a","extra":1}`, `{"value":"a"} {}`, `{"value":"a","nested":{"x":1,"x":2}}`} {
		if StrictJSON([]byte(raw), &value) == nil {
			t.Fatalf("invalid JSON accepted: %s", raw)
		}
	}
	for version, want := range map[string]bool{"0.0.0": true, "1.2.3+001": true, "1.2.3-rc.0": true, "1.2.3-a-b": true, "1.0": false, "1.0.0-01": false, "1.0.0+a..b": false, "01.0.0": false, "1.0.0\n": false} {
		if ValidPackageVersion(version) != want {
			t.Errorf("%q expected %v", version, want)
		}
	}
	if VersionReleaseID("skill-one", "1.0.0") == VersionReleaseID("skill-two", "1.0.0") {
		t.Fatal("cross-skill identity collision")
	}
	if len(VersionReleaseID(strings.Repeat("x", 63), "1.0.0")) != 64 {
		t.Fatal("source ID length")
	}
}

func TestVersionRejectsDuplicateManifestIdentity(t *testing.T) {
	raw := versionFixture(t, nil)
	outer, err := archiveEntries(raw)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	for name := range outer {
		files[name], err = readEntry(outer, name)
		if err != nil {
			t.Fatal(err)
		}
	}
	files["candidate/release-manifest.json"] = bytes.Replace(files["candidate/release-manifest.json"], []byte(`"schema_version":`), []byte(`"schema_version":"vf.skills.handoff/v4","schema_version":`), 1)
	if _, err := ParseHandoffInput(makeZIP(t, files)); err == nil {
		t.Fatal("duplicate schema accepted")
	}
}

// Optional interoperability fixture generated by the Python v4 builder, not
// evidence of a trusted GitHub workflow or a real published release.
func TestVersionPythonBuilderFixture(t *testing.T) {
	path := os.Getenv("VF_SKILL_VERSION_ZIP")
	if path == "" {
		t.Skip("VF_SKILL_VERSION_ZIP not set")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	input, err := ParseHandoffInput(data)
	if err != nil {
		t.Fatal(err)
	}
	if input.Version == nil || input.SourceDirty {
		t.Fatal("invalid Python v4 fixture")
	}
	var manifest map[string]any
	for _, file := range input.Files {
		if file.Kind == "manifest" {
			if err := json.Unmarshal(file.Data, &manifest); err != nil {
				t.Fatal(err)
			}
		}
	}
	if manifest["release_id"] != input.ReleaseID {
		t.Fatal("identity mismatch")
	}
}
