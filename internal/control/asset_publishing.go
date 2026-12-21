package control

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/verdantflarehub/verdantflare-service-control/internal/assetmedia"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"github.com/verdantflarehub/verdantflare-service-control/internal/store"
)

func (s *Service) requireAssetOperator(ctx context.Context, subject string) (domain.Organization, error) {
	org, roles, _, err := s.activeOrganization(ctx, subject)
	if err != nil {
		return domain.Organization{}, err
	}
	if org.OrganizationID != domain.AssetOfficialOrganization || org.Status == "冻结" || !hasAnyRole(roles, "asset_ops_admin") {
		return domain.Organization{}, domain.NewError(403, "asset_operations_forbidden", "需使用未冻结 VF 官方组织的资产运营角色")
	}
	return org, nil
}
func (s *Service) assetActor(ctx context.Context, a domain.AssetActor) (domain.AssetActor, error) {
	org, e := s.requireAssetOperator(ctx, a.Subject)
	if e != nil {
		return a, e
	}
	a.OrganizationID = org.OrganizationID
	return a, nil
}
func (s *Service) assetRepository() (store.AssetPublishingStore, error) {
	r, ok := s.repository.(store.AssetPublishingStore)
	if !ok {
		return nil, domain.NewError(503, "asset_storage_unavailable", "资产持久存储暂不可用")
	}
	return r, nil
}
func (s *Service) AssetPublishing(ctx context.Context, a domain.AssetActor, op string, c domain.AssetCommand) (any, error) {
	a, e := s.assetActor(ctx, a)
	if e != nil {
		return nil, e
	}
	repo, e := s.assetRepository()
	if e != nil {
		return nil, e
	}
	if e = validateAssetCommand(op, c); e != nil {
		return nil, e
	}
	if op == "upload.prepare" && c.SizeBytes > a.UploadLimitBytes() {
		return nil, domain.NewError(413, "asset_upload_size", "文件超过当前单文件上传上限")
	}
	switch op {
	case "list":
		if c.Limit == 0 {
			c.Limit = 20
		}
		return repo.AssetList(ctx, c)
	case "get":
		return repo.AssetGet(ctx, c.ResourceID)
	case "readiness":
		d, e := repo.AssetGet(ctx, c.ResourceID)
		if e != nil {
			return nil, e
		}
		return d.Readiness, nil
	case "upload.status":
		return repo.AssetUploadStatus(ctx, a, c.ResourceID, c.UploadID)
	default:
		raw, e := repo.AssetMutate(ctx, a, op, c)
		if e != nil {
			return nil, e
		}
		if op == "publish" {
			// The mutation receipt is immutable. This separate readback must
			// never turn a committed publication into an apparent rollback.
			var response map[string]any
			if err := json.Unmarshal(raw, &response); err != nil {
				return nil, err
			}
			projection, readErr := s.GetCreativeResource(ctx, a.Subject, c.ResourceID)
			if readErr == nil {
				projection.DrivePath = ""
				projection.OwnerSubject = ""
				response["customerProjection"] = projection
				response["projectionReadback"] = "verified"
			} else {
				response["projectionReadback"] = "failed"
				delete(response, "customerProjection")
				response["projectionError"] = map[string]any{"code": "asset_projection_unavailable", "message": "发布已提交，客户投影回读暂不可用，请用原作品 ID 回读", "retryable": true, "resourceId": c.ResourceID}
			}
			return response, nil
		}
		return json.RawMessage(raw), nil
	}
}
func (s *Service) ReceiveAssetUpload(ctx context.Context, a domain.AssetActor, id, mime string, size int64, body io.Reader) error {
	a, e := s.assetActor(ctx, a)
	if e != nil {
		return e
	}
	repo, e := s.assetRepository()
	if e != nil {
		return e
	}
	if size <= 0 || size > a.UploadLimitBytes() {
		return domain.NewError(413, "asset_upload_size", "文件须声明有效 Content-Length，且在当前单文件上传上限内")
	}
	u, e := repo.AssetUploadClaim(ctx, a, "", id)
	if e != nil {
		return e
	}
	// Release the database connection before receiving bytes or probing media.
	var data []byte
	if mime != u.MIME || size != u.SizeBytes {
		e = domain.NewError(400, "asset_upload_mismatch", "实际大小或 MIME 与准备声明不符")
	} else {
		data, e = assetmedia.Verify(ctx, body, u.MIME, u.SizeBytes, u.SHA256)
	}
	if e != nil {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), assetmedia.CleanupTimeout)
		defer cancel()
		_ = repo.AssetUploadFinish(cleanupCtx, a, id, nil, false)
		return e
	}
	// Recheck current identity after a potentially long upload, before persisting bytes.
	if _, e = s.assetActor(ctx, a); e != nil {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), assetmedia.CleanupTimeout)
		defer cancel()
		_ = repo.AssetUploadFinish(cleanupCtx, a, id, nil, false)
		return e
	}
	if a.TokenID != "" {
		tokens, err := s.repository.ListMCPTokens(ctx, a.Subject)
		if err != nil {
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), assetmedia.CleanupTimeout)
			defer cancel()
			_ = repo.AssetUploadFinish(cleanupCtx, a, id, nil, false)
			return err
		}
		valid := false
		for _, token := range tokens {
			if token.ID == a.TokenID && token.Status == "有效" && (token.ExpiresAt == nil || token.ExpiresAt.After(time.Now())) {
				valid = true
				break
			}
		}
		if !valid {
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), assetmedia.CleanupTimeout)
			defer cancel()
			_ = repo.AssetUploadFinish(cleanupCtx, a, id, nil, false)
			return domain.NewError(401, "mcp_token_invalid", "上传期间令牌已失效，请回读状态")
		}
	}
	return repo.AssetUploadFinish(ctx, a, id, data, true)
}
func (s *Service) AssetPublishingPreview(ctx context.Context, subject, id, role string) (domain.CreativeResourceImage, error) {
	if _, e := s.requireAssetOperator(ctx, subject); e != nil {
		return domain.CreativeResourceImage{}, e
	}
	repo, e := s.assetRepository()
	if e != nil {
		return domain.CreativeResourceImage{}, e
	}
	return repo.AssetPreview(ctx, id, role)
}
func assetBad(message string) error { return domain.NewError(400, "asset_arguments_invalid", message) }
func validateAssetCommand(op string, c domain.AssetCommand) error {
	switch op {
	case "list":
		if c.Offset < 0 || c.Limit < 0 || c.Limit > 100 || len(c.Q) > 200 {
			return assetBad("分页参数无效")
		}
		if c.MediaType != "" && c.MediaType != "image" && c.MediaType != "video" {
			return assetBad("mediaType 无效")
		}
		if c.Status != "" && c.Status != "draft" && c.Status != "active" && c.Status != "withdrawn" {
			return assetBad("status 无效")
		}
		return nil
	case "get", "readiness", "upload.status":
	case "draft.create", "update", "upload.prepare", "item.add", "publish", "withdraw":
		if strings.TrimSpace(c.RequestID) == "" || len(c.RequestID) > 128 {
			return assetBad("requestId 必填且最多 128 字符")
		}
	default:
		return assetBad("不支持此操作")
	}
	if op != "draft.create" && c.ResourceID == "" {
		return assetBad("resourceId 必填")
	}
	if op == "get" || op == "readiness" {
		return nil
	}
	if op == "upload.status" {
		if c.UploadID == "" {
			return assetBad("uploadId 必填")
		}
		return nil
	}
	if op != "draft.create" && c.ExpectedRevision < 1 {
		return assetBad("expectedRevision 必须为正整数")
	}
	if op == "draft.create" {
		if c.MediaType != "image" && c.MediaType != "video" {
			return assetBad("首版仅支持 image 或 video")
		}
		raw, _ := json.Marshal(c)
		var fields map[string]any
		_ = json.Unmarshal(raw, &fields)
		for k, v := range fields {
			if k == "requestId" || k == "mediaType" {
				continue
			}
			text, ok := v.(string)
			if !ok {
				return assetBad("候选创建字段无效")
			}
			if e := validateAssetField(k, text); e != nil {
				return e
			}
		}
	}
	if op == "update" {
		if len(c.Patch) == 0 {
			return assetBad("patch 不能为空")
		}
		for k, v := range c.Patch {
			if e := validateAssetField(k, v); e != nil {
				return e
			}
		}
	}
	if op == "withdraw" && (utf8.RuneCountInString(strings.TrimSpace(c.Reason)) < 2 || utf8.RuneCountInString(c.Reason) > 500) {
		return assetBad("撤回原因需为 2 至 500 字")
	}
	if op == "item.add" {
		for _, v := range []string{c.Title, c.Label, c.StepLabel, c.Engine, c.ModelName, c.AspectRatio, c.Resolution} {
			if utf8.RuneCountInString(v) > 16000 {
				return assetBad("媒体项字段超过 16000 字符")
			}
		}
	}
	if op == "item.add" && c.UploadID == "" {
		return assetBad("uploadId 必填")
	}
	if op == "upload.prepare" {
		if c.MediaRole != "cover" && c.MediaRole != "image_item" && c.MediaRole != "video" {
			return assetBad("mediaRole 无效")
		}
		if c.SizeBytes <= 0 || c.SizeBytes > domain.AssetMaxBytes {
			return domain.NewError(413, "asset_upload_size", "单文件上限为 32 MiB")
		}
		if !validSHA256(c.SHA256) {
			return assetBad("sha256 必须为小写 64 位十六进制")
		}
		if !assetmedia.Allowed(c.MIME, c.MediaRole) {
			return assetBad("媒体类型与用途不匹配")
		}
	}
	return nil
}
func validateAssetField(k, v string) error {
	if utf8.RuneCountInString(v) > 16000 {
		return assetBad("字段超过 16000 字符")
	}
	enums := map[string][]string{"category": {"image", "video", "outfit", "pose", "motion_transfer"}, "subjectCategory": {"beauty", "handsome", "animal", "white_model", "wuxia", "action", "scifi_fantasy", "dance", "drama"}, "postKind": {"single", "compare", "edit"}, "verificationStatus": {"verified", "unverified"}, "mediaOrigin": {"station_generated", "author_original", "none"}, "publicationKind": {"vf_original", "licensed_reference"}, "audience": {"vf_org", "hub_members"}}
	if values, ok := enums[k]; ok {
		if v == "" {
			if k == "category" || k == "subjectCategory" || k == "postKind" || k == "verificationStatus" || k == "mediaOrigin" {
				return assetBad(k + " 不能为空")
			}
			return nil
		}
		for _, x := range values {
			if v == x {
				return nil
			}
		}
		return assetBad(k + " 无效")
	}
	switch k {
	case "title", "prompt", "promptOrigin", "sourceAuthor", "engine", "modelName", "aspectRatio", "resolution", "analysisSummary", "rightsStatement":
		return nil
	case "sourceUrl", "rightsEvidenceUrl":
		if v == "" {
			return nil
		}
		u, e := url.Parse(v)
		if e == nil && u.Scheme == "https" && u.Host != "" && u.User == nil {
			return nil
		}
		return assetBad(k + " 必须为 HTTPS URL")
	default:
		return assetBad(fmt.Sprintf("不支持字段 %s", k))
	}
}
