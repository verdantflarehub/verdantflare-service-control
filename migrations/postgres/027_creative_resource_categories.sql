BEGIN;

ALTER TABLE control_creative_resource
    DROP CONSTRAINT IF EXISTS control_creative_resource_subject_category_check;
ALTER TABLE control_creative_resource
    ADD CONSTRAINT control_creative_resource_subject_category_check
        CHECK (subject_category IN (
            'beauty', 'handsome', 'animal', 'white_model',
            'wuxia', 'action', 'scifi_fantasy', 'dance', 'drama',
            'skill_oss', 'director_craft', 'workflow_guide', 'industry_model', 'prompt_library'
        ));

COMMIT;
