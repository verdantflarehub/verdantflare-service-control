package domain

import (
	"encoding/json"
	"time"
)

type CatalogUpdateStage string

const (
	CatalogUpdateBaseline  CatalogUpdateStage = "baseline"
	CatalogUpdateCandidate CatalogUpdateStage = "candidate"
	CatalogUpdateReady     CatalogUpdateStage = "ready"
	CatalogUpdateApplied   CatalogUpdateStage = "applied"
	CatalogUpdateVerified  CatalogUpdateStage = "verified"
	CatalogUpdateAborted   CatalogUpdateStage = "aborted"
)

// CatalogUpdate records a server-owned workflow and its evidence.
type CatalogUpdate struct {
	ID               string              `json:"taskId"`
	RequestID        string              `json:"requestId"`
	Kind             string              `json:"kind"`
	ObjectID         string              `json:"objectId"`
	Environment      string              `json:"environment"`
	Stage            CatalogUpdateStage  `json:"stage"`
	BaselineRevision int                 `json:"baselineRevision"`
	BaselineSummary  string              `json:"baselineSummary"`
	CandidateSummary string              `json:"candidateSummary"`
	CandidateSHA256  string              `json:"candidateSha256,omitempty"`
	AppliedRevision  int                 `json:"appliedRevision,omitempty"`
	Operation        string              `json:"operation,omitempty"`
	Candidate        json.RawMessage     `json:"candidate,omitempty"`
	Baseline         json.RawMessage     `json:"baseline,omitempty"`
	Receipt          json.RawMessage     `json:"receipt,omitempty"`
	Result           json.RawMessage     `json:"result,omitempty"`
	Steps            []CatalogUpdateStep `json:"steps"`
	CreatedAt        time.Time           `json:"createdAt"`
	UpdatedAt        time.Time           `json:"updatedAt"`
	AbortedAt        *time.Time          `json:"abortedAt,omitempty"`
	AbortReason      string              `json:"abortReason,omitempty"`
	AbortedBy        string              `json:"abortedBy,omitempty"`
}

type CatalogUpdateStep struct {
	Stage CatalogUpdateStage `json:"stage"`
	At    time.Time          `json:"at"`
}

type CatalogUpdateActor struct {
	Subject, OrganizationID, TokenID, Purpose, Role, Environment string
}

type CatalogUpdateBaselineRecord struct {
	Kind        string `json:"kind"`
	ObjectID    string `json:"objectId"`
	Environment string `json:"environment"`
	Revision    int    `json:"revision"`
	Summary     string `json:"summary"`
}
