package domain

import (
	"strings"
	"time"
)

const AssetOfficialOrganization = "org_verdantflare"
const AssetMaxBytes int64 = 32 << 20

// AssetCommand contains metadata only. Media bytes never enter MCP JSON.
type AssetCommand struct {
	RequestID          string            `json:"requestId,omitempty"`
	ResourceID         string            `json:"resourceId,omitempty"`
	ExpectedRevision   int               `json:"expectedRevision,omitempty"`
	MediaType          string            `json:"mediaType,omitempty"`
	Patch              map[string]string `json:"patch,omitempty"`
	MediaRole          string            `json:"mediaRole,omitempty"`
	MIME               string            `json:"mime,omitempty"`
	SizeBytes          int64             `json:"sizeBytes,omitempty"`
	SHA256             string            `json:"sha256,omitempty"`
	UploadID           string            `json:"uploadId,omitempty"`
	Reason             string            `json:"reason,omitempty"`
	Q                  string            `json:"q,omitempty"`
	Status             string            `json:"status,omitempty"`
	Offset             int               `json:"offset,omitempty"`
	Limit              int               `json:"limit,omitempty"`
	Title              string            `json:"title,omitempty"`
	Category           string            `json:"category,omitempty"`
	SubjectCategory    string            `json:"subjectCategory,omitempty"`
	Prompt             string            `json:"prompt,omitempty"`
	PromptOrigin       string            `json:"promptOrigin,omitempty"`
	PublicationKind    string            `json:"publicationKind,omitempty"`
	RightsStatement    string            `json:"rightsStatement,omitempty"`
	RightsEvidenceURL  string            `json:"rightsEvidenceUrl,omitempty"`
	Audience           string            `json:"audience,omitempty"`
	Label              string            `json:"label,omitempty"`
	StepLabel          string            `json:"stepLabel,omitempty"`
	Engine             string            `json:"engine,omitempty"`
	ModelName          string            `json:"modelName,omitempty"`
	AspectRatio        string            `json:"aspectRatio,omitempty"`
	Resolution         string            `json:"resolution,omitempty"`
	PostKind           string            `json:"postKind,omitempty"`
	SourceURL          string            `json:"sourceUrl,omitempty"`
	SourceAuthor       string            `json:"sourceAuthor,omitempty"`
	VerificationStatus string            `json:"verificationStatus,omitempty"`
	MediaOrigin        string            `json:"mediaOrigin,omitempty"`
	AnalysisSummary    string            `json:"analysisSummary,omitempty"`
}
type AssetActor struct {
	Subject, OrganizationID, TokenID, Tool string
	AssetUploadLimitMiB                    int
}

func (a AssetActor) UploadLimitBytes() int64 {
	if a.AssetUploadLimitMiB > 0 && int64(a.AssetUploadLimitMiB) < AssetMaxBytes>>20 {
		return int64(a.AssetUploadLimitMiB) << 20
	}
	return AssetMaxBytes
}

type AssetUpload struct {
	UploadID       string    `json:"uploadId"`
	ResourceID     string    `json:"resourceId"`
	Subject        string    `json:"-"`
	OrganizationID string    `json:"-"`
	MediaRole      string    `json:"mediaRole"`
	MIME           string    `json:"mime"`
	SizeBytes      int64     `json:"sizeBytes"`
	SHA256         string    `json:"sha256"`
	Status         string    `json:"status"`
	ExpiresAt      time.Time `json:"expiresAt"`
	UploadURL      string    `json:"uploadUrl,omitempty"`
	Method         string    `json:"method,omitempty"`
	Authorization  string    `json:"authorization,omitempty"`
}
type AssetIssue struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}
type AssetReadiness struct {
	Ready    bool         `json:"ready"`
	Revision int          `json:"revision"`
	Issues   []AssetIssue `json:"issues"`
}
type AssetPublication struct {
	PublicationID string           `json:"publicationId"`
	Revision      int              `json:"revision"`
	Snapshot      CreativeResource `json:"snapshot"`
	CreatedAt     time.Time        `json:"createdAt"`
}
type AssetAudit struct {
	Operation string    `json:"operation"`
	Subject   string    `json:"subject"`
	TokenID   string    `json:"tokenId,omitempty"`
	RequestID string    `json:"requestId"`
	Revision  int       `json:"revision"`
	Reason    string    `json:"reason,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}
type AssetMedia struct {
	ItemID       string `json:"itemId"`
	MediaRole    string `json:"mediaRole"`
	MIME         string `json:"mime"`
	SizeBytes    int64  `json:"sizeBytes"`
	SHA256       string `json:"sha256"`
	Verification string `json:"verification"`
}
type AssetDetail struct {
	CreativeResource
	Publications []AssetPublication `json:"publications"`
	Audit        []AssetAudit       `json:"audit"`
	Readiness    AssetReadiness     `json:"readiness"`
}
type AssetList struct {
	Items  []CreativeResource `json:"items"`
	Total  int                `json:"total"`
	Counts map[string]int     `json:"counts"`
}

func AssetReady(r CreativeResource) AssetReadiness {
	v := AssetReadiness{Revision: r.Revision, Issues: []AssetIssue{}}
	add := func(f, m string) { v.Issues = append(v.Issues, AssetIssue{f, m}) }
	if r.MediaType != "image" && r.MediaType != "video" {
		add("mediaType", "首版仅支持图片和视频")
	}
	if strings.TrimSpace(r.Title) == "" {
		add("title", "请填写标题")
	}
	if r.Category == "" || r.SubjectCategory == "" {
		add("category", "请填写业务分类")
	}
	if r.ImageSHA256 == "" || r.CoverSizeBytes <= 0 {
		add("cover", "请上传封面")
	}
	if r.MediaType == "video" && (r.VideoSHA256 == "" || r.VideoSizeBytes <= 0) {
		add("video", "请上传真实视频")
	}
	if r.PublicationKind != "vf_original" && r.PublicationKind != "licensed_reference" {
		add("publicationKind", "请逐件确认作品来源类型")
	}
	if strings.TrimSpace(r.RightsStatement) == "" {
		add("rightsStatement", "请填写版权或使用授权说明")
	}
	if r.Audience != "vf_org" && r.Audience != "hub_members" {
		add("audience", "请选择发布范围")
	}
	if strings.TrimSpace(r.Prompt) == "" && r.PromptOrigin != "not_provided" {
		add("promptOrigin", "无提示词时请声明不提供提示词")
	}
	v.Ready = len(v.Issues) == 0
	return v
}
