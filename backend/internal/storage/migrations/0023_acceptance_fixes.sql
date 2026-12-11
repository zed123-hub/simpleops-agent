-- 0023 对话图片发送时才识别、开发资料按类别管理。
--
-- 对话里的图片发送时才识别：粘贴、上传时只存原图，点发送才交给图片理解模型，
-- 识别结果按上传时选的敏感信息处理方式打码，所以要把这个选择记下来（keep 保留原文，其他打码）。
ALTER TABLE chat_attachments ADD COLUMN sensitive_mode TEXT NOT NULL DEFAULT '';

-- 开发资料按类别管理（docs/design/27 第 2 节）：开发资料分两层——
--   类别文件夹放项目的现状（知识库里 开发资料/01-概要设计/网络概要设计 这样一篇一篇，每次改动出新版本）；
--   开发单只记一次改动（需求、审阅过程、改了哪几篇），定稿后合并进对应的类别文档。
-- dev_layouts 是每个项目的类别结构（根文件夹名、放在哪个库、类别的名字和顺序），没保存过时用默认的三类。
CREATE TABLE dev_layouts (
    project_id  text PRIMARY KEY,
    root        text NOT NULL DEFAULT '开发资料',      -- 知识库里放开发资料的根文件夹
    library     text NOT NULL DEFAULT 'environment',  -- environment：各环境的环境库 / common：项目通用库
    categories  text NOT NULL DEFAULT '[]',           -- 类别（JSON 数组）：[{"id","name","kind"}]，顺序就是显示顺序
    updated_by  text NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);

-- 每个阶段合并到哪一篇开发资料：类别（dev_layouts 里类别的 id）+ 已有文档（target_doc_id）或新文档的标题（target_name）。
-- target_base_version 是起草时读到的那篇文档的版本号：合并时文档已经有更新的版本，说明起草后有人改过，要先确认。
-- 旧的开发单（以前）category 为空：照旧更新 kb_document_id 那篇，没有就放在根文件夹里。
ALTER TABLE dev_stages ADD COLUMN category TEXT NOT NULL DEFAULT '';
ALTER TABLE dev_stages ADD COLUMN target_doc_id BIGINT;
ALTER TABLE dev_stages ADD COLUMN target_name TEXT NOT NULL DEFAULT '';
ALTER TABLE dev_stages ADD COLUMN target_base_version INT NOT NULL DEFAULT 0;
