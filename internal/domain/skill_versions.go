package domain

import "time"

// SkillVersionRef identifies immutable bytes. Legacy batch IDs are never SemVer.
type SkillVersionRef struct {
	SkillID         string `json:"skillId"`
	PackageVersion  string `json:"packageVersion,omitempty"`
	LegacyReleaseID string `json:"legacyReleaseId,omitempty"`
	SHA256          string `json:"sha256"`
}

type SkillVersion struct {
	Ref              SkillVersionRef     `json:"ref"`
	ReleaseID        string              `json:"releaseId"`
	ContentSHA256    string              `json:"contentSha256"`
	ManifestSHA256   string              `json:"manifestSha256"`
	ArchiveSHA256    string              `json:"archiveSha256"`
	SourceLockSHA256 string              `json:"sourceLockSha256"`
	Source           *SkillReleaseSource `json:"source"`
	Dependencies     []SkillVersionRef   `json:"dependencies"`
	Closure          []SkillVersionRef   `json:"closure"`
	ClosureSHA256    string              `json:"closureSha256"`
	Files            []SkillReleaseFile  `json:"files"`
	Status           string              `json:"status"`
	StatusRevision   int64               `json:"statusRevision"`
	CreatedBy        string              `json:"createdBy"`
	CreatedAt        time.Time           `json:"createdAt"`
	PublishedAt      *time.Time          `json:"publishedAt"`
	WithdrawnAt      *time.Time          `json:"withdrawnAt"`
}

type SkillVersionPointer struct {
	SkillID  string           `json:"skillId"`
	Revision int64            `json:"revision"`
	Current  *SkillVersionRef `json:"current"`
}

type SkillVersionReceipt struct {
	TaskID          string               `json:"taskId"`
	RequestID       string               `json:"requestId"`
	Operation       string               `json:"operation"`
	SkillID         string               `json:"skillId"`
	CandidateSHA256 string               `json:"candidateSha256"`
	Before          SkillVersionPointer  `json:"before"`
	After           SkillVersionPointer  `json:"after"`
	Sequence        int64                `json:"sequence"`
	ContentSHA256   string               `json:"contentSha256"`
	ClosureSHA256   string               `json:"closureSha256"`
	CreatedAt       time.Time            `json:"createdAt"`
	PointerChanges  []SkillPointerChange `json:"pointerChanges,omitempty"`
}

type SkillPointerChange struct {
	Before SkillVersionPointer `json:"before"`
	After  SkillVersionPointer `json:"after"`
}
type SkillPointerExpectation struct {
	SkillID  string `json:"skillId"`
	Revision int64  `json:"revision"`
}

type LegacySkillReleaseOperation struct {
	ArchiveSHA256            string                    `json:"archiveSha256"`
	CurrentReleaseID         *string                   `json:"currentReleaseId"`
	RemovedSkillIDs          []string                  `json:"removedSkillIds,omitempty"`
	Reason                   string                    `json:"reason,omitempty"`
	StopAffected             *bool                     `json:"stopAffected,omitempty"`
	ExpectedAffectedPointers []SkillPointerExpectation `json:"expectedAffectedPointers,omitempty"`
}

// All mutations go through the update specialist. Presence distinguishes an
// explicit stop from an omitted disposition; false is not an implicit stop.
type SkillVersionOperation struct {
	PackageVersion          string `json:"packageVersion,omitempty"`
	LegacyReleaseID         string `json:"legacyReleaseId,omitempty"`
	ExpectedRevision        *int64 `json:"expectedRevision"`
	ContentSHA256           string `json:"contentSha256"`
	ReleaseID               string `json:"releaseId,omitempty"`
	ArchiveSHA256           string `json:"archiveSha256,omitempty"`
	Reason                  string `json:"reason,omitempty"`
	FallbackVersion         string `json:"fallbackVersion,omitempty"`
	FallbackLegacyReleaseID string `json:"fallbackLegacyReleaseId,omitempty"`
	StopPublishing          *bool  `json:"stopPublishing,omitempty"`
}

type SkillInstallPackage struct {
	Ref      SkillVersionRef    `json:"ref"`
	Files    []SkillReleaseFile `json:"files"`
	FileURLs map[string]string  `json:"fileUrls"`
}

type SkillInstallPlan struct {
	Available       bool                  `json:"available"`
	Reason          string                `json:"reason,omitempty"`
	VersioningState string                `json:"versioningState"`
	Root            *SkillVersionRef      `json:"root,omitempty"`
	Revision        int64                 `json:"revision"`
	ClosureSHA256   string                `json:"closureSha256,omitempty"`
	Packages        []SkillInstallPackage `json:"packages"`
}

type SkillVersionList struct {
	VersioningState string              `json:"versioningState"`
	Pointer         SkillVersionPointer `json:"pointer"`
	Items           []SkillVersion      `json:"items"`
}
