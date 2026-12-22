-- 0033 个人记忆（docs/design/32-个人记忆.md）。
--
-- 会话记忆（摘要 + 最近原话，0007）只在一个会话里有效。个人记忆是 Agent 跨会话记下的“关于这位用户的事”：
-- 他的偏好、他纠正过的地方、他告诉过的情况、他的习惯。作用是让回答更合他的习惯，不是项目事实的来源：
-- 项目事实以知识库和现查为准，记忆里关于系统的说法只是他说过的线索。
--
-- 每个人的记忆互相隔离（用户 12-21 定）：owner_id 是这条记忆属于谁，只在他提问时用、只有他能改，
-- 免得有人给 Agent 灌错误的东西影响别人。没有全队共用的一层，所以 owner_id 必填。
-- 故障调查、任务、自动调查这些全队共看或没人看着的会话不用也不写个人记忆。
--
-- 怎么写进去：
--   他点答复下面的“纠正”、在对话里说“记住……”：立刻生效（status=active），权重最高；
--   Agent 用“记一笔”工具自己记的：先进候选（status=candidate），每晚由记忆整理员决定留不留；
--   记忆整理员每晚读他当天的材料（他的纠正、候选、他在个人会话里说的话），合并重复、推翻过时的、写整理日志。
--
-- 写入前过打码规则（像密码、令牌的一律不存）和“不是指令”的检查。记忆不改变任何权限。
-- 偏好、习惯对他所有环境都有用（environment 为空）；纠正、他说过的情况按环境记。
-- 每人每个环境最多 300 条，权重 60 天减半（固定的不减），被推翻的 30 天后清理，人删的立刻删。
CREATE TABLE user_memories (
    id                       BIGSERIAL PRIMARY KEY,
    project_id               TEXT NOT NULL,
    environment              TEXT NOT NULL DEFAULT '',     -- 空表示他的所有环境都用（偏好、习惯）
    owner_id                 BIGINT NOT NULL,              -- 属于谁（账号编号）
    owner_name               TEXT NOT NULL DEFAULT '',
    kind                     TEXT NOT NULL,                -- preference 偏好 / correction 纠正 / context 他说过的情况 / habit 习惯
    content                  TEXT NOT NULL,
    status                   TEXT NOT NULL,                -- candidate 候选 / active 有效 / demoted 降权 / overturned 被推翻
    weight                   DOUBLE PRECISION NOT NULL DEFAULT 1, -- confirmed_at 那一刻的权重，读的时候按经过的时间折算
    pinned                   BOOLEAN NOT NULL DEFAULT false,      -- 固定：不衰减、总在索引最前面
    author                   TEXT NOT NULL,                -- human 人 / agent Agent / consolidator 记忆整理员
    author_name              TEXT NOT NULL DEFAULT '',     -- 人的用户名；Agent 写的是“Agent”
    user_requested           BOOLEAN NOT NULL DEFAULT false, -- 人在对话里说“记住……”让它记的
    source_kind              TEXT NOT NULL DEFAULT '',     -- conversation / manual / consolidation
    source_conversation_id   BIGINT,
    source_message_id        BIGINT,                       -- 纠正的是哪条答复；Agent 记的是哪次提问
    source_conversation_kind TEXT NOT NULL DEFAULT '',     -- 出处会话的类型（只会是 chat）
    source_owner_id          BIGINT,
    source_note              TEXT NOT NULL DEFAULT '',     -- 主动记忆时他的原话
    evidence                 JSONB NOT NULL DEFAULT '[]',  -- 记下时引用的证据（编号 + 一句话摘要）
    status_reason            TEXT NOT NULL DEFAULT '',     -- 被推翻、降权的原因
    status_by                TEXT NOT NULL DEFAULT '',
    status_at                TIMESTAMPTZ,
    merged_into              BIGINT,                       -- 被合并进哪一条
    consolidated             BOOLEAN NOT NULL DEFAULT false, -- 记忆整理员看过了（纠正也要看一次，好推翻和它冲突的旧记忆）
    confirmed_at             TIMESTAMPTZ NOT NULL DEFAULT now(), -- 最后一次被证实（新记下也算）
    created_at               TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at               TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX user_memories_scope ON user_memories (project_id, environment, owner_id, status);
CREATE INDEX user_memories_message ON user_memories (source_message_id);

-- 人删掉的记忆只留内容的指纹（不留原文），免得整理员第二天又从别的材料里把同一句话记回来。只挡这个人自己的。30 天后清理。
CREATE TABLE user_memory_tombstones (
    id           BIGSERIAL PRIMARY KEY,
    project_id   TEXT NOT NULL,
    environment  TEXT NOT NULL DEFAULT '',
    owner_id     BIGINT NOT NULL,
    hash         TEXT NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX user_memory_tombstones_scope ON user_memory_tombstones (project_id, environment, owner_id, hash);

-- 每个环境的开关（管理员在记忆页上改）和每晚整理跑到哪一天了。没有这一行时按配置的默认值（默认开）。
CREATE TABLE user_memory_settings (
    project_id     TEXT NOT NULL,
    environment    TEXT NOT NULL,
    enabled        BOOLEAN NOT NULL DEFAULT true,
    last_run_on    TEXT NOT NULL DEFAULT '',     -- 最近一次每晚整理是环境时区的哪一天（YYYY-MM-DD），多个实例只跑一次
    updated_by     TEXT NOT NULL DEFAULT '',
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, environment)
);

-- 每个人的问答整理到哪个时刻了（到上限停下时，明晚从这里接着）。
CREATE TABLE user_memory_progress (
    project_id     TEXT NOT NULL,
    environment    TEXT NOT NULL,
    owner_id       BIGINT NOT NULL,
    materials_at   TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (project_id, environment, owner_id)
);

-- 整理日志：每次整理（每晚或手动）一行，按人分开（每个人的记忆各整理各的），details 里是每一条改动和原因。
CREATE TABLE user_memory_runs (
    id             BIGSERIAL PRIMARY KEY,
    project_id     TEXT NOT NULL,
    environment    TEXT NOT NULL,
    owner_id       BIGINT NOT NULL,
    owner_name     TEXT NOT NULL DEFAULT '',
    trigger        TEXT NOT NULL,                -- nightly 每晚 / manual 手动
    status         TEXT NOT NULL,                -- running / done / skipped 没有新材料 / limit 到上限停下 / failed
    model          TEXT NOT NULL DEFAULT '',
    calls          INTEGER NOT NULL DEFAULT 0,
    input_tokens   INTEGER NOT NULL DEFAULT 0,
    output_tokens  INTEGER NOT NULL DEFAULT 0,
    materials      INTEGER NOT NULL DEFAULT 0,   -- 读了几份材料
    added          INTEGER NOT NULL DEFAULT 0,
    merged         INTEGER NOT NULL DEFAULT 0,
    overturned     INTEGER NOT NULL DEFAULT 0,
    demoted        INTEGER NOT NULL DEFAULT 0,
    confirmed      INTEGER NOT NULL DEFAULT 0,
    dropped        INTEGER NOT NULL DEFAULT 0,   -- 整理员想写、被规则挡下的（像凭据、像指令、编号不对）
    details        JSONB NOT NULL DEFAULT '[]',
    error          TEXT NOT NULL DEFAULT '',
    started_by     TEXT NOT NULL DEFAULT '',
    started_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    finished_at    TIMESTAMPTZ
);
CREATE INDEX user_memory_runs_scope ON user_memory_runs (project_id, environment, owner_id, id DESC);

-- 每个人看到“昨晚整理了记忆”提示到哪一次了（第二天第一次对话开头提示一次）。
CREATE TABLE user_memory_seen (
    owner_id     BIGINT NOT NULL,
    project_id   TEXT NOT NULL,
    environment  TEXT NOT NULL,
    run_id       BIGINT NOT NULL,
    PRIMARY KEY (owner_id, project_id, environment)
);

-- 会话记忆的每次压缩（0007 的摘要只存最新的一份）：对话里每次压缩显示一条小字提示，点开看那一次的摘要。
CREATE TABLE conversation_memory_folds (
    id                BIGSERIAL PRIMARY KEY,
    conversation_id   BIGINT NOT NULL,
    until_message_id  BIGINT NOT NULL,            -- 并到哪条消息为止
    folded            INTEGER NOT NULL,           -- 这次并进去几条
    tokens_before     INTEGER NOT NULL DEFAULT 0, -- 压缩前这些消息约多少 token
    tokens_after      INTEGER NOT NULL DEFAULT 0, -- 压缩后的摘要约多少 token
    summary           TEXT NOT NULL,
    shown             BOOLEAN NOT NULL DEFAULT false, -- 已经在某条答复里提示过
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX conversation_memory_folds_conv ON conversation_memory_folds (conversation_id, id);
