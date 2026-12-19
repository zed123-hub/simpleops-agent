-- 0027 内置任务“故障调查”的 token 上限从 80000 调到 300000（rc.8）。
--
-- 每次调用模型都要带上系统提示、所有工具说明（接了几个 MCP 就有几十个工具）和前面查到的结果，
-- 一次就要 2 万 token 上下，8 万只够查 3～4 步就到顶。新装的默认值已经改成 30 万（config.DefaultMaxTokens）。
-- 这里只改还是旧默认值 80000 的：在网页“任务 › 故障调查”里改过上限的，按改过的值不动。
-- 本地模型不受这个上限管（不限 token），只有按 token 收钱的外部模型才按它停下。
UPDATE tasks SET max_tokens = 300000 WHERE builtin = 'investigation' AND max_tokens = 80000;
