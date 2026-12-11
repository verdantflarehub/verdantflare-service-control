package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"time"
)

func assistantSHA(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
func (p *Postgres) AssistantAssetMutate(ctx context.Context, serviceURI string, c domain.AssistantAssetCommand) (domain.AssistantAssetResult, error) {
	var out domain.AssistantAssetResult
	tx, e := p.db.BeginTx(ctx, nil)
	if e != nil {
		return out, e
	}
	defer tx.Rollback()
	id := c.ResourceID
	if id == "" {
		id = c.Resource.ResourceID
	}
	if id == "" {
		return out, domain.NewError(400, "invalid_resource", "缺少资源 ID")
	}
	if _, e = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "assistant-resource|"+id); e != nil {
		return out, e
	}
	r, e := scanCreativeResource(tx.QueryRowContext(ctx, `SELECT `+creativeResourceCols+` FROM control_creative_resource WHERE resource_id=$1 FOR UPDATE`, id))
	exists := e == nil
	if e != nil && !errors.Is(e, sql.ErrNoRows) {
		return out, e
	}
	if exists && r.OrganizationID != c.OrganizationID {
		return out, domain.NewError(403, "assistant_asset_organization_forbidden", "受信服务没有目标作品组织的写权限")
	}
	requestID := id
	if c.Operation == "append" {
		requestID = id + ":" + c.Item.ItemID
	}
	if c.Operation == "delete" {
		requestID = id + ":" + c.ItemID
	}
	if requestID == "" {
		return out, domain.NewError(400, "invalid_item", "缺少稳定媒体项 ID")
	}
	intent := c
	intent.Image = nil
	intent.Video = nil
	raw, _ := json.Marshal(struct {
		Command                  domain.AssistantAssetCommand
		ImageSHA256, VideoSHA256 string
	}{intent, assistantSHA(c.Image), assistantSHA(c.Video)})
	digest := sha256.Sum256(raw)
	var oldHash string
	var old []byte
	e = tx.QueryRowContext(ctx, `SELECT payload_hash,response FROM control_creative_asset_request WHERE subject=$1 AND organization_id=$2 AND operation=$3 AND request_id=$4`, serviceURI, c.OrganizationID, "assistant."+c.Operation, requestID).Scan(&oldHash, &old)
	if e == nil {
		if oldHash != hex.EncodeToString(digest[:]) {
			return out, assetConflict("同一资源或媒体项 ID 对应不同内容")
		}
		e = json.Unmarshal(old, &out)
		return out, e
	}
	if !errors.Is(e, sql.ErrNoRows) {
		return out, e
	}
	if c.Operation != "create" && !exists {
		return out, assetNotFound()
	}
	switch c.Operation {
	case "create":
		if exists {
			return out, assetConflict("作品 ID 已存在")
		}
		r = c.Resource
		r.ResourceID = id
		r.OrganizationID = c.OrganizationID
		if r.Title == "" || r.Prompt == "" || (r.MediaType != "knowledge" && len(c.Image) == 0) {
			return out, domain.NewError(400, "invalid_resource", "缺少必要的素材字段或图片内容")
		}
		if r.MediaType == "video" && len(c.Video) == 0 {
			return out, domain.NewError(400, "invalid_video", "视频作品需要真实视频字节")
		}
		if r.Category == "" {
			r.Category = r.MediaType
		}
		if r.SubjectCategory == "" {
			r.SubjectCategory = "beauty"
		}
		if r.PostKind == "" {
			r.PostKind = "single"
		}
		if r.ImageMime == "" && len(c.Image) > 0 {
			r.ImageMime = "image/png"
		}
		if r.VerificationStatus == "" {
			r.VerificationStatus = "verified"
		}
		if r.MediaOrigin == "" {
			r.MediaOrigin = "station_generated"
		}
		if r.PromptOrigin == "" {
			r.PromptOrigin = "extracted"
		}
		r.ImageSHA256 = assistantSHA(c.Image)
		r.VideoSHA256 = assistantSHA(c.Video)
		r.VideoMime = c.VideoMIME
		if len(c.Video) > 0 && r.VideoMime == "" {
			r.VideoMime = "video/mp4"
		}
		_, e = tx.ExecContext(ctx, `INSERT INTO control_creative_resource(resource_id,organization_id,owner_subject,title,category,subject_category,media_type,post_kind,prompt,prompt_origin,source_url,source_author,engine,model_name,aspect_ratio,resolution,drive_path,verification_status,media_origin,analysis_summary,image_mime,image_sha256,image_data,video_mime,video_sha256,video_data) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26)`, id, r.OrganizationID, r.OwnerSubject, r.Title, r.Category, r.SubjectCategory, r.MediaType, r.PostKind, r.Prompt, r.PromptOrigin, r.SourceURL, r.SourceAuthor, r.Engine, r.ModelName, r.AspectRatio, r.Resolution, r.DrivePath, r.VerificationStatus, r.MediaOrigin, r.AnalysisSummary, r.ImageMime, r.ImageSHA256, c.Image, r.VideoMime, r.VideoSHA256, c.Video)
	case "append":
		if len(c.Image) == 0 {
			return out, domain.NewError(400, "invalid_item", "缺少图片内容")
		}
		it := c.Item
		it.ResourceID = id
		it.ImageSHA256 = assistantSHA(c.Image)
		if it.ImageMime == "" {
			it.ImageMime = "image/png"
		}
		// Retain original cover as a child before appending the first item.
		_, e = tx.ExecContext(ctx, `INSERT INTO control_creative_resource_item(item_id,resource_id,sort_order,label,engine,model_name,aspect_ratio,resolution,image_mime,image_data,image_sha256) SELECT resource_id||'_base',resource_id,0,'原图',engine,model_name,aspect_ratio,resolution,image_mime,image_data,image_sha256 FROM control_creative_resource WHERE resource_id=$1 AND image_data IS NOT NULL AND octet_length(image_data)>0 AND NOT EXISTS(SELECT 1 FROM control_creative_resource_item WHERE resource_id=$1 AND removed_at IS NULL AND (media_role='image_item' OR item_id=control_creative_resource.cover_item_id)) ON CONFLICT DO NOTHING`, id)
		if e != nil {
			return out, e
		}
		if it.SortOrder == 0 {
			if e = tx.QueryRowContext(ctx, `SELECT COALESCE(max(sort_order),0)+1 FROM control_creative_resource_item WHERE resource_id=$1 AND media_role<>'video' AND removed_at IS NULL`, id).Scan(&it.SortOrder); e != nil {
				return out, e
			}
		}
		var inserted int
		e = tx.QueryRowContext(ctx, `INSERT INTO control_creative_resource_item(item_id,resource_id,sort_order,step_label,label,engine,model_name,aspect_ratio,resolution,edit_prompt,note,image_mime,image_data,image_sha256) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14) ON CONFLICT (item_id) DO NOTHING RETURNING 1`, it.ItemID, id, it.SortOrder, it.StepLabel, it.Label, it.Engine, it.ModelName, it.AspectRatio, it.Resolution, it.EditPrompt, it.Note, it.ImageMime, c.Image, it.ImageSHA256).Scan(&inserted)
		if errors.Is(e, sql.ErrNoRows) {
			return out, assetConflict("媒体项 ID 已被使用")
		}
		if e != nil {
			return out, e
		}
		if c.PostKind == "compare" || c.PostKind == "edit" {
			r.PostKind = c.PostKind
		}
		if it.Engine != "" && it.Engine != "author" {
			r.VerificationStatus = "verified"
		}
		_, e = tx.ExecContext(ctx, `UPDATE control_creative_resource SET revision=revision+1,post_kind=$2,verification_status=$3,updated_at=NOW() WHERE resource_id=$1`, id, r.PostKind, r.VerificationStatus)
		it.ImageURL = creativeResourceItemImageURL(id, it.ItemID)
		it.CreatedAt = time.Now().UTC()
		out.Item = it
	case "delete":
		var removedSHA string
		if c.ItemID == "base" {
			removedSHA = r.ImageSHA256
			_, e = tx.ExecContext(ctx, `UPDATE control_creative_resource_item SET removed_at=NOW() WHERE resource_id=$1 AND item_id=$2`, id, func() string {
				if r.CoverItemID != "" {
					return r.CoverItemID
				}
				return id + "_base"
			}())
			if e != nil {
				return out, e
			}
		} else {
			e = tx.QueryRowContext(ctx, `UPDATE control_creative_resource_item SET removed_at=NOW() WHERE resource_id=$1 AND item_id=$2 AND removed_at IS NULL AND (media_role='image_item' OR item_id=$3) RETURNING image_sha256`, id, c.ItemID, r.CoverItemID).Scan(&removedSHA)
			if errors.Is(e, sql.ErrNoRows) {
				return out, assetNotFound()
			}
			if e != nil {
				return out, e
			}
		}
		var nextID, nextMIME, nextSHA string
		e = tx.QueryRowContext(ctx, `SELECT item_id,image_mime,image_sha256 FROM control_creative_resource_item WHERE resource_id=$1 AND removed_at IS NULL AND (media_role='image_item' OR item_id=$2) ORDER BY CASE WHEN item_id=$2 THEN 0 ELSE 1 END,sort_order,created_at,item_id LIMIT 1`, id, r.CoverItemID).Scan(&nextID, &nextMIME, &nextSHA)
		if errors.Is(e, sql.ErrNoRows) {
			_, e = tx.ExecContext(ctx, `UPDATE control_creative_resource SET status='withdrawn',revision=revision+1,updated_at=NOW() WHERE resource_id=$1`, id)
			out.Withdrawn = true
		} else if e == nil {
			if removedSHA == r.ImageSHA256 || r.CoverItemID == c.ItemID {
				_, e = tx.ExecContext(ctx, `UPDATE control_creative_resource SET cover_item_id=$2,image_mime=$3,image_sha256=$4,revision=revision+1,updated_at=NOW() WHERE resource_id=$1`, id, nextID, nextMIME, nextSHA)
			} else {
				_, e = tx.ExecContext(ctx, `UPDATE control_creative_resource SET revision=revision+1,updated_at=NOW() WHERE resource_id=$1`, id)
			}
		}
	case "withdraw":
		_, e = tx.ExecContext(ctx, `UPDATE control_creative_resource SET status='withdrawn',revision=revision+1,updated_at=NOW() WHERE resource_id=$1`, id)
		out.Withdrawn = true
	default:
		return out, domain.NewError(400, "invalid_operation", "无效的 Assistant 资产操作")
	}
	if e != nil {
		return out, e
	}
	out.Resource, e = scanCreativeResource(tx.QueryRowContext(ctx, `SELECT `+creativeResourceCols+` FROM control_creative_resource WHERE resource_id=$1 AND organization_id=$2`, id, c.OrganizationID))
	if e != nil {
		return out, e
	}
	out.Resource.Items, e = loadCreativeItems(ctx, tx, out.Resource)
	if e != nil {
		return out, e
	}
	out.Resource.ItemCount = len(out.Resource.Items)
	if out.Resource.Status == "active" && out.Resource.CurrentPublicationID != "" {
		current, err := readAsset(ctx, tx, id, false)
		if err != nil {
			return out, err
		}
		if !domain.AssetReady(current).Ready {
			return out, domain.NewError(400, "asset_not_ready", "已发布作品修改后必须仍满足发布条件")
		}
		current.CurrentPublicationID = assetID("pub")
		current.DrivePath = ""
		current.OwnerSubject = ""
		current.Items = out.Resource.Items
		current.ItemCount = len(current.Items)
		current.Media, err = assetMediaInventory(ctx, tx, current)
		if err != nil {
			return out, err
		}
		snapshot, _ := json.Marshal(current)
		_, e = tx.ExecContext(ctx, `INSERT INTO control_creative_publication(publication_id,resource_id,revision,snapshot) VALUES($1,$2,$3,$4)`, current.CurrentPublicationID, id, current.Revision, snapshot)
		if e != nil {
			return out, e
		}
		_, e = tx.ExecContext(ctx, `UPDATE control_creative_resource SET current_publication_id=$2 WHERE resource_id=$1`, id, current.CurrentPublicationID)
		if e != nil {
			return out, e
		}
		out.Resource.CurrentPublicationID = current.CurrentPublicationID
	}
	response, _ := json.Marshal(out)
	_, e = tx.ExecContext(ctx, `INSERT INTO control_creative_asset_request(subject,organization_id,operation,request_id,payload_hash,response) VALUES($1,$2,$3,$4,$5,$6)`, serviceURI, c.OrganizationID, "assistant."+c.Operation, requestID, hex.EncodeToString(digest[:]), response)
	if e != nil {
		return out, e
	}
	_, e = tx.ExecContext(ctx, `INSERT INTO control_creative_asset_audit(resource_id,operation,subject,request_id,revision) VALUES($1,$2,$3,$4,$5)`, id, "assistant."+c.Operation, serviceURI, requestID, out.Resource.Revision)
	if e != nil {
		return out, e
	}
	return out, tx.Commit()
}
