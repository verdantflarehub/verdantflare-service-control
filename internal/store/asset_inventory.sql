-- Read-only pre/post migration inventory. No media bytes or personal fields leave PostgreSQL.
BEGIN READ ONLY;
SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema='public' AND table_name='control_creative_resource' AND column_name='cover_item_id') AS asset_pointers \gset
\if :asset_pointers
WITH source AS (
 SELECT r.resource_id,r.organization_id,r.media_type,r.status,r.revision,r.updated_at,r.image_sha256,r.video_sha256,
 COALESCE(ci.image_data,r.image_data) AS image_data,COALESCE(vi.image_data,r.video_data) AS video_data
 FROM control_creative_resource r
 LEFT JOIN control_creative_resource_item ci ON ci.resource_id=r.resource_id AND ci.item_id=r.cover_item_id
 LEFT JOIN control_creative_resource_item vi ON vi.resource_id=r.resource_id AND vi.item_id=r.video_item_id
),
\else
WITH source AS (
 SELECT resource_id,organization_id,media_type,status,revision,updated_at,image_sha256,video_sha256,image_data,video_data FROM control_creative_resource
),
\endif
resources AS (
 SELECT resource_id,organization_id,media_type,status,revision,updated_at,image_sha256,video_sha256,
 COALESCE(octet_length(image_data),0) AS cover_bytes,
 COALESCE(octet_length(video_data),0) AS video_bytes,
 CASE WHEN COALESCE(octet_length(image_data),0)=0 THEN image_sha256='' ELSE encode(sha256(image_data),'hex')=image_sha256 END AS cover_digest_matches,
 CASE WHEN COALESCE(octet_length(video_data),0)=0 THEN video_sha256='' ELSE encode(sha256(video_data),'hex')=video_sha256 END AS video_digest_matches
 FROM source
), items AS (
 SELECT item_id,resource_id,image_sha256,octet_length(image_data) AS size_bytes,
 encode(sha256(image_data),'hex')=image_sha256 AS digest_matches FROM control_creative_resource_item
)
SELECT jsonb_build_object(
 'resources',(SELECT COALESCE(jsonb_agg(to_jsonb(r) ORDER BY resource_id),'[]'::jsonb) FROM resources r),
 'items',(SELECT COALESCE(jsonb_agg(to_jsonb(i) ORDER BY resource_id,item_id),'[]'::jsonb) FROM items i),
 'databaseBytes',pg_database_size(current_database()),
 'resourceTableBytes',pg_total_relation_size('control_creative_resource'),
 'itemTableBytes',pg_total_relation_size('control_creative_resource_item'));
ROLLBACK;
