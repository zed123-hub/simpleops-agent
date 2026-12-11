-- 0013 知识库按环境切割（设计见 docs/design/19-知识库按环境切割.md）。
--
-- 以前一篇文档用 environments（多选的“适用环境”，空 = 所有环境）决定哪些环境查得到它，
-- 现在每篇文档、每个目录只属于一个“库”：
--   environment = 环境 ID  → 这个环境的环境库，只有这个环境查得到；
--   environment = ''       → 项目通用库，项目的所有环境都查得到。
-- 每个库有自己的目录树和回收站。
--
-- 已有数据一次性迁移，不删除任何文档：
--   1. 故障复盘草稿 → 故障所在环境的环境库；
--   2. 只适用一个环境 → 那个环境库；
--   3. 适用多个环境 → 第一个环境保留原文档（带全部历史），其余每个环境复制一份（只复制当前版本）；
--   4. 适用所有环境（空数组）→ 项目通用库（各环境照样查得到，和以前一样）；
--   回收站里的文档按同样的规则。
-- 目录跟着文档走：文档落到哪几个库，它所在的目录（连同上级目录）就在哪几个库里各有一份；
-- 没有文档的空目录留在通用库。向量按片段内容的哈希存，复制出来的文档直接复用，不用重新计算。

ALTER TABLE kb_folders   ADD COLUMN environment text NOT NULL DEFAULT '';
ALTER TABLE kb_documents ADD COLUMN environment text NOT NULL DEFAULT '';

-- ---- 1～3. 每篇文档归到一个库 ----

UPDATE kb_documents d SET environment = i.environment
FROM incidents i
WHERE d.origin = 'incident' AND (i.kb_document_id = d.id OR d.origin_ref = 'incident:' || i.id);

UPDATE kb_documents SET environment = environments ->> 0
WHERE environment = '' AND origin <> 'incident' AND jsonb_array_length(environments) > 0;

DO $$
DECLARE
    src   kb_documents%ROWTYPE;
    env   text;
    ver   bigint;
    newid bigint;
    newv  bigint;
BEGIN
    FOR src IN SELECT * FROM kb_documents WHERE jsonb_array_length(environments) > 1 AND origin <> 'incident' ORDER BY id LOOP
        ver := coalesce(src.current_version_id, src.pending_version_id);
        FOR env IN SELECT DISTINCT e FROM jsonb_array_elements_text(src.environments) AS e WHERE e <> src.environment LOOP
            INSERT INTO kb_documents (project_id, folder_id, title, environment, services, owner, review_days,
                                      last_verified_at, status, origin, origin_ref, index_status, index_error,
                                      image_status, image_total, image_done, image_error,
                                      created_by, updated_by, created_at, updated_at, deleted_at, deleted_by)
            VALUES (src.project_id, src.folder_id, src.title, env, src.services, src.owner, src.review_days,
                    src.last_verified_at, src.status, src.origin, src.origin_ref,
                    CASE WHEN src.current_version_id IS NULL THEN 'partial' ELSE src.index_status END, '',
                    CASE WHEN src.image_status IN ('pending', 'running') THEN '' ELSE src.image_status END,
                    src.image_total, src.image_done, src.image_error,
                    src.created_by, src.updated_by, src.created_at, now(), src.deleted_at, src.deleted_by)
            RETURNING id INTO newid;
            IF ver IS NOT NULL THEN
                INSERT INTO kb_versions (document_id, version_no, content, content_hash, source_name, note, sensitive,
                                         chunk_count, created_by, created_at, file_sha256, file_kind, file_size,
                                         format, language, parsed)
                SELECT newid, 1, content, content_hash, source_name,
                       format('从文档 #%s 第 %s 版复制（知识库按环境切割，原文档适用多个环境）', src.id, version_no),
                       sensitive, chunk_count, created_by, created_at, file_sha256, file_kind, file_size,
                       format, language, parsed
                FROM kb_versions WHERE id = ver
                RETURNING id INTO newv;
                INSERT INTO kb_chunks (version_id, document_id, seq, heading, content, content_hash,
                                       start_line, end_line, search_tokens, locator)
                SELECT newv, newid, seq, heading, content, content_hash, start_line, end_line, search_tokens, locator
                FROM kb_chunks WHERE version_id = ver;
                UPDATE kb_documents SET current_version_id = newv WHERE id = newid;
            END IF;
        END LOOP;
    END LOOP;
END $$;

-- ---- 目录跟着文档走 ----
-- 先去掉旧的重名约束（不分库），复制出来的目录和原目录在不同的库里可以同名。
DROP INDEX kb_folders_name;

DO $$
DECLARE
    r       record;
    parent  bigint;
    newid   bigint;
BEGIN
    -- 每个目录要出现在哪些库里：从文档（含回收站里的）所在目录一路往上；没有文档的空目录算通用库。
    CREATE TEMP TABLE kb_folder_libs ON COMMIT DROP AS
    WITH RECURSIVE seed AS (
        SELECT folder_id, environment AS lib FROM kb_documents WHERE folder_id IS NOT NULL
        UNION
        SELECT f.id, '' FROM kb_folders f
        WHERE NOT EXISTS (SELECT 1 FROM kb_documents d WHERE d.folder_id = f.id)
          AND NOT EXISTS (SELECT 1 FROM kb_folders c WHERE c.parent_id = f.id)
    ), up AS (
        SELECT folder_id, lib FROM seed
        UNION
        SELECT f.parent_id, up.lib FROM up JOIN kb_folders f ON f.id = up.folder_id WHERE f.parent_id IS NOT NULL
    )
    SELECT DISTINCT folder_id, lib FROM up;

    -- 目录的层级（根目录下的是 0），按层级从上往下处理，保证上级目录先有了。
    CREATE TEMP TABLE kb_folder_depth ON COMMIT DROP AS
    WITH RECURSIVE t AS (
        SELECT id, 0 AS depth FROM kb_folders WHERE parent_id IS NULL
        UNION ALL
        SELECT f.id, t.depth + 1 FROM kb_folders f JOIN t ON f.parent_id = t.id
    )
    SELECT id, depth FROM t;

    -- 旧目录 → 每个库里对应的目录。原来那一行留给通用库（如果它在通用库里有文档），否则留给排在最前的环境库。
    CREATE TEMP TABLE kb_folder_map (old_id bigint, lib text, new_id bigint) ON COMMIT DROP;

    FOR r IN
        SELECT f.*, l.lib, dp.depth,
               (l.lib = min(l.lib) OVER (PARTITION BY f.id)) AS keeps_row
        FROM kb_folder_libs l
        JOIN kb_folders f ON f.id = l.folder_id
        JOIN kb_folder_depth dp ON dp.id = f.id
        ORDER BY dp.depth, f.id, l.lib
    LOOP
        parent := NULL;
        IF r.parent_id IS NOT NULL THEN
            SELECT new_id INTO parent FROM kb_folder_map WHERE old_id = r.parent_id AND lib = r.lib;
        END IF;
        IF r.keeps_row THEN
            UPDATE kb_folders SET environment = r.lib, parent_id = parent WHERE id = r.id;
            newid := r.id;
        ELSE
            INSERT INTO kb_folders (project_id, parent_id, name, environment, created_by, created_at, updated_at, deleted_at)
            VALUES (r.project_id, parent, r.name, r.lib, r.created_by, r.created_at, now(), r.deleted_at)
            RETURNING id INTO newid;
        END IF;
        INSERT INTO kb_folder_map VALUES (r.id, r.lib, newid);
    END LOOP;

    UPDATE kb_documents d SET folder_id = m.new_id
    FROM kb_folder_map m
    WHERE m.old_id = d.folder_id AND m.lib = d.environment AND m.new_id <> d.folder_id;
END $$;

-- 同一个库的同一目录下不能有重名的子目录（已删除的不算）。
CREATE UNIQUE INDEX kb_folders_name ON kb_folders (project_id, environment, coalesce(parent_id, 0), name) WHERE deleted_at IS NULL;

DROP INDEX kb_documents_folder;
CREATE INDEX kb_documents_folder ON kb_documents (project_id, environment, folder_id) WHERE deleted_at IS NULL;

-- 旧的“适用环境”已经全部换成上面的 environment（多环境的已各复制一份），不再保留。
ALTER TABLE kb_documents DROP COLUMN environments;
