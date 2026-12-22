-- 0029 按需带工具说明：自动学会挑工具（docs/design/29-按需带工具说明.md，rc.12）。
--
-- 接的 MCP 工具多时，每次调用模型只带一部分工具的完整说明，其余列成目录、要用时再加载。开头带哪些，
-- 靠这张表“用出来”：每次回答结束，记下这类问题调用了哪些 MCP 工具、答复引用了哪些工具的结果；
-- 下次同类问题一开头就带上引用得多的工具。不用任何人写配置，用得越多越准。
--
-- “这类问题”（key）：
--   alert:<告警名>   故障自动调查（一条故障下有几个告警名就各记一份）
--   task:<任务 ID>   任务的每次运行
--   *               这个环境里的全部回答（没有同类记录时的兜底，网页对话也只用它）
--
-- score 是衰减后的分数：每被答复引用一次加 1，按 30 天减半衰减（存的是 updated_at 那一刻的值，读的时候再按经过的时间折算）；
-- 开头带上了、却一次都没调用，乘 0.7。只记工具名和次数，不记查询参数和结果。
CREATE TABLE tool_habits (
    id           BIGSERIAL PRIMARY KEY,
    project_id   TEXT NOT NULL,
    environment  TEXT NOT NULL,
    key          TEXT NOT NULL,                 -- 见上面
    tool         TEXT NOT NULL,                 -- 交给模型的工具名，例如 mcp_k8s__pods_get
    score        DOUBLE PRECISION NOT NULL DEFAULT 0,
    cited        INTEGER NOT NULL DEFAULT 0,    -- 答复引用过几次（累计，不衰减，给人看）
    calls        INTEGER NOT NULL DEFAULT 0,    -- 调用过几次（累计）
    cited_at     TIMESTAMPTZ,                   -- 最近一次被引用
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX tool_habits_scope_key_tool ON tool_habits (project_id, environment, key, tool);
