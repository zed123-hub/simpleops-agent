-- 0030 任务自己选通知方式 + 网页提醒（docs/design/30-任务通知与网页提醒.md）。
--
-- 以前：任务结果和故障通知一样，按环境的通知规则发（规则里勾“任务结果”）。
-- 现在：“设定 › 通知”里只配置通知方式（渠道），配好不代表会发；每个任务在自己的编辑页里勾选用哪些通知方式，
-- 没勾就不发。故障的通知仍按环境的通知规则发，两边分开管。

-- 1. 内置渠道“网页提醒”（kind = inbox）：消息存在 SimpleOps 自己的库里，网页侧栏的铃铛显示未读数，
--    像聊天软件一样点开就算已读。不往外发，没有地址和密码；不能删除、不能再建第二个，可以停用、改名。
--    任务里可以勾它，环境的通知规则里也可以选它（故障消息也进铃铛）。
--    已经有人建了叫“网页提醒”的渠道时（名字不能重复），内置的叫“网页提醒（内置）”。
INSERT INTO notify_channels (name, kind, enabled, created_by, updated_by)
SELECT CASE WHEN EXISTS (SELECT 1 FROM notify_channels WHERE lower(name) = '网页提醒') THEN '网页提醒（内置）' ELSE '网页提醒' END,
       'inbox', TRUE, '系统', '系统';
CREATE UNIQUE INDEX notify_channels_inbox ON notify_channels (kind) WHERE kind = 'inbox';

-- 2. 任务的通知方式：JSON 数组，例如 [{"channel_id": 1, "recipients": []}, {"channel_id": 3, "recipients": ["a@example.com"]}]，
--    recipients 只有邮件渠道用。notify_mode（每次 / 只在异常时 / 不通知）仍然决定“什么时候”发，这一列决定“发到哪里”。
ALTER TABLE tasks ADD COLUMN notify_targets JSONB NOT NULL DEFAULT '[]';

-- 3. 已有的任务：照旧发，再加网页提醒（用户 12-20 选定）。
--    每个普通任务勾上它所在环境原来的通知规则里“任务结果”发到的渠道（只算启用的规则；同一渠道出现在几条规则里，
--    收件人合并），最后加上网页提醒。内置的“新故障自动调查”不动（它的通知就是故障通知，仍按环境规则发）；
--    设成“不通知”的任务也不勾（以后改成要通知时，在编辑页里勾）。
WITH old_rules AS (
    SELECT r.project_id, r.environment, r.channel_id, min(r.position) AS pos,
           COALESCE(jsonb_agg(DISTINCT x.v) FILTER (WHERE x.v IS NOT NULL), '[]'::jsonb) AS recipients
    FROM notify_rules r
    LEFT JOIN LATERAL jsonb_array_elements_text(r.recipients) AS x(v) ON TRUE
    WHERE r.enabled AND r.events ? 'task_result'
    GROUP BY r.project_id, r.environment, r.channel_id
), per_env AS (
    SELECT project_id, environment,
           jsonb_agg(jsonb_build_object('channel_id', channel_id, 'recipients', recipients) ORDER BY pos, channel_id) AS targets
    FROM old_rules
    GROUP BY project_id, environment
)
UPDATE tasks t
SET notify_targets =
        COALESCE((SELECT p.targets FROM per_env p WHERE p.project_id = t.project_id AND p.environment = t.environment), '[]'::jsonb)
        || jsonb_build_array(jsonb_build_object('channel_id', (SELECT id FROM notify_channels WHERE kind = 'inbox'), 'recipients', '[]'::jsonb))
WHERE t.builtin = '' AND t.notify_mode <> 'none';

-- 4. 环境的通知规则不再有“任务结果”这个事件：从规则里去掉；去掉后一个事件都不剩的规则删掉。
UPDATE notify_rules SET events = events - 'task_result' WHERE events ? 'task_result';
DELETE FROM notify_rules WHERE events = '[]'::jsonb;

-- 5. 网页提醒的消息。所有登录的账号都能看到（一套 SimpleOps 管一个项目），每个人有自己的已读状态。存 90 天。
CREATE TABLE inbox_messages (
    id          BIGSERIAL PRIMARY KEY,
    project_id  TEXT        NOT NULL DEFAULT '',     -- 哪个环境的消息（测试消息为空）
    environment TEXT        NOT NULL DEFAULT '',
    event       TEXT        NOT NULL,                -- task_result 任务结果 / incident_new 新故障 / investigated 调查完成 / resolved 已解决 / test 测试消息
    level       TEXT        NOT NULL DEFAULT 'info', -- critical / warning / info / resolved，决定颜色
    title       TEXT        NOT NULL,
    summary     TEXT        NOT NULL DEFAULT '',     -- 正文开头一段（最多 400 字），完整内容点开页面看
    route       TEXT        NOT NULL DEFAULT '',     -- 点开去哪：站内地址，例如 #/tasks/3/runs/8、#/incidents/12（不带域名）
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX inbox_messages_created ON inbox_messages (created_at);

-- 6. 每个人的已读状态，分两部分：
--    inbox_cursors：读到哪一条（这条和更早的都算已读）。“全部标为已读”只改这一行。
--                   第一次打开网页时从一天前开始算：新账号不会一上来就看到一堆旧的未读，最近一天的照样提醒。
--    inbox_reads：  “读到哪”之后单条点开过的。
CREATE TABLE inbox_cursors (
    user_name    TEXT PRIMARY KEY,
    read_through BIGINT      NOT NULL DEFAULT 0,
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE inbox_reads (
    user_name  TEXT        NOT NULL,
    message_id BIGINT      NOT NULL REFERENCES inbox_messages (id) ON DELETE CASCADE,
    read_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_name, message_id)
);
