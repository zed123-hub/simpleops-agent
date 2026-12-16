-- 0020 知识库 Git 同步（知识库更新策略，docs/design/26-知识库更新策略.md）。
--
-- 这一版改的是知识库的表。知识库在 v1.0.0 分离成独立的知识库平台，表在它自己的数据库里
-- （internal/kbstore/migrations），Agent 这边留一个空脚本占住版本号。
SELECT 1;
