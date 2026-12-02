BEGIN;

ALTER TABLE control_creative_resource
    DROP CONSTRAINT IF EXISTS control_creative_resource_category_check;
ALTER TABLE control_creative_resource
    ADD CONSTRAINT control_creative_resource_category_check
        CHECK (category IN ('image', 'video', 'knowledge', 'outfit', 'pose', 'motion_transfer'));

ALTER TABLE control_creative_resource
    DROP CONSTRAINT IF EXISTS control_creative_resource_media_type_check;
ALTER TABLE control_creative_resource
    ADD CONSTRAINT control_creative_resource_media_type_check
        CHECK (media_type IN ('image', 'video', 'knowledge'));

ALTER TABLE control_creative_resource
    DROP CONSTRAINT IF EXISTS control_creative_resource_subject_category_check;
ALTER TABLE control_creative_resource
    ADD CONSTRAINT control_creative_resource_subject_category_check
        CHECK (subject_category IN ('beauty', 'handsome', 'animal', 'white_model', 'skill_oss', 'director_craft', 'workflow_guide', 'industry_model'));

COMMIT;
