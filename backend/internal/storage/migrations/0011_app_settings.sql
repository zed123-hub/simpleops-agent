-- 0011 全局运行设置：管理员在“设定 › 并发与重试”里改的值，按名字存一行 JSON。
-- 现在只有一行 name='runtime'：同时回答上限、模型限流时自动重试几次。
-- 没有这一行时用 config.yaml 里的值（agent.max_concurrent_turns）和程序默认值。
CREATE TABLE app_settings (
    name       TEXT PRIMARY KEY,
    value      JSONB NOT NULL,
    updated_by TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
