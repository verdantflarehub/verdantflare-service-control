BEGIN;

-- The skills repository renamed verdantflare-music-mv to
-- verdantflare-director-mv and merged verdantflare-character-face into
-- verdantflare-crew-character. Selected releases are matched to catalog records
-- by skill ID, so move each record and its audit to the new ID. Control runs the
-- same statement at startup before seeding.
DO $$
DECLARE
    r RECORD;
BEGIN
    FOR r IN SELECT * FROM (VALUES
        ('verdantflare-music-mv', 'verdantflare-director-mv', 'MV 导演', '以已批准母带为时间线，统筹 MV 视觉、派单、审片与成片装配。', '视频创作'),
        ('verdantflare-character-face', 'verdantflare-crew-character', '角色设计', '角色多视图、定妆档案、锁脸参考与局部修复。', '角色制作')
    ) AS renames(old_id, new_id, name, summary, category) LOOP
        IF EXISTS (SELECT 1 FROM control_skill_catalog_entry WHERE entry_id = r.old_id)
           AND NOT EXISTS (SELECT 1 FROM control_skill_catalog_entry WHERE entry_id = r.new_id) THEN
            UPDATE control_skill_catalog_entry SET entry_id = r.new_id, updated_at = NOW() WHERE entry_id = r.old_id;
            UPDATE control_skill_catalog_audit SET entry_id = r.new_id WHERE entry_id = r.old_id;
            UPDATE control_skill_catalog_entry
               SET name = r.name, summary = r.summary, description = r.summary, category = r.category,
                   revision = revision + 1, updated_at = NOW()
             WHERE entry_id = r.new_id AND sample AND revision = 1;
            IF FOUND THEN
                INSERT INTO control_skill_catalog_audit (entry_id, action, actor_subject, organization_id, revision)
                VALUES (r.new_id, 'update', 'system:skill-id-alignment', '', 2);
            END IF;
        END IF;
    END LOOP;
END $$;

COMMIT;
