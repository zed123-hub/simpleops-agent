-- 0013 知识库按环境切割（设计见 docs/design/19-知识库按环境切割.md）。
--
-- 这一版改的是知识库的表。知识库在 v1.0.0 分离成独立的知识库平台，表在它自己的数据库里
-- （internal/kbstore/migrations），Agent 这边留一个空脚本占住版本号。
SELECT 1;
