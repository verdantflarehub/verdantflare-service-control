package skillrelease

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

const VersionSchema = "vf.skills.handoff/v4"

type VersionInput struct {
	SkillID          string
	PackageVersion   string
	SourceLockSHA256 string
	Dependencies     []domain.SkillVersionRef
}

type versionDependency struct {
	SkillID         string `json:"skill_id"`
	PackageVersion  string `json:"package_version,omitempty"`
	LegacyReleaseID string `json:"legacy_release_id,omitempty"`
	SHA256          string `json:"sha256"`
}

type versionPack struct {
	ID              string              `json:"id"`
	Version         string              `json:"version"`
	Requires        []string            `json:"requires"`
	Artifact        artifact            `json:"artifact"`
	Status          string              `json:"status"`
	Blockers        []string            `json:"blockers"`
	DependencyLocks []versionDependency `json:"dependency_locks"`
}

type versionManifest struct {
	SchemaVersion      string        `json:"schema_version"`
	ReleaseID          string        `json:"release_id"`
	ReleaseStage       string        `json:"release_stage"`
	Authentication     string        `json:"authentication"`
	Installable        bool          `json:"installable"`
	PublicDistribution bool          `json:"public_distribution"`
	SourceLockSHA256   string        `json:"source_lock_sha256"`
	Packages           []versionPack `json:"packages"`
}

var semverPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-([0-9A-Za-z-]+\.)*[0-9A-Za-z-]+)?(\+([0-9A-Za-z-]+\.)*[0-9A-Za-z-]+)?$`)

func ValidPackageVersion(version string) bool {
	if len(version) > 128 || !semverPattern.MatchString(version) {
		return false
	}
	base := strings.SplitN(version, "+", 2)[0]
	if pre := strings.SplitN(base, "-", 2); len(pre) == 2 {
		for _, id := range strings.Split(pre[1], ".") {
			numeric := true
			for _, r := range id {
				if r < '0' || r > '9' {
					numeric = false
					break
				}
			}
			if numeric && len(id) > 1 && id[0] == '0' {
				return false
			}
		}
	}
	return true
}

func VersionReleaseID(skillID, version string) string {
	d := sha256.Sum256([]byte(skillID + "\x00" + version))
	return hex.EncodeToString(d[:])
}

func ValidSkillID(value string) bool { return len(value) <= 128 && selectedSkillID.MatchString(value) }

// StrictJSON rejects duplicate keys recursively as well as unknown struct fields.
// encoding/json alone silently accepts duplicate keys, including signed identities.
func StrictJSON(data []byte, value any) error {
	if !utf8.Valid(data) {
		return errors.New("invalid UTF-8 JSON")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	var visit func(int) error
	visit = func(depth int) error {
		if depth > 48 {
			return errors.New("JSON nesting limit")
		}
		t, err := d.Token()
		if err != nil {
			return err
		}
		if delim, ok := t.(json.Delim); ok {
			switch delim {
			case '{':
				seen := map[string]bool{}
				for d.More() {
					key, err := d.Token()
					if err != nil {
						return err
					}
					name, ok := key.(string)
					if !ok || seen[name] {
						return errors.New("duplicate JSON key")
					}
					seen[name] = true
					if err := visit(depth + 1); err != nil {
						return err
					}
				}
			case '[':
				for d.More() {
					if err := visit(depth + 1); err != nil {
						return err
					}
				}
			default:
				return errors.New("invalid JSON delimiter")
			}
			_, err = d.Token()
			return err
		}
		return nil
	}
	if err := visit(0); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("trailing JSON")
	}
	d = json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(value); err != nil {
		return err
	}
	return nil
}

func parseVersionInput(ctx context.Context, data []byte, outer map[string]*zip.File, manifestBytes []byte) (Input, error) {
	for _, file := range outer {
		if !file.Mode().IsRegular() {
			return Input{}, errors.New("skill v4: non-regular archive entry")
		}
	}
	var c versionManifest
	if err := StrictJSON(manifestBytes, &c); err != nil {
		return Input{}, fmt.Errorf("skill v4 manifest: %w", err)
	}
	if c.SchemaVersion != VersionSchema || len(c.Packages) != 1 || c.ReleaseStage != "integration-candidate" || c.Authentication != "unsigned" || c.Installable || c.PublicDistribution || !validDigest(c.SourceLockSHA256) {
		return Input{}, errors.New("skill v4: invalid single-target manifest")
	}
	p := c.Packages[0]
	if !selectedSkillID.MatchString(p.ID) || !ValidPackageVersion(p.Version) || c.ReleaseID != VersionReleaseID(p.ID, p.Version) || p.Status != "assembled" || len(p.Blockers) != 0 || len(p.Requires) > 32 || len(p.DependencyLocks) != len(p.Requires) {
		return Input{}, errors.New("skill v4: invalid target identity or dependencies")
	}
	lockBytes, err := readEntryContext(ctx, outer, "candidate/source-lock.json")
	if err != nil || hash(lockBytes) != c.SourceLockSHA256 {
		return Input{}, errors.New("skill v4: source lock mismatch")
	}
	var lock struct {
		SchemaVersion    string `json:"schema_version"`
		ReleaseID        string `json:"release_id"`
		SourceRepository struct {
			Commit string `json:"commit"`
			Dirty  *bool  `json:"dirty"`
		} `json:"source_repository"`
		Files map[string]struct {
			SHA256 string `json:"sha256"`
			Size   int64  `json:"size"`
		} `json:"files"`
	}
	if err := StrictJSON(lockBytes, &lock); err != nil || lock.SchemaVersion != VersionSchema || lock.ReleaseID != c.ReleaseID || lock.SourceRepository.Dirty == nil || (len(lock.SourceRepository.Commit) != 40 && len(lock.SourceRepository.Commit) != 64) {
		return Input{}, errors.New("skill v4: invalid source lock")
	}
	if _, err := hex.DecodeString(lock.SourceRepository.Commit); err != nil {
		return Input{}, errors.New("skill v4: invalid source commit")
	}
	if len(lock.Files) == 0 || len(lock.Files) > maxEntries {
		return Input{}, errors.New("skill v4: invalid source file count")
	}
	for name, file := range lock.Files {
		if !safePath(name) || !validDigest(file.SHA256) || file.Size < 0 || file.Size > 4<<20 {
			return Input{}, errors.New("skill v4: invalid source file proof")
		}
	}
	required := map[string]bool{}
	for _, id := range p.Requires {
		if !selectedSkillID.MatchString(id) || required[id] || id == p.ID {
			return Input{}, errors.New("skill v4: invalid dependency declaration")
		}
		required[id] = true
	}
	deps := make([]domain.SkillVersionRef, 0, len(required))
	for _, dep := range p.DependencyLocks {
		if !required[dep.SkillID] || !validDigest(dep.SHA256) || (dep.PackageVersion == "") == (dep.LegacyReleaseID == "") || (dep.PackageVersion != "" && !ValidPackageVersion(dep.PackageVersion)) || (dep.LegacyReleaseID != "" && !validReleaseID(dep.LegacyReleaseID)) {
			return Input{}, errors.New("skill v4: invalid or duplicate dependency lock")
		}
		delete(required, dep.SkillID)
		deps = append(deps, domain.SkillVersionRef{SkillID: dep.SkillID, PackageVersion: dep.PackageVersion, LegacyReleaseID: dep.LegacyReleaseID, SHA256: dep.SHA256})
	}
	sort.Slice(deps, func(i, j int) bool { return deps[i].SkillID < deps[j].SkillID })
	manifestData, err := readEntryContext(ctx, outer, "candidate/"+p.Artifact.FileManifest)
	var fm fileManifest
	if err != nil || StrictJSON(manifestData, &fm) != nil {
		return Input{}, errors.New("skill v4: invalid file manifest")
	}
	packed, hasSkill, err := verifiedPackageContext(ctx, outer, candidatePack{skill: skill{ID: p.ID, Version: p.Version, Requires: p.Requires, Artifact: p.Artifact}, Status: p.Status, Blockers: p.Blockers})
	if err != nil {
		return Input{}, err
	}
	if !hasSkill {
		return Input{}, errors.New("skill v4: missing SKILL.md")
	}
	inner, err := archiveEntries(packed)
	if err != nil {
		return Input{}, err
	}
	for _, file := range inner {
		if !file.Mode().IsRegular() {
			return Input{}, errors.New("skill v4: non-regular package entry")
		}
	}
	guideBytes, err := readEntryContext(ctx, outer, "guides/guide-manifest.json")
	var guides guideManifest
	if err != nil || StrictJSON(guideBytes, &guides) != nil || guides.ReleaseID != c.ReleaseID || guides.CandidateManifestSHA256 != hash(manifestBytes) || len(guides.Files) != len(guideNames) {
		return Input{}, errors.New("skill v4: invalid guide manifest")
	}
	allowed := map[string]bool{"candidate/release-manifest.json": true, "candidate/source-lock.json": true, "candidate/" + p.Artifact.Path: true, "candidate/" + p.Artifact.FileManifest: true, "guides/guide-manifest.json": true}
	files := []File{{Name: p.ID + ".zip", Kind: "package", SkillID: p.ID, Requires: append([]string(nil), p.Requires...), SHA256: hash(packed), Size: int64(len(packed)), Data: packed},
		{Name: "release-manifest.json", Kind: "manifest", SHA256: hash(manifestBytes), Size: int64(len(manifestBytes)), Data: manifestBytes}}
	for _, name := range guideNames {
		want, ok := guides.Files[name]
		content, err := readEntryContext(ctx, outer, "guides/"+name)
		if !ok || err != nil || uint64(len(content)) != want.Size || hash(content) != want.SHA256 {
			return Input{}, errors.New("skill v4: guide digest mismatch")
		}
		allowed["guides/"+name] = true
		files = append(files, File{Name: name, Kind: "guide", SHA256: want.SHA256, Size: int64(len(content)), Data: content})
	}
	for name := range outer {
		if !allowed[name] {
			return Input{}, errors.New("skill v4: unexpected archive entry")
		}
	}
	return Input{SchemaVersion: VersionSchema, ReleaseID: c.ReleaseID, Stage: c.ReleaseStage, Authentication: c.Authentication, ManifestSHA256: hash(manifestBytes), ArchiveSHA256: hash(data), SourceCommit: lock.SourceRepository.Commit, SourceDirty: *lock.SourceRepository.Dirty, Files: files,
		Version: &VersionInput{SkillID: p.ID, PackageVersion: p.Version, SourceLockSHA256: c.SourceLockSHA256, Dependencies: deps}}, nil
}
