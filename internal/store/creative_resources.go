package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

const creativeResourceSchemaSQL = `
CREATE TABLE IF NOT EXISTS control_creative_resource (
    resource_id TEXT PRIMARY KEY,
    organization_id TEXT NOT NULL,
    owner_subject TEXT NOT NULL,
    title TEXT NOT NULL,
    category TEXT NOT NULL CHECK (category IN ('image', 'video', 'knowledge', 'outfit', 'pose', 'motion_transfer')),
    subject_category TEXT NOT NULL DEFAULT 'beauty' CHECK (subject_category IN ('beauty', 'handsome', 'animal', 'white_model', 'wuxia', 'action', 'scifi_fantasy', 'dance', 'drama', 'skill_oss', 'director_craft', 'workflow_guide', 'industry_model', 'prompt_library')),
    post_kind TEXT NOT NULL DEFAULT 'single' CHECK (post_kind IN ('single', 'compare', 'edit')),
    media_type TEXT NOT NULL DEFAULT 'image' CHECK (media_type IN ('image', 'video', 'knowledge')),
    prompt TEXT NOT NULL,
    prompt_origin TEXT NOT NULL DEFAULT 'extracted',
    source_url TEXT NOT NULL DEFAULT '',
    source_author TEXT NOT NULL DEFAULT '',
    engine TEXT NOT NULL DEFAULT '',
    model_name TEXT NOT NULL DEFAULT '',
    aspect_ratio TEXT NOT NULL DEFAULT '',
    resolution TEXT NOT NULL DEFAULT '',
    drive_path TEXT NOT NULL DEFAULT '',
    verification_status TEXT NOT NULL DEFAULT 'verified' CHECK (verification_status IN ('verified', 'unverified')),
    media_origin TEXT NOT NULL DEFAULT 'station_generated' CHECK (media_origin IN ('station_generated', 'author_original', 'none')),
    analysis_summary TEXT NOT NULL DEFAULT '',
    image_mime TEXT NOT NULL DEFAULT 'image/png',
    image_data BYTEA NOT NULL,
    image_sha256 TEXT NOT NULL,
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0),
    status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'withdrawn')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE TABLE IF NOT EXISTS control_creative_resource_item (
    item_id TEXT PRIMARY KEY,
    resource_id TEXT NOT NULL REFERENCES control_creative_resource(resource_id) ON DELETE CASCADE,
    sort_order INTEGER NOT NULL DEFAULT 0,
    step_label TEXT NOT NULL DEFAULT '',
    label TEXT NOT NULL DEFAULT '',
    engine TEXT NOT NULL DEFAULT '',
    model_name TEXT NOT NULL DEFAULT '',
    aspect_ratio TEXT NOT NULL DEFAULT '',
    resolution TEXT NOT NULL DEFAULT '',
    edit_prompt TEXT NOT NULL DEFAULT '',
    note TEXT NOT NULL DEFAULT '',
    image_mime TEXT NOT NULL DEFAULT 'image/png',
    image_data BYTEA NOT NULL,
    image_sha256 TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS control_creative_resource_org_idx
    ON control_creative_resource (organization_id, status, created_at DESC);
CREATE INDEX IF NOT EXISTS control_creative_resource_item_res_idx
    ON control_creative_resource_item (resource_id, sort_order, created_at);
ALTER TABLE control_creative_resource
    ADD COLUMN IF NOT EXISTS verification_status TEXT NOT NULL DEFAULT 'verified',
    ADD COLUMN IF NOT EXISTS media_origin TEXT NOT NULL DEFAULT 'station_generated',
    ADD COLUMN IF NOT EXISTS analysis_summary TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS video_mime TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS video_data BYTEA,
    ADD COLUMN IF NOT EXISTS video_sha256 TEXT NOT NULL DEFAULT '';
-- Existing classification constraints are owned by explicit migrations; never narrow them at startup.

`

const assetPublishingSchemaSQL = `
BEGIN;
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';
-- Additive migration: do not relabel legacy authorship or rewrite media.
ALTER TABLE control_creative_resource ALTER COLUMN image_data DROP NOT NULL;
DO $$
BEGIN
 IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='control_creative_resource'::regclass AND conname='control_creative_resource_status_check' AND position('draft' IN pg_get_constraintdef(oid))>0) THEN
  ALTER TABLE control_creative_resource DROP CONSTRAINT IF EXISTS control_creative_resource_status_check;
  ALTER TABLE control_creative_resource ADD CONSTRAINT control_creative_resource_status_check CHECK (status IN ('draft','active','withdrawn'));
 END IF;
END $$;
ALTER TABLE control_creative_resource
 ADD COLUMN IF NOT EXISTS publication_kind TEXT NOT NULL DEFAULT 'legacy_unclassified',
 ADD COLUMN IF NOT EXISTS rights_statement TEXT NOT NULL DEFAULT '',
 ADD COLUMN IF NOT EXISTS rights_evidence_url TEXT NOT NULL DEFAULT '',
 ADD COLUMN IF NOT EXISTS audience TEXT NOT NULL DEFAULT 'vf_org',
 ADD COLUMN IF NOT EXISTS current_publication_id TEXT NOT NULL DEFAULT '',
 ADD COLUMN IF NOT EXISTS cover_item_id TEXT NOT NULL DEFAULT '',
 ADD COLUMN IF NOT EXISTS video_item_id TEXT NOT NULL DEFAULT '';
ALTER TABLE control_creative_resource_item ADD COLUMN IF NOT EXISTS media_role TEXT NOT NULL DEFAULT 'image_item', ADD COLUMN IF NOT EXISTS removed_at TIMESTAMPTZ, ADD COLUMN IF NOT EXISTS upload_id TEXT NOT NULL DEFAULT '';
CREATE TABLE IF NOT EXISTS control_creative_publication (
 publication_id TEXT PRIMARY KEY,
 resource_id TEXT NOT NULL REFERENCES control_creative_resource(resource_id),
 revision INTEGER NOT NULL,
 snapshot JSONB NOT NULL,
 created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
 UNIQUE(resource_id,revision)
);
CREATE TABLE IF NOT EXISTS control_creative_asset_request (
 subject TEXT NOT NULL, organization_id TEXT NOT NULL, operation TEXT NOT NULL,
 request_id TEXT NOT NULL, payload_hash TEXT NOT NULL, response JSONB NOT NULL,
 PRIMARY KEY(subject,organization_id,operation,request_id)
);
CREATE TABLE IF NOT EXISTS control_creative_asset_audit (
 id BIGSERIAL PRIMARY KEY, resource_id TEXT NOT NULL REFERENCES control_creative_resource(resource_id),
 operation TEXT NOT NULL, subject TEXT NOT NULL, token_id TEXT NOT NULL DEFAULT '',
 request_id TEXT NOT NULL, revision INTEGER NOT NULL, reason TEXT NOT NULL DEFAULT '',
 created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE TABLE IF NOT EXISTS control_creative_asset_upload (
 upload_id TEXT PRIMARY KEY, resource_id TEXT NOT NULL REFERENCES control_creative_resource(resource_id),
 subject TEXT NOT NULL, organization_id TEXT NOT NULL, media_role TEXT NOT NULL,
 mime TEXT NOT NULL, size_bytes BIGINT NOT NULL CHECK(size_bytes > 0 AND size_bytes <= 33554432),
 sha256 TEXT NOT NULL, status TEXT NOT NULL CHECK(status IN ('prepared','uploading','verified','consumed','expired','failed')),
 expires_at TIMESTAMPTZ NOT NULL, lease_until TIMESTAMPTZ, data BYTEA,
 created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS control_creative_asset_upload_quota ON control_creative_asset_upload(organization_id,status,expires_at);
CREATE INDEX IF NOT EXISTS control_creative_asset_audit_resource ON control_creative_asset_audit(resource_id,id DESC);
CREATE INDEX IF NOT EXISTS control_creative_asset_ops ON control_creative_resource(organization_id,media_type,created_at DESC,resource_id DESC);

DO $$
DECLARE target_owner TEXT; tbl TEXT;
BEGIN
 SELECT pg_get_userbyid(relowner) INTO target_owner FROM pg_class WHERE oid='control_repository_state'::regclass;
 FOREACH tbl IN ARRAY ARRAY['control_creative_publication','control_creative_asset_request','control_creative_asset_audit','control_creative_asset_upload'] LOOP
  IF EXISTS (SELECT 1 FROM pg_class WHERE oid=to_regclass(tbl) AND pg_get_userbyid(relowner)<>target_owner) THEN
   EXECUTE format('ALTER TABLE %I OWNER TO %I',tbl,target_owner);
  END IF;
 END LOOP;
END $$;
COMMIT;
`

func ensureCreativeResourceSchema(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, creativeResourceSchemaSQL); err != nil {
		return err
	}
	// Explicit production migrations own DDL. A migrated runtime only reads the
	// catalog here; it never retakes the status constraint lock or ALTER OWNER.
	var ready bool
	err := db.QueryRowContext(ctx, `SELECT
 (SELECT count(*)=4 FROM pg_class WHERE oid IN (to_regclass('control_creative_publication'),to_regclass('control_creative_asset_request'),to_regclass('control_creative_asset_audit'),to_regclass('control_creative_asset_upload'))) AND
 (SELECT count(*)=8 FROM information_schema.columns WHERE table_schema='public' AND table_name='control_creative_resource' AND column_name IN ('publication_kind','rights_statement','rights_evidence_url','audience','current_publication_id','cover_item_id','video_item_id','revision')) AND
 (SELECT count(*)=3 FROM information_schema.columns WHERE table_schema='public' AND table_name='control_creative_resource_item' AND column_name IN ('media_role','removed_at','upload_id')) AND
 EXISTS(SELECT 1 FROM pg_constraint WHERE conrelid='control_creative_resource'::regclass AND conname='control_creative_resource_status_check' AND position('draft' IN pg_get_constraintdef(oid))>0) AND
 NOT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema='public' AND table_name='control_creative_resource' AND column_name='image_data' AND is_nullable='NO')`).Scan(&ready)
	if err != nil || ready {
		return err
	}
	_, err = db.ExecContext(ctx, assetPublishingSchemaSQL)
	return err
}

func creativeResourceImageURL(id string) string {
	return "/api/control/resources/" + id + "/image"
}

func creativeResourceVideoURL(id string) string {
	return "/api/control/resources/" + id + "/video"
}

func creativeResourceItemImageURL(resourceID, itemID string) string {
	return "/api/control/resources/" + resourceID + "/items/" + itemID + "/image"
}

type CreativeResourceStore interface {
	CreateCreativeResource(context.Context, domain.CreativeResource, []byte) (domain.CreativeResource, error)
	AttachCreativeResourceVideo(context.Context, string, string, []byte) error
	AppendCreativeResourceItem(context.Context, string, string, domain.CreativeResourceItem, []byte) (domain.CreativeResourceItem, error)
	ListCreativeResources(context.Context, string, string, string) ([]domain.CreativeResource, error)
	GetCreativeResource(context.Context, string, string) (domain.CreativeResource, error)
	GetPublicKnowledgeOG(context.Context, string) (domain.CreativeResource, domain.CreativeResourceImage, error)
	GetCreativeResourceImage(context.Context, string, string) (domain.CreativeResourceImage, error)
	GetCreativeResourceImageMeta(context.Context, string, string) (domain.CreativeResourceImage, error)
	GetCreativeResourceVideo(context.Context, string, string) (domain.CreativeResourceImage, error)
	GetCreativeResourceVideoMeta(context.Context, string, string) (domain.CreativeResourceImage, error)
	GetCreativeResourceItemImage(context.Context, string, string, string) (domain.CreativeResourceImage, error)
	GetCreativeResourceItemImageMeta(context.Context, string, string, string) (domain.CreativeResourceImage, error)
	SetCreativeResourceCover(context.Context, string, string, string) (domain.CreativeResource, error)
	UpdateCreativeResource(context.Context, string, string, string, string, string) (domain.CreativeResource, error)
	DeleteCreativeResourceItem(context.Context, string, string, string) (domain.CreativeResource, bool, error)
	WithdrawCreativeResource(context.Context, string, string) (domain.CreativeResource, error)
}

const creativeResourceCols = `resource_id, organization_id, owner_subject, title, category, subject_category, media_type, post_kind, prompt, prompt_origin, source_url, source_author, engine, model_name, aspect_ratio, resolution, drive_path, verification_status, media_origin, analysis_summary, image_mime, image_sha256, video_mime, video_sha256, revision, status, created_at, updated_at, publication_kind, rights_statement, rights_evidence_url, audience, current_publication_id, cover_item_id, video_item_id`

func scanCreativeResource(row interface{ Scan(...any) error }) (domain.CreativeResource, error) {
	var r domain.CreativeResource
	err := row.Scan(
		&r.ResourceID, &r.OrganizationID, &r.OwnerSubject, &r.Title, &r.Category, &r.SubjectCategory,
		&r.MediaType, &r.PostKind, &r.Prompt, &r.PromptOrigin, &r.SourceURL, &r.SourceAuthor,
		&r.Engine, &r.ModelName, &r.AspectRatio, &r.Resolution, &r.DrivePath,
		&r.VerificationStatus, &r.MediaOrigin, &r.AnalysisSummary,
		&r.ImageMime, &r.ImageSHA256, &r.VideoMime, &r.VideoSHA256, &r.Revision, &r.Status, &r.CreatedAt, &r.UpdatedAt,
		&r.PublicationKind, &r.RightsStatement, &r.RightsEvidenceURL, &r.Audience, &r.CurrentPublicationID, &r.CoverItemID, &r.VideoItemID,
	)
	if err == nil {
		if r.ImageSHA256 != "" {
			r.ImageURL = creativeResourceImageURL(r.ResourceID)
		}
		if r.VideoSHA256 != "" {
			r.VideoURL = creativeResourceVideoURL(r.ResourceID)
		}
		if r.ImageSHA256 != "" {
			r.ItemCount = 1
		}
	}
	return r, err
}

func synthesizeBaseItem(r domain.CreativeResource) domain.CreativeResourceItem {
	label := r.ModelName
	if label == "" {
		label = "原图"
	}
	step := ""
	if r.PostKind == "edit" {
		step = "① 母版 v1"
	}
	return domain.CreativeResourceItem{
		ItemID:      "base",
		ResourceID:  r.ResourceID,
		SortOrder:   0,
		StepLabel:   step,
		Label:       label,
		Engine:      r.Engine,
		ModelName:   r.ModelName,
		AspectRatio: r.AspectRatio,
		Resolution:  r.Resolution,
		ImageMime:   r.ImageMime,
		ImageSHA256: r.ImageSHA256,
		ImageURL:    creativeResourceImageURL(r.ResourceID),
		CreatedAt:   r.CreatedAt,
	}
}

func (p *Postgres) loadItems(ctx context.Context, r domain.CreativeResource) ([]domain.CreativeResourceItem, error) {
	return loadCreativeItems(ctx, p.db, r)
}
func loadCreativeItems(ctx context.Context, q assetMediaQuery, r domain.CreativeResource) ([]domain.CreativeResourceItem, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT item_id, resource_id, sort_order, step_label, label, engine, model_name, aspect_ratio, resolution, edit_prompt, note, image_mime, image_sha256, created_at
		 FROM control_creative_resource_item
		 WHERE resource_id=$1 AND (media_role='image_item' OR item_id=$2) AND removed_at IS NULL ORDER BY CASE WHEN item_id=$2 THEN 0 ELSE 1 END,sort_order ASC, created_at ASC`, r.ResourceID, r.CoverItemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]domain.CreativeResourceItem, 0)
	for rows.Next() {
		var it domain.CreativeResourceItem
		if err := rows.Scan(
			&it.ItemID, &it.ResourceID, &it.SortOrder, &it.StepLabel, &it.Label,
			&it.Engine, &it.ModelName, &it.AspectRatio, &it.Resolution,
			&it.EditPrompt, &it.Note, &it.ImageMime, &it.ImageSHA256, &it.CreatedAt,
		); err != nil {
			return nil, err
		}
		it.ImageURL = creativeResourceItemImageURL(it.ResourceID, it.ItemID)
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(items) == 0 && r.ImageSHA256 != "" && r.CoverItemID == "" {
		return []domain.CreativeResourceItem{synthesizeBaseItem(r)}, nil
	}
	return items, nil
}

func isValidSubjectCategory(sc string) bool {
	switch sc {
	case "beauty", "handsome", "animal", "white_model", "wuxia", "action", "scifi_fantasy", "dance", "drama", "skill_oss", "director_craft", "workflow_guide", "industry_model", "prompt_library":
		return true
	default:
		return false
	}
}

func (p *Postgres) CreateCreativeResource(ctx context.Context, r domain.CreativeResource, imageData []byte) (domain.CreativeResource, error) {
	return p.insertCreativeResource(ctx, r, imageData, nil)
}

func (p *Postgres) CreateCreativeVideo(ctx context.Context, r domain.CreativeResource, imageData, videoData []byte) (domain.CreativeResource, error) {
	if r.MediaType != "video" || len(videoData) == 0 {
		return domain.CreativeResource{}, domain.NewError(400, "invalid_video", "缺少视频内容")
	}
	sum := sha256.Sum256(videoData)
	r.VideoSHA256 = hex.EncodeToString(sum[:])
	return p.insertCreativeResource(ctx, r, imageData, videoData)
}

func (p *Postgres) insertCreativeResource(ctx context.Context, r domain.CreativeResource, imageData, videoData []byte) (domain.CreativeResource, error) {
	if r.Category == "" {
		if r.MediaType != "" {
			r.Category = r.MediaType
		} else {
			r.Category = "image"
		}
	}
	if r.MediaType == "" {
		switch r.Category {
		case "video":
			r.MediaType = "video"
		case "knowledge":
			r.MediaType = "knowledge"
		default:
			r.MediaType = "image"
		}
	}
	if r.ResourceID == "" || r.OrganizationID == "" || r.Title == "" || r.Prompt == "" || (r.MediaType != "knowledge" && len(imageData) == 0) {
		return domain.CreativeResource{}, domain.NewError(400, "invalid_resource", "缺少必要的素材字段或图片内容")
	}
	if r.SubjectCategory == "" {
		if r.MediaType == "knowledge" {
			r.SubjectCategory = "skill_oss"
		} else {
			r.SubjectCategory = "beauty"
		}
	} else if !isValidSubjectCategory(r.SubjectCategory) {
		return domain.CreativeResource{}, domain.NewError(400, "invalid_subject_category", "分类无效")
	}
	if r.PostKind == "" {
		r.PostKind = "single"
	}
	if r.PromptOrigin == "" {
		r.PromptOrigin = "extracted"
	}
	if r.VerificationStatus != "unverified" {
		r.VerificationStatus = "verified"
	}
	if r.MediaOrigin != "author_original" && r.MediaOrigin != "none" {
		r.MediaOrigin = "station_generated"
	}
	if len(imageData) > 0 {
		if r.ImageMime == "" {
			r.ImageMime = "image/png"
		}
		sum := sha256.Sum256(imageData)
		r.ImageSHA256 = hex.EncodeToString(sum[:])
	} else {
		imageData = []byte{}
		r.ImageMime = ""
		r.ImageSHA256 = ""
	}

	created, err := scanCreativeResource(p.db.QueryRowContext(ctx,
		`INSERT INTO control_creative_resource (
			resource_id, organization_id, owner_subject, title, category, subject_category, media_type, post_kind,
			prompt, prompt_origin, source_url, source_author, engine, model_name, aspect_ratio,
			resolution, drive_path, verification_status, media_origin, analysis_summary, image_mime, image_data, image_sha256, video_mime, video_data, video_sha256, revision, status
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,1,'active')
		RETURNING `+creativeResourceCols,
		r.ResourceID, r.OrganizationID, r.OwnerSubject, r.Title, r.Category, r.SubjectCategory, r.MediaType, r.PostKind,
		r.Prompt, r.PromptOrigin, r.SourceURL, r.SourceAuthor, r.Engine, r.ModelName, r.AspectRatio,
		r.Resolution, r.DrivePath, r.VerificationStatus, r.MediaOrigin, r.AnalysisSummary, r.ImageMime, imageData, r.ImageSHA256,
		r.VideoMime, videoData, r.VideoSHA256,
	))
	if err != nil {
		return domain.CreativeResource{}, fmt.Errorf("create creative resource: %w", err)
	}
	if created.ImageSHA256 != "" {
		created.Items = []domain.CreativeResourceItem{synthesizeBaseItem(created)}
		created.ItemCount = 1
	}
	return created, nil
}

func (p *Postgres) AttachCreativeResourceVideo(ctx context.Context, resourceID, videoMime string, videoData []byte) error {
	if resourceID == "" || len(videoData) == 0 {
		return domain.NewError(400, "invalid_video", "缺少视频内容")
	}
	if videoMime == "" {
		videoMime = "video/mp4"
	}
	sum := sha256.Sum256(videoData)
	shaHex := hex.EncodeToString(sum[:])
	res, err := p.db.ExecContext(ctx,
		`UPDATE control_creative_resource
		 SET video_mime=$2, video_data=$3, video_sha256=$4, revision=revision+1, updated_at=NOW()
		 WHERE resource_id=$1`,
		resourceID, videoMime, videoData, shaHex)
	if err != nil {
		return fmt.Errorf("attach creative resource video: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return domain.NewError(404, "resource_not_found", "创意素材不存在")
	}
	return nil
}

func (p *Postgres) AppendCreativeResourceItem(ctx context.Context, resourceID, upgradePostKind string, item domain.CreativeResourceItem, imageData []byte) (domain.CreativeResourceItem, error) {
	if resourceID == "" || item.ItemID == "" || len(imageData) == 0 {
		return domain.CreativeResourceItem{}, domain.NewError(400, "invalid_item", "缺少媒体项字段或图片内容")
	}
	if item.ImageMime == "" {
		item.ImageMime = "image/png"
	}
	sum := sha256.Sum256(imageData)
	item.ImageSHA256 = hex.EncodeToString(sum[:])

	// Ensure base item exists in child table if appending first child
	var cnt int
	if err := p.db.QueryRowContext(ctx, `SELECT count(*) FROM control_creative_resource_item WHERE resource_id=$1 AND media_role<>'video' AND removed_at IS NULL`, resourceID).Scan(&cnt); err != nil {
		return domain.CreativeResourceItem{}, err
	}
	if cnt == 0 {
		_, err := p.db.ExecContext(ctx, `
			INSERT INTO control_creative_resource_item (
				item_id, resource_id, sort_order, step_label, label, engine, model_name,
				aspect_ratio, resolution, edit_prompt, note, image_mime, image_data, image_sha256
			)
			SELECT resource_id || '_base', resource_id, 0,
				CASE WHEN $2 = 'edit' THEN '① 母版 v1' ELSE '' END,
				COALESCE(NULLIF(model_name, ''), '母版 v1'),
				engine, model_name, aspect_ratio, resolution, '', '', image_mime, image_data, image_sha256
			FROM control_creative_resource WHERE resource_id=$1
			ON CONFLICT (item_id) DO NOTHING`, resourceID, upgradePostKind)
		if err != nil {
			return domain.CreativeResourceItem{}, err
		}
		cnt = 1
	}
	if item.SortOrder == 0 {
		item.SortOrder = cnt
	}
	var out domain.CreativeResourceItem
	err := p.db.QueryRowContext(ctx, `
		INSERT INTO control_creative_resource_item (
			item_id, resource_id, sort_order, step_label, label, engine, model_name,
			aspect_ratio, resolution, edit_prompt, note, image_mime, image_data, image_sha256
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)
		RETURNING item_id, resource_id, sort_order, step_label, label, engine, model_name, aspect_ratio, resolution, edit_prompt, note, image_mime, image_sha256, created_at`,
		item.ItemID, resourceID, item.SortOrder, item.StepLabel, item.Label, item.Engine, item.ModelName,
		item.AspectRatio, item.Resolution, item.EditPrompt, item.Note, item.ImageMime, imageData, item.ImageSHA256,
	).Scan(
		&out.ItemID, &out.ResourceID, &out.SortOrder, &out.StepLabel, &out.Label,
		&out.Engine, &out.ModelName, &out.AspectRatio, &out.Resolution,
		&out.EditPrompt, &out.Note, &out.ImageMime, &out.ImageSHA256, &out.CreatedAt,
	)
	if err != nil {
		return domain.CreativeResourceItem{}, fmt.Errorf("append creative resource item: %w", err)
	}
	out.ImageURL = creativeResourceItemImageURL(out.ResourceID, out.ItemID)
	promoteVerified := item.Engine != "" && item.Engine != "author"
	if upgradePostKind == "compare" || upgradePostKind == "edit" {
		if promoteVerified {
			_, _ = p.db.ExecContext(ctx, `UPDATE control_creative_resource SET post_kind=$2, verification_status='verified', revision=revision+1, updated_at=NOW() WHERE resource_id=$1`, resourceID, upgradePostKind)
		} else {
			_, _ = p.db.ExecContext(ctx, `UPDATE control_creative_resource SET post_kind=$2, revision=revision+1, updated_at=NOW() WHERE resource_id=$1`, resourceID, upgradePostKind)
		}
	} else if promoteVerified {
		_, _ = p.db.ExecContext(ctx, `UPDATE control_creative_resource SET verification_status='verified', revision=revision+1, updated_at=NOW() WHERE resource_id=$1`, resourceID)
	}
	return out, nil
}

func (p *Postgres) ListCreativeResources(ctx context.Context, orgID, mediaType, subjectCategory string) ([]domain.CreativeResource, error) {
	mt := strings.TrimSpace(mediaType)
	sc := strings.TrimSpace(subjectCategory)
	rows, err := p.db.QueryContext(ctx,
		`SELECT r.resource_id, r.organization_id, r.owner_subject, r.title, r.category, r.subject_category,
		        r.media_type, r.post_kind,
		        CASE WHEN r.media_type='knowledge' THEN LEFT(r.prompt, 400) ELSE LEFT(r.prompt, 160) END AS prompt,
		        r.prompt_origin, r.source_url, r.source_author,
		        r.engine, r.model_name, r.aspect_ratio, r.resolution, r.drive_path,
		        r.verification_status, r.media_origin, LEFT(r.analysis_summary, 240) AS analysis_summary,
		        r.image_mime, r.image_sha256, r.video_mime, r.video_sha256, r.revision, r.status, r.created_at, r.updated_at,
 r.publication_kind,r.rights_statement,r.rights_evidence_url,r.audience,r.current_publication_id,r.cover_item_id,r.video_item_id,
		        GREATEST(CASE WHEN r.image_sha256='' THEN 0 ELSE 1 END, (SELECT count(*) FROM control_creative_resource_item i WHERE i.resource_id = r.resource_id AND (i.media_role='image_item' OR i.item_id=r.cover_item_id) AND i.removed_at IS NULL)) AS item_count
		 FROM control_creative_resource r
		 WHERE (r.organization_id=$1 OR r.organization_id='verdantflare-team' OR $1='org_verdantflare' OR (r.organization_id='org_verdantflare' AND r.audience='hub_members'))
		   AND r.status='active'
		   AND ($2='' OR $2='all' OR r.media_type=$2)
		   AND ($3='' OR $3='all' OR r.subject_category=$3)
		 ORDER BY r.created_at DESC LIMIT 200`, orgID, mt, sc)
	if err != nil {
		return nil, fmt.Errorf("list creative resources: %w", err)
	}
	defer rows.Close()
	items := make([]domain.CreativeResource, 0)
	for rows.Next() {
		var r domain.CreativeResource
		if err := rows.Scan(
			&r.ResourceID, &r.OrganizationID, &r.OwnerSubject, &r.Title, &r.Category, &r.SubjectCategory,
			&r.MediaType, &r.PostKind, &r.Prompt, &r.PromptOrigin, &r.SourceURL, &r.SourceAuthor,
			&r.Engine, &r.ModelName, &r.AspectRatio, &r.Resolution, &r.DrivePath,
			&r.VerificationStatus, &r.MediaOrigin, &r.AnalysisSummary,
			&r.ImageMime, &r.ImageSHA256, &r.VideoMime, &r.VideoSHA256, &r.Revision, &r.Status, &r.CreatedAt, &r.UpdatedAt,
			&r.PublicationKind, &r.RightsStatement, &r.RightsEvidenceURL, &r.Audience, &r.CurrentPublicationID, &r.CoverItemID, &r.VideoItemID,
			&r.ItemCount,
		); err != nil {
			return nil, fmt.Errorf("scan creative resource: %w", err)
		}
		if r.ImageSHA256 != "" {
			r.ImageURL = creativeResourceImageURL(r.ResourceID)
		}
		r.CanEdit = r.OrganizationID == orgID && r.OrganizationID != domain.AssetOfficialOrganization && r.OrganizationID != "verdantflare-team"
		if r.VideoSHA256 != "" {
			r.VideoURL = creativeResourceVideoURL(r.ResourceID)
		}
		items = append(items, r)
	}
	return items, rows.Err()
}

func (p *Postgres) GetPublicKnowledgeOG(ctx context.Context, resourceID string) (domain.CreativeResource, domain.CreativeResourceImage, error) {
	var r domain.CreativeResource
	var img domain.CreativeResourceImage
	err := p.db.QueryRowContext(ctx,
		`SELECT resource_id, title, subject_category, prompt, source_url, source_author, analysis_summary, image_mime, image_data, image_sha256
		 FROM control_creative_resource
		 WHERE resource_id=$1 AND media_type='knowledge' AND status='active'`,
		resourceID,
	).Scan(
		&r.ResourceID, &r.Title, &r.SubjectCategory, &r.Prompt, &r.SourceURL, &r.SourceAuthor, &r.AnalysisSummary,
		&img.Mime, &img.Data, &img.SHA256,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.CreativeResource{}, domain.CreativeResourceImage{}, domain.NewError(404, "resource_not_found", "知识库条目不存在")
	}
	if err != nil {
		return domain.CreativeResource{}, domain.CreativeResourceImage{}, fmt.Errorf("get public knowledge og: %w", err)
	}
	r.MediaType = "knowledge"
	return r, img, nil
}

func (p *Postgres) GetCreativeResource(ctx context.Context, orgID, resourceID string) (domain.CreativeResource, error) {
	item, err := scanCreativeResource(p.db.QueryRowContext(ctx,
		`SELECT `+creativeResourceCols+` FROM control_creative_resource
		 WHERE resource_id=$1 AND (organization_id=$2 OR organization_id='verdantflare-team' OR $2='org_verdantflare' OR (organization_id='org_verdantflare' AND audience='hub_members')) AND status='active'`,
		resourceID, orgID))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.CreativeResource{}, domain.NewError(404, "resource_not_found", "创意素材不存在")
	}
	if err != nil {
		return domain.CreativeResource{}, fmt.Errorf("get creative resource: %w", err)
	}
	children, err := p.loadItems(ctx, item)
	if err != nil {
		return domain.CreativeResource{}, fmt.Errorf("load creative resource items: %w", err)
	}
	item.CanEdit = item.OrganizationID == orgID && item.OrganizationID != domain.AssetOfficialOrganization && item.OrganizationID != "verdantflare-team"
	item.Items = children
	item.ItemCount = len(children)
	return item, nil
}

func (p *Postgres) GetCreativeResourceImageMeta(ctx context.Context, orgID, resourceID string) (domain.CreativeResourceImage, error) {
	var img domain.CreativeResourceImage
	err := p.db.QueryRowContext(ctx,
		`SELECT image_mime, image_sha256 FROM control_creative_resource
		 WHERE resource_id=$1 AND (organization_id=$2 OR organization_id='verdantflare-team' OR $2='org_verdantflare' OR (organization_id='org_verdantflare' AND audience='hub_members')) AND status='active'`,
		resourceID, orgID).Scan(&img.Mime, &img.SHA256)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.CreativeResourceImage{}, domain.NewError(404, "resource_not_found", "创意素材图片不存在")
	}
	if err != nil {
		return domain.CreativeResourceImage{}, fmt.Errorf("get creative resource image meta: %w", err)
	}
	if img.SHA256 == "" {
		return img, domain.NewError(404, "resource_image_not_found", "作品没有封面图片")
	}
	return img, nil
}

func (p *Postgres) GetCreativeResourceVideoMeta(ctx context.Context, orgID, resourceID string) (domain.CreativeResourceImage, error) {
	var vid domain.CreativeResourceImage
	err := p.db.QueryRowContext(ctx,
		`SELECT video_mime, video_sha256 FROM control_creative_resource
		 WHERE resource_id=$1 AND (organization_id=$2 OR organization_id='verdantflare-team' OR $2='org_verdantflare' OR (organization_id='org_verdantflare' AND audience='hub_members')) AND status='active'
		   AND video_sha256<>''`,
		resourceID, orgID).Scan(&vid.Mime, &vid.SHA256)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.CreativeResourceImage{}, domain.NewError(404, "video_not_found", "创意素材视频不存在")
	}
	if err != nil {
		return domain.CreativeResourceImage{}, fmt.Errorf("get creative resource video meta: %w", err)
	}
	if vid.Mime == "" {
		vid.Mime = "video/mp4"
	}
	return vid, nil
}

func (p *Postgres) GetCreativeResourceItemImageMeta(ctx context.Context, orgID, resourceID, itemID string) (domain.CreativeResourceImage, error) {
	if itemID == "base" {
		return p.GetCreativeResourceImageMeta(ctx, orgID, resourceID)
	}
	var img domain.CreativeResourceImage
	err := p.db.QueryRowContext(ctx,
		`SELECT i.image_mime, i.image_sha256
		 FROM control_creative_resource_item i
		 JOIN control_creative_resource r ON r.resource_id = i.resource_id
		 WHERE i.resource_id=$1 AND i.item_id=$2 AND i.removed_at IS NULL AND (i.media_role='image_item' OR i.item_id=r.cover_item_id)
		   AND (r.organization_id=$3 OR r.organization_id='verdantflare-team' OR $3='org_verdantflare' OR (r.organization_id='org_verdantflare' AND r.audience='hub_members')) AND r.status='active'`,
		resourceID, itemID, orgID).Scan(&img.Mime, &img.SHA256)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.CreativeResourceImage{}, domain.NewError(404, "resource_item_not_found", "素材图片项不存在")
	}
	if err != nil {
		return domain.CreativeResourceImage{}, fmt.Errorf("get creative resource item image meta: %w", err)
	}
	return img, nil
}

func (p *Postgres) GetCreativeResourceImage(ctx context.Context, orgID, resourceID string) (domain.CreativeResourceImage, error) {
	var img domain.CreativeResourceImage
	err := p.db.QueryRowContext(ctx,
		`SELECT image_mime, COALESCE((SELECT image_data FROM control_creative_resource_item WHERE item_id=cover_item_id AND resource_id=control_creative_resource.resource_id),image_data), image_sha256 FROM control_creative_resource
		 WHERE resource_id=$1 AND (organization_id=$2 OR organization_id='verdantflare-team' OR $2='org_verdantflare' OR (organization_id='org_verdantflare' AND audience='hub_members')) AND status='active'`,
		resourceID, orgID).Scan(&img.Mime, &img.Data, &img.SHA256)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.CreativeResourceImage{}, domain.NewError(404, "resource_not_found", "创意素材图片不存在")
	}
	if err != nil {
		return domain.CreativeResourceImage{}, fmt.Errorf("get creative resource image: %w", err)
	}
	if len(img.Data) == 0 {
		return img, domain.NewError(404, "resource_image_not_found", "作品没有封面图片")
	}
	return img, nil
}

func (p *Postgres) GetCreativeResourceVideo(ctx context.Context, orgID, resourceID string) (domain.CreativeResourceImage, error) {
	var vid domain.CreativeResourceImage
	err := p.db.QueryRowContext(ctx,
		`SELECT video_mime, COALESCE((SELECT image_data FROM control_creative_resource_item WHERE item_id=video_item_id AND resource_id=control_creative_resource.resource_id),video_data), video_sha256 FROM control_creative_resource
		 WHERE resource_id=$1 AND (organization_id=$2 OR organization_id='verdantflare-team' OR $2='org_verdantflare' OR (organization_id='org_verdantflare' AND audience='hub_members')) AND status='active'
		   AND (video_item_id<>'' OR (video_data IS NOT NULL AND octet_length(video_data)>0))`,
		resourceID, orgID).Scan(&vid.Mime, &vid.Data, &vid.SHA256)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.CreativeResourceImage{}, domain.NewError(404, "video_not_found", "创意素材视频不存在")
	}
	if err != nil {
		return domain.CreativeResourceImage{}, fmt.Errorf("get creative resource video: %w", err)
	}
	if vid.Mime == "" {
		vid.Mime = "video/mp4"
	}
	return vid, nil
}

func (p *Postgres) GetCreativeResourceItemImage(ctx context.Context, orgID, resourceID, itemID string) (domain.CreativeResourceImage, error) {
	if itemID == "base" {
		return p.GetCreativeResourceImage(ctx, orgID, resourceID)
	}
	var img domain.CreativeResourceImage
	err := p.db.QueryRowContext(ctx,
		`SELECT i.image_mime, i.image_data, i.image_sha256
		 FROM control_creative_resource_item i
		 JOIN control_creative_resource r ON r.resource_id = i.resource_id
		 WHERE i.resource_id=$1 AND i.item_id=$2 AND i.removed_at IS NULL AND (i.media_role='image_item' OR i.item_id=r.cover_item_id)
		   AND (r.organization_id=$3 OR r.organization_id='verdantflare-team' OR $3='org_verdantflare' OR (r.organization_id='org_verdantflare' AND r.audience='hub_members')) AND r.status='active'`,
		resourceID, itemID, orgID).Scan(&img.Mime, &img.Data, &img.SHA256)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.CreativeResourceImage{}, domain.NewError(404, "resource_item_not_found", "素材图片项不存在")
	}
	if err != nil {
		return domain.CreativeResourceImage{}, fmt.Errorf("get creative resource item image: %w", err)
	}
	return img, nil
}

func (p *Postgres) SetCreativeResourceCover(ctx context.Context, orgID, resourceID, itemID string) (domain.CreativeResource, error) {
	if resourceID == "" || itemID == "" {
		return domain.CreativeResource{}, domain.NewError(400, "invalid_cover", "缺少作品或子图编号")
	}
	res, err := p.GetCreativeResource(ctx, orgID, resourceID)
	if err != nil {
		return domain.CreativeResource{}, err
	}
	if itemID == "base" {
		return res, nil
	}
	var mime, sha, resolution string
	var data []byte
	err = p.db.QueryRowContext(ctx,
		`SELECT image_mime, image_data, image_sha256, resolution
		 FROM control_creative_resource_item
		 WHERE resource_id=$1 AND item_id=$2 AND removed_at IS NULL AND media_role='image_item'`, resourceID, itemID,
	).Scan(&mime, &data, &sha, &resolution)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.CreativeResource{}, domain.NewError(404, "resource_item_not_found", "指定的子图不存在")
	}
	if err != nil {
		return domain.CreativeResource{}, fmt.Errorf("load cover item: %w", err)
	}
	if _, err := p.db.ExecContext(ctx,
		`UPDATE control_creative_resource
		 SET image_mime=$2, image_data=$3, image_sha256=$4, cover_item_id=$6,
		     resolution=COALESCE(NULLIF($5, ''), resolution),
		     revision=revision+1, updated_at=NOW()
		 WHERE resource_id=$1`,
		resourceID, mime, data, sha, resolution, itemID,
	); err != nil {
		return domain.CreativeResource{}, fmt.Errorf("update cover: %w", err)
	}
	return p.GetCreativeResource(ctx, orgID, resourceID)
}

func (p *Postgres) UpdateCreativeResource(ctx context.Context, orgID, resourceID, title, prompt, subjectCategory string) (domain.CreativeResource, error) {
	if resourceID == "" {
		return domain.CreativeResource{}, domain.NewError(400, "invalid_resource", "缺少作品编号")
	}
	if _, err := p.GetCreativeResource(ctx, orgID, resourceID); err != nil {
		return domain.CreativeResource{}, err
	}
	t := strings.TrimSpace(title)
	pr := strings.TrimSpace(prompt)
	sc := strings.TrimSpace(subjectCategory)
	if sc != "" && !isValidSubjectCategory(sc) {
		return domain.CreativeResource{}, domain.NewError(400, "invalid_subject_category", "分类无效")
	}
	if _, err := p.db.ExecContext(ctx,
		`UPDATE control_creative_resource
		 SET title=COALESCE(NULLIF($2, ''), title),
		     prompt=COALESCE(NULLIF($3, ''), prompt),
		     subject_category=COALESCE(NULLIF($4, ''), subject_category),
		     revision=revision+1, updated_at=NOW()
		 WHERE resource_id=$1`,
		resourceID, t, pr, sc,
	); err != nil {
		return domain.CreativeResource{}, fmt.Errorf("update creative resource: %w", err)
	}
	return p.GetCreativeResource(ctx, orgID, resourceID)
}

func (p *Postgres) DeleteCreativeResourceItem(ctx context.Context, orgID, resourceID, itemID string) (domain.CreativeResource, bool, error) {
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.CreativeResource{}, false, err
	}
	defer tx.Rollback()
	r, err := scanCreativeResource(tx.QueryRowContext(ctx, `SELECT `+creativeResourceCols+` FROM control_creative_resource WHERE resource_id=$1 AND (organization_id=$2 OR organization_id='verdantflare-team' OR $2='org_verdantflare') FOR UPDATE`, resourceID, orgID))
	if errors.Is(err, sql.ErrNoRows) {
		return r, false, domain.NewError(404, "resource_not_found", "作品不存在")
	}
	if err != nil {
		return r, false, err
	}
	items, err := loadCreativeItems(ctx, tx, r)
	if err != nil {
		return r, false, err
	}
	found := itemID == "base" && len(items) == 1 && items[0].ItemID == "base"
	for _, it := range items {
		if it.ItemID == itemID {
			found = true
		}
	}
	if !found {
		return r, false, domain.NewError(404, "resource_item_not_found", "图片项不存在")
	}
	// Logical removal preserves immutable bytes and published snapshots.
	if itemID != "base" {
		_, err = tx.ExecContext(ctx, `UPDATE control_creative_resource_item SET removed_at=NOW() WHERE resource_id=$1 AND item_id=$2 AND media_role<>'video'`, resourceID, itemID)
		if err != nil {
			return r, false, err
		}
	}
	withdrawn := len(items) <= 1 || itemID == "base"
	if withdrawn {
		r.Status = "withdrawn"
	} else {
		var next domain.CreativeResourceItem
		err = tx.QueryRowContext(ctx, `SELECT item_id,image_mime,image_sha256,model_name,engine,aspect_ratio,resolution FROM control_creative_resource_item WHERE resource_id=$1 AND removed_at IS NULL AND (media_role='image_item' OR item_id=$2) ORDER BY CASE WHEN item_id=$2 THEN 0 ELSE 1 END,sort_order,created_at LIMIT 1`, resourceID, r.CoverItemID).Scan(&next.ItemID, &next.ImageMime, &next.ImageSHA256, &next.ModelName, &next.Engine, &next.AspectRatio, &next.Resolution)
		if errors.Is(err, sql.ErrNoRows) {
			r.Status = "withdrawn"
			withdrawn = true
		} else if err != nil {
			return r, false, err
		} else {
			r.CoverItemID = next.ItemID
			r.ImageMime = next.ImageMime
			r.ImageSHA256 = next.ImageSHA256
			if next.ModelName != "" {
				r.ModelName = next.ModelName
			}
			if next.Engine != "" {
				r.Engine = next.Engine
			}
			if next.AspectRatio != "" {
				r.AspectRatio = next.AspectRatio
			}
			if next.Resolution != "" {
				r.Resolution = next.Resolution
			}
			if len(items) <= 2 {
				r.PostKind = "single"
			}
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE control_creative_resource SET status=$2,cover_item_id=$3,image_mime=$4,image_sha256=$5,model_name=$6,engine=$7,aspect_ratio=$8,resolution=$9,post_kind=$10,revision=revision+1,updated_at=NOW() WHERE resource_id=$1`, resourceID, r.Status, r.CoverItemID, r.ImageMime, r.ImageSHA256, r.ModelName, r.Engine, r.AspectRatio, r.Resolution, r.PostKind)
	if err != nil {
		return r, false, err
	}
	r, err = scanCreativeResource(tx.QueryRowContext(ctx, `SELECT `+creativeResourceCols+` FROM control_creative_resource WHERE resource_id=$1`, resourceID))
	if err != nil {
		return r, false, err
	}
	r.Items, err = loadCreativeItems(ctx, tx, r)
	if err != nil {
		return r, false, err
	}
	r.ItemCount = len(r.Items)
	r.CanEdit = r.OrganizationID == orgID && orgID != domain.AssetOfficialOrganization && orgID != "verdantflare-team"
	if r.Status == "active" && r.CurrentPublicationID != "" {
		current, e := readAsset(ctx, tx, resourceID, false)
		if e != nil {
			return r, false, e
		}
		current.Items = r.Items
		current.ItemCount = r.ItemCount
		current.CurrentPublicationID = assetID("pub")
		current.DrivePath = ""
		current.OwnerSubject = ""
		current.Media, e = assetMediaInventory(ctx, tx, current)
		if e != nil {
			return r, false, e
		}
		snapshot, e := json.Marshal(current)
		if e != nil {
			return r, false, e
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO control_creative_publication(publication_id,resource_id,revision,snapshot) VALUES($1,$2,$3,$4)`, current.CurrentPublicationID, resourceID, current.Revision, snapshot)
		if err != nil {
			return r, false, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE control_creative_resource SET current_publication_id=$2 WHERE resource_id=$1`, resourceID, current.CurrentPublicationID)
		if err != nil {
			return r, false, err
		}
		r.CurrentPublicationID = current.CurrentPublicationID
	}
	if err = tx.Commit(); err != nil {
		return r, false, err
	}
	return r, withdrawn, nil
}

func (p *Postgres) WithdrawCreativeResource(ctx context.Context, orgID, resourceID string) (domain.CreativeResource, error) {
	item, err := scanCreativeResource(p.db.QueryRowContext(ctx,
		`UPDATE control_creative_resource SET status='withdrawn', revision=revision+1, updated_at=NOW()
		 WHERE resource_id=$1 AND (organization_id=$2 OR organization_id='verdantflare-team' OR $2='org_verdantflare')
		 RETURNING `+creativeResourceCols,
		resourceID, orgID))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.CreativeResource{}, domain.NewError(404, "resource_not_found", "创意素材不存在")
	}
	if err != nil {
		return domain.CreativeResource{}, fmt.Errorf("withdraw creative resource: %w", err)
	}
	return item, nil
}

// Memory fallback for unit tests
func (m *Memory) CreateCreativeResource(_ context.Context, r domain.CreativeResource, _ []byte) (domain.CreativeResource, error) {
	now := time.Now().UTC()
	r.CreatedAt = now
	r.UpdatedAt = now
	r.Revision = 1
	r.Status = "active"
	if r.ImageSHA256 != "" {
		r.ItemCount = 1
	}
	r.ImageURL = creativeResourceImageURL(r.ResourceID)
	return r, nil
}
func (m *Memory) AttachCreativeResourceVideo(_ context.Context, _, _ string, _ []byte) error {
	return nil
}
func (m *Memory) GetCreativeResourceVideo(_ context.Context, _, _ string) (domain.CreativeResourceImage, error) {
	return domain.CreativeResourceImage{}, domain.NewError(404, "video_not_found", "创意素材视频不存在")
}
func (m *Memory) AppendCreativeResourceItem(_ context.Context, resourceID, _ string, item domain.CreativeResourceItem, _ []byte) (domain.CreativeResourceItem, error) {
	item.ResourceID = resourceID
	item.CreatedAt = time.Now().UTC()
	item.ImageURL = creativeResourceItemImageURL(resourceID, item.ItemID)
	return item, nil
}
func (m *Memory) ListCreativeResources(_ context.Context, _, _, _ string) ([]domain.CreativeResource, error) {
	return []domain.CreativeResource{}, nil
}
func (m *Memory) GetCreativeResource(_ context.Context, _, _ string) (domain.CreativeResource, error) {
	return domain.CreativeResource{}, domain.NewError(404, "resource_not_found", "创意素材不存在")
}
func (m *Memory) GetPublicKnowledgeOG(_ context.Context, _ string) (domain.CreativeResource, domain.CreativeResourceImage, error) {
	return domain.CreativeResource{}, domain.CreativeResourceImage{}, domain.NewError(404, "resource_not_found", "知识库条目不存在")
}
func (m *Memory) GetCreativeResourceImage(_ context.Context, _, _ string) (domain.CreativeResourceImage, error) {
	return domain.CreativeResourceImage{}, domain.NewError(404, "resource_not_found", "创意素材图片不存在")
}
func (m *Memory) GetCreativeResourceImageMeta(_ context.Context, _, _ string) (domain.CreativeResourceImage, error) {
	return domain.CreativeResourceImage{}, domain.NewError(404, "resource_not_found", "创意素材图片不存在")
}
func (m *Memory) GetCreativeResourceVideoMeta(_ context.Context, _, _ string) (domain.CreativeResourceImage, error) {
	return domain.CreativeResourceImage{}, domain.NewError(404, "video_not_found", "创意素材视频不存在")
}
func (m *Memory) GetCreativeResourceItemImage(_ context.Context, _, _, _ string) (domain.CreativeResourceImage, error) {
	return domain.CreativeResourceImage{}, domain.NewError(404, "resource_item_not_found", "素材图片项不存在")
}
func (m *Memory) GetCreativeResourceItemImageMeta(_ context.Context, _, _, _ string) (domain.CreativeResourceImage, error) {
	return domain.CreativeResourceImage{}, domain.NewError(404, "resource_item_not_found", "素材图片项不存在")
}
func (m *Memory) SetCreativeResourceCover(_ context.Context, _, _, _ string) (domain.CreativeResource, error) {
	return domain.CreativeResource{}, domain.NewError(404, "resource_not_found", "创意素材不存在")
}
func (m *Memory) UpdateCreativeResource(_ context.Context, _, _, _, _, _ string) (domain.CreativeResource, error) {
	return domain.CreativeResource{}, domain.NewError(404, "resource_not_found", "创意素材不存在")
}
func (m *Memory) DeleteCreativeResourceItem(_ context.Context, _, _, _ string) (domain.CreativeResource, bool, error) {
	return domain.CreativeResource{}, false, domain.NewError(404, "resource_item_not_found", "素材图片项不存在")
}
func (m *Memory) WithdrawCreativeResource(_ context.Context, _, _ string) (domain.CreativeResource, error) {
	return domain.CreativeResource{}, domain.NewError(404, "resource_not_found", "创意素材不存在")
}
