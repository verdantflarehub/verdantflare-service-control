package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

// AssetPublishingStore is optional: an unconfigured backend fails closed.
type AssetPublishingStore interface {
	AssetList(context.Context, domain.AssetCommand) (domain.AssetList, error)
	AssetGet(context.Context, string) (domain.AssetDetail, error)
	AssetMutate(context.Context, domain.AssetActor, string, domain.AssetCommand) (json.RawMessage, error)
	AssetUploadClaim(context.Context, domain.AssetActor, string, string) (domain.AssetUpload, error)
	AssetUploadFinish(context.Context, domain.AssetActor, string, []byte, bool) error
	AssetUploadStatus(context.Context, domain.AssetActor, string, string) (domain.AssetUpload, error)
	AssetPreview(context.Context, string, string) (domain.CreativeResourceImage, error)
}

func assetNotFound() error {
	return domain.NewError(404, "asset_not_found", "作品或上传句柄不存在")
}
func assetConflict(message string) error { return domain.NewError(409, "asset_conflict", message) }
func assetID(prefix string) string {
	// PostgreSQL transactions own uniqueness; hashes are random via time + crypto seed.
	return prefix + "_" + newAssetRandomID()
}

type assetQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readAsset(ctx context.Context, q assetQuery, id string, lock bool) (domain.CreativeResource, error) {
	suffix := ""
	if lock {
		suffix = " FOR UPDATE"
	}
	r, e := scanCreativeResource(q.QueryRowContext(ctx, `SELECT `+creativeResourceCols+` FROM control_creative_resource WHERE resource_id=$1 AND organization_id=$2 AND media_type IN ('image','video')`+suffix, id, domain.AssetOfficialOrganization))
	if errors.Is(e, sql.ErrNoRows) {
		return r, assetNotFound()
	}
	if e != nil {
		return r, e
	}
	e = q.QueryRowContext(ctx, `SELECT COALESCE(octet_length(COALESCE((SELECT image_data FROM control_creative_resource_item WHERE item_id=cover_item_id AND resource_id=r.resource_id),image_data)),0),COALESCE(octet_length(COALESCE((SELECT image_data FROM control_creative_resource_item WHERE item_id=video_item_id AND resource_id=r.resource_id),video_data)),0) FROM control_creative_resource r WHERE resource_id=$1`, id).Scan(&r.CoverSizeBytes, &r.VideoSizeBytes)
	return r, e
}
func (p *Postgres) AssetList(ctx context.Context, c domain.AssetCommand) (domain.AssetList, error) {
	result := domain.AssetList{Items: []domain.CreativeResource{}, Counts: map[string]int{"draft": 0, "active": 0, "withdrawn": 0}}
	filter := `organization_id=$1 AND media_type IN ('image','video') AND ($2='' OR title ILIKE '%'||$2||'%' OR resource_id=$2) AND ($3='' OR media_type=$3) AND ($4='' OR status=$4)`
	rows, e := p.db.QueryContext(ctx, `SELECT status,count(*) FROM control_creative_resource WHERE `+filter+` GROUP BY status`, domain.AssetOfficialOrganization, c.Q, c.MediaType, c.Status)
	if e != nil {
		return result, e
	}
	for rows.Next() {
		var status string
		var n int
		if e = rows.Scan(&status, &n); e != nil {
			rows.Close()
			return result, e
		}
		result.Counts[status] = n
		result.Total += n
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return result, e
	}
	rows, e = p.db.QueryContext(ctx, `SELECT `+creativeResourceCols+` FROM control_creative_resource WHERE `+filter+` ORDER BY created_at DESC,resource_id DESC OFFSET $5 LIMIT $6`, domain.AssetOfficialOrganization, c.Q, c.MediaType, c.Status, c.Offset, c.Limit)
	if e != nil {
		return result, e
	}
	defer rows.Close()
	for rows.Next() {
		r, e := scanCreativeResource(rows)
		if e != nil {
			return result, e
		}
		r.DrivePath = ""
		r.OwnerSubject = ""
		r.ImageURL = ""
		r.VideoURL = ""
		result.Items = append(result.Items, r)
	}
	return result, rows.Err()
}
func (p *Postgres) AssetGet(ctx context.Context, id string) (domain.AssetDetail, error) {
	r, e := readAsset(ctx, p.db, id, false)
	if e != nil {
		return domain.AssetDetail{}, e
	}
	r.DrivePath = ""
	r.OwnerSubject = ""
	r.ImageURL = ""
	r.VideoURL = ""
	items, e := p.loadItems(ctx, r)
	if e != nil {
		return domain.AssetDetail{}, e
	}
	for i := range items {
		items[i].ImageURL = ""
	}
	r.Items = items
	r.ItemCount = len(items)
	r.Media, e = assetMediaInventory(ctx, p.db, r)
	if e != nil {
		return domain.AssetDetail{}, e
	}
	out := domain.AssetDetail{CreativeResource: r, Readiness: domain.AssetReady(r), Publications: []domain.AssetPublication{}, Audit: []domain.AssetAudit{}}
	rows, e := p.db.QueryContext(ctx, `SELECT publication_id,revision,snapshot,created_at FROM control_creative_publication WHERE resource_id=$1 ORDER BY revision DESC`, id)
	if e != nil {
		return out, e
	}
	for rows.Next() {
		var v domain.AssetPublication
		var raw []byte
		if e = rows.Scan(&v.PublicationID, &v.Revision, &raw, &v.CreatedAt); e != nil {
			rows.Close()
			return out, e
		}
		if e = json.Unmarshal(raw, &v.Snapshot); e != nil {
			rows.Close()
			return out, e
		}
		out.Publications = append(out.Publications, v)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return out, e
	}
	rows, e = p.db.QueryContext(ctx, `SELECT operation,subject,token_id,request_id,revision,reason,created_at FROM control_creative_asset_audit WHERE resource_id=$1 ORDER BY id DESC LIMIT 50`, id)
	if e != nil {
		return out, e
	}
	defer rows.Close()
	for rows.Next() {
		var a domain.AssetAudit
		if e = rows.Scan(&a.Operation, &a.Subject, &a.TokenID, &a.RequestID, &a.Revision, &a.Reason, &a.CreatedAt); e != nil {
			return out, e
		}
		out.Audit = append(out.Audit, a)
	}
	return out, rows.Err()
}
func assetRequestHash(c domain.AssetCommand) string {
	b, _ := json.Marshal(c)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
func (p *Postgres) AssetMutate(ctx context.Context, a domain.AssetActor, op string, c domain.AssetCommand) (json.RawMessage, error) {
	tx, e := p.db.BeginTx(ctx, nil)
	if e != nil {
		return nil, e
	}
	defer tx.Rollback()
	// Lock identity + operation + request across replicas before looking at revision.
	_, e = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, a.Subject+"|"+a.OrganizationID+"|"+op+"|"+c.RequestID)
	if e != nil {
		return nil, e
	}
	digest := assetRequestHash(c)
	var oldHash string
	var old []byte
	e = tx.QueryRowContext(ctx, `SELECT payload_hash,response FROM control_creative_asset_request WHERE subject=$1 AND organization_id=$2 AND operation=$3 AND request_id=$4`, a.Subject, a.OrganizationID, op, c.RequestID).Scan(&oldHash, &old)
	if e == nil {
		if oldHash != digest {
			return nil, assetConflict("同一 requestId 对应不同参数")
		}
		return json.RawMessage(old), nil
	}
	if !errors.Is(e, sql.ErrNoRows) {
		return nil, e
	}
	var r domain.CreativeResource
	if op == "draft.create" {
		r = domain.CreativeResource{ResourceID: assetID("res"), OrganizationID: a.OrganizationID, OwnerSubject: a.Subject, MediaType: c.MediaType, Title: c.Title, Category: c.Category, SubjectCategory: c.SubjectCategory, Prompt: c.Prompt, PromptOrigin: c.PromptOrigin, PublicationKind: c.PublicationKind, RightsStatement: c.RightsStatement, RightsEvidenceURL: c.RightsEvidenceURL, Audience: c.Audience, Revision: 1, Status: "draft", PostKind: c.PostKind, SourceURL: c.SourceURL, SourceAuthor: c.SourceAuthor, Engine: c.Engine, ModelName: c.ModelName, AspectRatio: c.AspectRatio, Resolution: c.Resolution, VerificationStatus: c.VerificationStatus, MediaOrigin: c.MediaOrigin, AnalysisSummary: c.AnalysisSummary}
		if r.Category == "" {
			r.Category = r.MediaType
		}
		if r.SubjectCategory == "" {
			r.SubjectCategory = "beauty"
		}
		if r.PostKind == "" {
			r.PostKind = "single"
		}
		if r.VerificationStatus == "" {
			r.VerificationStatus = "unverified"
		}
		if r.MediaOrigin == "" {
			r.MediaOrigin = "none"
		}
		if r.Audience == "" {
			r.Audience = "vf_org"
		}
		_, e = tx.ExecContext(ctx, `INSERT INTO control_creative_resource(resource_id,organization_id,owner_subject,title,category,subject_category,media_type,post_kind,prompt,prompt_origin,publication_kind,rights_statement,rights_evidence_url,audience,image_mime,image_sha256,image_data,status,source_url,source_author,engine,model_name,aspect_ratio,resolution,verification_status,media_origin,analysis_summary) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,'','',NULL,'draft',$15,$16,$17,$18,$19,$20,$21,$22,$23)`, r.ResourceID, r.OrganizationID, r.OwnerSubject, r.Title, r.Category, r.SubjectCategory, r.MediaType, r.PostKind, r.Prompt, r.PromptOrigin, r.PublicationKind, r.RightsStatement, r.RightsEvidenceURL, r.Audience, r.SourceURL, r.SourceAuthor, r.Engine, r.ModelName, r.AspectRatio, r.Resolution, r.VerificationStatus, r.MediaOrigin, r.AnalysisSummary)
		if e != nil {
			return nil, e
		}
	} else {
		r, e = readAsset(ctx, tx, c.ResourceID, true)
		if e != nil {
			return nil, e
		}
		if r.Revision != c.ExpectedRevision {
			return nil, domain.NewError(409, "asset_revision_changed", "作品已修改，请回读详情后合并改动")
		}
	}
	legacyTaxonomyOnly := op == "update" && r.PublicationKind == "legacy_unclassified" && len(c.Patch) == 1 && c.Patch["subjectCategory"] != ""
	var result any
	switch op {
	case "draft.create":
	case "update":
		if r.PublicationKind == "legacy_unclassified" && !legacyTaxonomyOnly {
			for k := range c.Patch {
				if k != "publicationKind" && k != "rightsStatement" && k != "rightsEvidenceUrl" && k != "audience" {
					return nil, assetConflict("存量作品首次操作仅允许逐件确认来源、授权和范围")
				}
			}
			if c.Patch["publicationKind"] == "" || c.Patch["rightsStatement"] == "" {
				return nil, assetConflict("请填写真实来源类型与授权说明")
			}
		}
		applyAssetPatch(&r, c.Patch)
	case "upload.prepare":
		if c.MediaRole == "video" && r.MediaType != "video" {
			return nil, domain.NewError(400, "asset_media_role_invalid", "图片作品不能附加视频")
		}
		if r.PublicationKind == "legacy_unclassified" {
			return nil, assetConflict("请先确认作品来源与授权")
		}
		// Serialize quota reservation globally, across all Control replicas.
		if _, e = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(720261202)`); e != nil {
			return nil, e
		}
		if e = cleanAssetUploads(ctx, tx); e != nil {
			return nil, e
		}
		var count int
		var size int64
		e = tx.QueryRowContext(ctx, `SELECT count(*),COALESCE(sum(size_bytes),0) FROM control_creative_asset_upload WHERE organization_id=$1 AND status IN ('prepared','uploading','verified')`, a.OrganizationID).Scan(&count, &size)
		if e != nil {
			return nil, e
		}
		if count >= 4 || size+c.SizeBytes > 128<<20 {
			return nil, domain.NewError(429, "asset_upload_quota", "未消费上传句柄或暂存容量达到上限")
		}
		u := domain.AssetUpload{UploadID: assetID("upl"), ResourceID: r.ResourceID, Subject: a.Subject, OrganizationID: a.OrganizationID, MediaRole: c.MediaRole, MIME: c.MIME, SizeBytes: c.SizeBytes, SHA256: c.SHA256, Status: "prepared", ExpiresAt: time.Now().UTC().Add(30 * time.Minute), Method: "PUT", Authorization: "existing_identity"}
		u.UploadURL = "/api/control/asset-publishing/uploads/" + u.UploadID
		if a.TokenID != "" {
			u.UploadURL = "/asset-publishing/uploads/" + u.UploadID
		}
		_, e = tx.ExecContext(ctx, `INSERT INTO control_creative_asset_upload(upload_id,resource_id,subject,organization_id,media_role,mime,size_bytes,sha256,status,expires_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,'prepared',$9)`, u.UploadID, r.ResourceID, a.Subject, a.OrganizationID, u.MediaRole, u.MIME, u.SizeBytes, u.SHA256, u.ExpiresAt)
		if e != nil {
			return nil, e
		}
		result = u
	case "item.add":
		var u domain.AssetUpload
		var data []byte
		e = tx.QueryRowContext(ctx, `SELECT media_role,mime,size_bytes,sha256,data FROM control_creative_asset_upload WHERE upload_id=$1 AND resource_id=$2 AND subject=$3 AND organization_id=$4 AND status='verified' AND expires_at>NOW() FOR UPDATE`, c.UploadID, r.ResourceID, a.Subject, a.OrganizationID).Scan(&u.MediaRole, &u.MIME, &u.SizeBytes, &u.SHA256, &data)
		if errors.Is(e, sql.ErrNoRows) {
			return nil, assetConflict("上传尚未核验、已消费或过期")
		}
		if e != nil {
			return nil, e
		}
		// Preserve an existing legacy base when the first operator media is added.
		if r.CoverItemID == "" && r.ImageSHA256 != "" {
			// Match the actual current cover, not the historical base item's name.
			var matched string
			e = tx.QueryRowContext(ctx, `SELECT item_id FROM control_creative_resource_item WHERE resource_id=$1 AND image_sha256=$2 AND media_role<>'video' AND removed_at IS NULL ORDER BY sort_order,created_at LIMIT 1`, r.ResourceID, r.ImageSHA256).Scan(&matched)
			if errors.Is(e, sql.ErrNoRows) {
				matched = assetID("cover")
				_, e = tx.ExecContext(ctx, `INSERT INTO control_creative_resource_item(item_id,resource_id,sort_order,label,image_mime,image_data,image_sha256,media_role) SELECT $2,resource_id,0,'原封面',image_mime,image_data,image_sha256,'cover' FROM control_creative_resource WHERE resource_id=$1 AND image_data IS NOT NULL AND octet_length(image_data)>0`, r.ResourceID, matched)
			}
			if e != nil {
				return nil, e
			}
			r.CoverItemID = matched
		}
		if u.MediaRole == "video" && r.VideoItemID == "" && r.VideoSHA256 != "" {
			_, e = tx.ExecContext(ctx, `INSERT INTO control_creative_resource_item(item_id,resource_id,label,image_mime,image_data,image_sha256,media_role) SELECT resource_id||'_video_base',resource_id,'原视频',video_mime,video_data,video_sha256,'video' FROM control_creative_resource WHERE resource_id=$1 AND video_data IS NOT NULL AND octet_length(video_data)>0 ON CONFLICT DO NOTHING`, r.ResourceID)
			if e != nil {
				return nil, e
			}
		}
		if c.Label == "" {
			c.Label = c.Title
		}
		itemID := assetID("itm")
		// Immutable item retains every uploaded cover/video; parent is only a pointer.
		_, e = tx.ExecContext(ctx, `INSERT INTO control_creative_resource_item(item_id,resource_id,sort_order,step_label,label,engine,model_name,aspect_ratio,resolution,image_mime,image_data,image_sha256,media_role,upload_id) VALUES($1,$2,(SELECT count(*) FROM control_creative_resource_item WHERE resource_id=$2),$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`, itemID, r.ResourceID, c.StepLabel, c.Label, c.Engine, c.ModelName, c.AspectRatio, c.Resolution, u.MIME, data, u.SHA256, u.MediaRole, c.UploadID)
		if e != nil {
			return nil, e
		}
		if u.MediaRole == "video" {
			r.VideoItemID = itemID
			r.VideoMime = u.MIME
			r.VideoSHA256 = u.SHA256
			r.VideoSizeBytes = u.SizeBytes
		} else if u.MediaRole == "cover" || r.ImageSHA256 == "" {
			r.CoverItemID = itemID
			r.ImageMime = u.MIME
			r.ImageSHA256 = u.SHA256
			r.CoverSizeBytes = u.SizeBytes
		}
		_, e = tx.ExecContext(ctx, `UPDATE control_creative_asset_upload SET status='consumed',data=NULL WHERE upload_id=$1`, c.UploadID)
		if e != nil {
			return nil, e
		}
	case "publish":
		if !domain.AssetReady(r).Ready {
			return nil, domain.NewError(400, "asset_not_ready", "发布条件未满足，请调用 readiness")
		}
		r.Status = "active"
	case "withdraw":
		r.Status = "withdrawn"
	default:
		return nil, domain.NewError(400, "asset_operation_invalid", "不支持此操作")
	}
	if op != "draft.create" && op != "upload.prepare" {
		r.Revision++
	}
	if r.Status == "active" && op != "upload.prepare" && !legacyTaxonomyOnly {
		if !domain.AssetReady(r).Ready {
			return nil, domain.NewError(400, "asset_not_ready", "已发布作品修改后必须仍满足发布条件")
		}
		r.CurrentPublicationID = assetID("pub")
		r.Items, e = loadCreativeItems(ctx, tx, r)
		if e != nil {
			return nil, e
		}
		r.ItemCount = len(r.Items)
		r.Media, e = assetMediaInventory(ctx, tx, r)
		if e != nil {
			return nil, e
		}
		snapshot := r
		snapshot.DrivePath = ""
		snapshot.OwnerSubject = ""
		snapshot.CanEdit = false
		b, _ := json.Marshal(snapshot)
		_, e = tx.ExecContext(ctx, `INSERT INTO control_creative_publication(publication_id,resource_id,revision,snapshot) VALUES($1,$2,$3,$4)`, r.CurrentPublicationID, r.ResourceID, r.Revision, b)
		if e != nil {
			return nil, e
		}
	}
	if op != "upload.prepare" {
		_, e = tx.ExecContext(ctx, `UPDATE control_creative_resource SET title=$2,category=$3,subject_category=$4,post_kind=$5,prompt=$6,prompt_origin=$7,source_url=$8,source_author=$9,engine=$10,model_name=$11,aspect_ratio=$12,resolution=$13,verification_status=$14,media_origin=$15,analysis_summary=$16,publication_kind=$17,rights_statement=$18,rights_evidence_url=$19,audience=$20,image_mime=$21,image_sha256=$22,video_mime=$23,video_sha256=$24,revision=$25,status=$26,current_publication_id=$27,cover_item_id=$28,video_item_id=$29,updated_at=NOW() WHERE resource_id=$1`, r.ResourceID, r.Title, r.Category, r.SubjectCategory, r.PostKind, r.Prompt, r.PromptOrigin, r.SourceURL, r.SourceAuthor, r.Engine, r.ModelName, r.AspectRatio, r.Resolution, r.VerificationStatus, r.MediaOrigin, r.AnalysisSummary, r.PublicationKind, r.RightsStatement, r.RightsEvidenceURL, r.Audience, r.ImageMime, r.ImageSHA256, r.VideoMime, r.VideoSHA256, r.Revision, r.Status, r.CurrentPublicationID, r.CoverItemID, r.VideoItemID)
		if e != nil {
			return nil, e
		}
	}
	if op != "upload.prepare" {
		r, e = readAsset(ctx, tx, r.ResourceID, false)
		if e != nil {
			return nil, e
		}
	}
	_, e = tx.ExecContext(ctx, `INSERT INTO control_creative_asset_audit(resource_id,operation,subject,token_id,request_id,revision,reason) VALUES($1,$2,$3,$4,$5,$6,$7)`, r.ResourceID, op, a.Subject, a.TokenID, c.RequestID, r.Revision, c.Reason)
	if e != nil {
		return nil, e
	}
	if result == nil {
		r.DrivePath = ""
		r.OwnerSubject = ""
		if r.Status != "active" {
			r.ImageURL = ""
			r.VideoURL = ""
		}
		result = map[string]any{"resource": r, "readiness": domain.AssetReady(r)}
		if op == "publish" {
			result = map[string]any{"resource": r, "customerProjection": r, "projectionReadback": "committed"}
		}
	}
	response, e := json.Marshal(result)
	if e != nil {
		return nil, e
	}
	_, e = tx.ExecContext(ctx, `INSERT INTO control_creative_asset_request(subject,organization_id,operation,request_id,payload_hash,response) VALUES($1,$2,$3,$4,$5,$6)`, a.Subject, a.OrganizationID, op, c.RequestID, digest, response)
	if e != nil {
		return nil, e
	}
	if e = tx.Commit(); e != nil {
		return nil, e
	}
	return response, nil
}
func applyAssetPatch(r *domain.CreativeResource, p map[string]string) {
	fields := map[string]*string{"title": &r.Title, "category": &r.Category, "subjectCategory": &r.SubjectCategory, "postKind": &r.PostKind, "prompt": &r.Prompt, "promptOrigin": &r.PromptOrigin, "sourceUrl": &r.SourceURL, "sourceAuthor": &r.SourceAuthor, "engine": &r.Engine, "modelName": &r.ModelName, "aspectRatio": &r.AspectRatio, "resolution": &r.Resolution, "verificationStatus": &r.VerificationStatus, "mediaOrigin": &r.MediaOrigin, "analysisSummary": &r.AnalysisSummary, "publicationKind": &r.PublicationKind, "rightsStatement": &r.RightsStatement, "rightsEvidenceUrl": &r.RightsEvidenceURL, "audience": &r.Audience}
	for k, v := range p {
		if target, ok := fields[k]; ok {
			*target = strings.TrimSpace(v)
		}
	}
}
func cleanAssetUploads(ctx context.Context, tx *sql.Tx) error {
	_, e := tx.ExecContext(ctx, `UPDATE control_creative_asset_upload SET status=CASE WHEN expires_at<=NOW() THEN 'expired' ELSE 'failed' END,data=NULL WHERE status IN ('prepared','verified','uploading') AND (expires_at<=NOW() OR (status='uploading' AND lease_until<=NOW()))`)
	return e
}
func (p *Postgres) AssetUploadStatus(ctx context.Context, a domain.AssetActor, resource, id string) (domain.AssetUpload, error) {
	var u domain.AssetUpload
	e := p.db.QueryRowContext(ctx, `SELECT upload_id,resource_id,subject,organization_id,media_role,mime,size_bytes,sha256,CASE WHEN expires_at<=NOW() AND status NOT IN ('consumed','failed') THEN 'expired' WHEN status='uploading' AND lease_until<=NOW() THEN 'failed' ELSE status END,expires_at FROM control_creative_asset_upload WHERE upload_id=$1 AND resource_id=$2 AND subject=$3 AND organization_id=$4`, id, resource, a.Subject, a.OrganizationID).Scan(&u.UploadID, &u.ResourceID, &u.Subject, &u.OrganizationID, &u.MediaRole, &u.MIME, &u.SizeBytes, &u.SHA256, &u.Status, &u.ExpiresAt)
	if errors.Is(e, sql.ErrNoRows) {
		return u, assetNotFound()
	}
	return u, e
}
func (p *Postgres) AssetUploadClaim(ctx context.Context, a domain.AssetActor, resource, id string) (domain.AssetUpload, error) {
	tx, e := p.db.BeginTx(ctx, nil)
	if e != nil {
		return domain.AssetUpload{}, e
	}
	defer tx.Rollback()
	if _, e = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(720261202)`); e != nil {
		return domain.AssetUpload{}, e
	}
	if e = cleanAssetUploads(ctx, tx); e != nil {
		return domain.AssetUpload{}, e
	}
	var u domain.AssetUpload
	e = tx.QueryRowContext(ctx, `SELECT upload_id,resource_id,subject,organization_id,media_role,mime,size_bytes,sha256,status,expires_at FROM control_creative_asset_upload WHERE upload_id=$1 AND subject=$2 AND organization_id=$3 AND ($4='' OR resource_id=$4)
        AND EXISTS (
            SELECT 1 FROM control_creative_asset_audit audit
            JOIN control_creative_asset_request receipt USING(subject,operation,request_id)
            WHERE audit.resource_id=control_creative_asset_upload.resource_id
              AND audit.subject=$2 AND audit.operation='upload.prepare' AND audit.token_id=$5
              AND receipt.organization_id=$3 AND receipt.response->>'uploadId'=$1
        ) FOR UPDATE`, id, a.Subject, a.OrganizationID, resource, a.TokenID).Scan(&u.UploadID, &u.ResourceID, &u.Subject, &u.OrganizationID, &u.MediaRole, &u.MIME, &u.SizeBytes, &u.SHA256, &u.Status, &u.ExpiresAt)
	if errors.Is(e, sql.ErrNoRows) {
		return u, assetNotFound()
	}
	if e != nil {
		return u, e
	}
	if u.Status != "prepared" {
		return u, assetConflict("上传句柄不能重复使用，请回读状态")
	}
	var n int
	if e = tx.QueryRowContext(ctx, `SELECT count(*) FROM control_creative_asset_upload WHERE status='uploading'`).Scan(&n); e != nil {
		return u, e
	}
	if n > 0 {
		return u, domain.NewError(429, "asset_upload_busy", "当前有上传正在核验，请稍后重试")
	}
	_, e = tx.ExecContext(ctx, `UPDATE control_creative_asset_upload SET status='uploading',lease_until=NOW()+INTERVAL '180 seconds' WHERE upload_id=$1`, id)
	if e != nil {
		return u, e
	}
	e = tx.Commit()
	return u, e
}
func (p *Postgres) AssetUploadFinish(ctx context.Context, a domain.AssetActor, id string, data []byte, verified bool) error {
	status := "failed"
	if verified {
		status = "verified"
	} else {
		data = nil
	}
	result, e := p.db.ExecContext(ctx, `UPDATE control_creative_asset_upload SET status=$4,data=$5,lease_until=NULL WHERE upload_id=$1 AND subject=$2 AND organization_id=$3 AND status='uploading' AND lease_until>NOW() AND expires_at>NOW()`, id, a.Subject, a.OrganizationID, status, data)
	if e != nil {
		return e
	}
	n, e := result.RowsAffected()
	if e == nil && n != 1 {
		return assetConflict("上传租约已失效，请回读状态")
	}
	return e
}
func (p *Postgres) AssetPreview(ctx context.Context, id, role string) (domain.CreativeResourceImage, error) {
	var v domain.CreativeResourceImage
	var e error
	switch role {
	case "cover":
		e = p.db.QueryRowContext(ctx, `SELECT r.image_mime,COALESCE(i.image_data,r.image_data),r.image_sha256 FROM control_creative_resource r LEFT JOIN control_creative_resource_item i ON i.item_id=r.cover_item_id AND i.resource_id=r.resource_id WHERE r.resource_id=$1 AND r.organization_id=$2`, id, domain.AssetOfficialOrganization).Scan(&v.Mime, &v.Data, &v.SHA256)
	case "video":
		e = p.db.QueryRowContext(ctx, `SELECT r.video_mime,COALESCE(i.image_data,r.video_data),r.video_sha256 FROM control_creative_resource r LEFT JOIN control_creative_resource_item i ON i.item_id=r.video_item_id AND i.resource_id=r.resource_id WHERE r.resource_id=$1 AND r.organization_id=$2`, id, domain.AssetOfficialOrganization).Scan(&v.Mime, &v.Data, &v.SHA256)
	default:
		return v, assetNotFound()
	}
	if errors.Is(e, sql.ErrNoRows) || e == nil && len(v.Data) == 0 {
		return v, assetNotFound()
	}
	return v, e
}

var _ AssetPublishingStore = (*Postgres)(nil)

type assetMediaQuery interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func assetMediaInventory(ctx context.Context, q assetMediaQuery, r domain.CreativeResource) ([]domain.AssetMedia, error) {
	media := []domain.AssetMedia{}
	if r.CoverItemID == "" && r.CoverSizeBytes > 0 {
		media = append(media, domain.AssetMedia{ItemID: "base", MediaRole: "cover", MIME: r.ImageMime, SizeBytes: r.CoverSizeBytes, SHA256: r.ImageSHA256, Verification: "legacy_unchecked"})
	}
	if r.VideoItemID == "" && r.VideoSizeBytes > 0 {
		media = append(media, domain.AssetMedia{ItemID: "video_base", MediaRole: "video", MIME: r.VideoMime, SizeBytes: r.VideoSizeBytes, SHA256: r.VideoSHA256, Verification: "legacy_unchecked"})
	}
	rows, e := q.QueryContext(ctx, `SELECT i.item_id,i.media_role,i.image_mime,octet_length(i.image_data),i.image_sha256,CASE WHEN u.status='consumed' AND u.sha256=i.image_sha256 AND u.size_bytes=octet_length(i.image_data) AND u.mime=i.image_mime THEN 'verified' ELSE 'legacy_unchecked' END FROM control_creative_resource_item i LEFT JOIN control_creative_asset_upload u ON u.upload_id=i.upload_id WHERE i.resource_id=$1 AND i.removed_at IS NULL ORDER BY i.sort_order,i.created_at,i.item_id`, r.ResourceID)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	for rows.Next() {
		var m domain.AssetMedia
		if e = rows.Scan(&m.ItemID, &m.MediaRole, &m.MIME, &m.SizeBytes, &m.SHA256, &m.Verification); e != nil {
			return nil, e
		}
		media = append(media, m)
	}
	return media, rows.Err()
}
