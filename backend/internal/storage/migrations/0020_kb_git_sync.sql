-- 0020 知识库 Git 同步（知识库更新策略，docs/design/26-知识库更新策略.md）。
--
-- 放在 Git 上的设计书、参数表等生产资料单向同步进知识库：知识库的一个文件夹绑定仓库里的一个目录，
-- 按定时（每天 / 每周）或手动“立即同步”拉最新提交，按文件内容哈希增量导入。原件只在 Git 上改，
-- 知识库里是只读副本：绑定的文件夹和同步建出的子文件夹都记着来源，页面上不能手动上传、改正文、移动或删除。

-- 文件夹属于哪个 Git 来源（绑定的文件夹和同步时建出的子文件夹都记；为空是普通文件夹）。
ALTER TABLE kb_folders ADD COLUMN sync_source_id bigint;

-- Git 来源：一个知识库文件夹绑定一个仓库目录。
CREATE TABLE kb_git_sources (
    id                 bigserial PRIMARY KEY,
    project_id         text        NOT NULL,
    environment        text        NOT NULL DEFAULT '',   -- 文件夹所在的库：环境 ID，空是项目通用库
    folder_id          bigint      NOT NULL,              -- 绑定的知识库文件夹
    name               text        NOT NULL DEFAULT '',
    repo_url           text        NOT NULL,              -- http(s) 地址，不带账号密码
    branch             text        NOT NULL DEFAULT 'main',
    path               text        NOT NULL DEFAULT '',   -- 仓库里的目录，空是整个仓库
    platform           text        NOT NULL DEFAULT '',   -- 生成“在 Git 中打开”链接用：github / gitlab / gitea / none，空是按地址猜
    include_code       boolean     NOT NULL DEFAULT false,-- 是否也收代码、脚本、配置文件
    username           text        NOT NULL DEFAULT '',   -- HTTPS 用户名（令牌当密码），空用默认
    credential_ref     text        NOT NULL DEFAULT '',   -- 只读令牌的凭据引用，公开仓库可以不填
    schedule           jsonb       NOT NULL DEFAULT '{}', -- {"every":"day","time":"03:00"}、每周，或 {"every":"manual"}
    notify_mode        text        NOT NULL DEFAULT 'failure', -- failure 只在失败时 / always 每次 / none 不通知
    notify_environment text        NOT NULL DEFAULT '',   -- 按哪个环境的通知规则发（通用库要选；环境库就是本环境）
    enabled            boolean     NOT NULL DEFAULT true,
    next_run_at        timestamptz,
    last_commit        text        NOT NULL DEFAULT '',
    last_synced_at     timestamptz,
    last_status        text        NOT NULL DEFAULT '',   -- done / failed / 空（还没同步过）
    last_error         text        NOT NULL DEFAULT '',
    created_by         text        NOT NULL DEFAULT '',
    updated_by         text        NOT NULL DEFAULT '',
    created_at         timestamptz NOT NULL DEFAULT now(),
    updated_at         timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX kb_git_sources_folder ON kb_git_sources (folder_id);
CREATE INDEX kb_git_sources_due ON kb_git_sources (next_run_at) WHERE enabled;

-- 同步过的文件：仓库路径 → 内容哈希（Git 的 blob 哈希）和对应的知识库文档。哈希没变的文件下次直接跳过。
CREATE TABLE kb_git_files (
    source_id   bigint      NOT NULL REFERENCES kb_git_sources (id) ON DELETE CASCADE,
    path        text        NOT NULL,               -- 相对于绑定目录
    blob_sha    text        NOT NULL,
    document_id bigint,                             -- 不支持的文件为空
    skip_reason text        NOT NULL DEFAULT '',    -- 没导入的原因（不支持的类型、超过 50MB）
    commit_sha  text        NOT NULL DEFAULT '',    -- 这个文件最后一次导入时的提交
    synced_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (source_id, path)
);

-- 同步记录：每次同步一条（新增、更新、移进回收站、没变、跳过、失败各几篇）。
CREATE TABLE kb_sync_runs (
    id            bigserial PRIMARY KEY,
    source_id     bigint      NOT NULL REFERENCES kb_git_sources (id) ON DELETE CASCADE,
    trigger       text        NOT NULL,              -- schedule 定时 / catchup 补跑 / manual 手动
    triggered_by  text        NOT NULL DEFAULT '',
    status        text        NOT NULL,              -- queued / running / done / failed
    commit_sha    text        NOT NULL DEFAULT '',
    created_count   integer   NOT NULL DEFAULT 0,
    updated_count   integer   NOT NULL DEFAULT 0,
    deleted_count   integer   NOT NULL DEFAULT 0,
    unchanged_count integer   NOT NULL DEFAULT 0,
    skipped_count   integer   NOT NULL DEFAULT 0,
    failed_count    integer   NOT NULL DEFAULT 0,
    ignored_count   integer   NOT NULL DEFAULT 0,    -- 不收的文件（代码、图片……）
    items         jsonb       NOT NULL DEFAULT '[]', -- 有变化或出问题的文件（最多 200 条）
    error         text        NOT NULL DEFAULT '',
    notify_result text        NOT NULL DEFAULT '',
    created_at    timestamptz NOT NULL DEFAULT now(),
    started_at    timestamptz,
    finished_at   timestamptz
);
CREATE INDEX kb_sync_runs_source ON kb_sync_runs (source_id, id DESC);
