-- 0003 知识库。
--
-- 知识库在 v1.0.0 分离成独立的知识库平台（simpleops-knowledge），它的表在知识库平台自己的数据库里
-- （internal/kbstore/migrations），Agent 的数据库里不再有任何知识库的表，也不需要 pgvector。
-- 这里只留 Agent 自己记的一列：

-- 故障解决后发布到 SimpleOps 知识库的复盘文档编号（知识库平台里的编号，为空表示没发布过）。
ALTER TABLE incidents ADD COLUMN kb_document_id bigint;
