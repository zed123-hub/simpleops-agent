-- 0010 去掉 0009 加的 kb_documents.source_path。
-- 用户的意见：不需要记原件在运维电脑上的路径，只要知道文档在知识库里的位置（以知识库为根的相对路径，
-- 例如 /运维手册/数据库/主库切换.docx）。这个路径由文档所在的目录和文件名算出来，文档移动后自动跟着变，不用另存。
ALTER TABLE kb_documents DROP COLUMN IF EXISTS source_path;
