-- 0015 告警通知渠道和按环境的通知规则（设计见 docs/design/22-告警通知渠道.md）。
--
-- notify_channels：通知发到哪里，全局一份，在“设定 › 通知”里管理（只有管理员）。
--   kind：email（邮件）/ feishu（飞书群机器人）/ wecom（企业微信群机器人）/ dingtalk（钉钉群机器人）/
--         slack（Slack Incoming Webhook）/ teams（Teams 工作流 Webhook）/ googlechat（Google Chat Webhook）/ webhook（通用 Webhook）
--   settings：不含机密的设置（邮件的服务器、端口、账号、发件人、加密方式）；
--   secret_sealed：机密部分（群机器人 / Webhook 地址 —— 地址里带令牌、签名密钥、SMTP 密码）用 secret.key 加密后的 JSON，接口不返回；
--   secret_hint：页面上显示的提示，例如 “https://open.feishu.cn/…3f9a”，不能还原出地址。
--
-- notify_rules：每个环境什么事件发到哪些渠道，在“资源管理”的环境卡片里配置。
--   events：incident_new（新故障）/ investigated（调查完成）/ resolved（已解决），JSON 数组；
--   recipients：邮件渠道的收件人（JSON 数组）；群机器人和 Webhook 渠道发到它自己的群，这里为空。
--   删除渠道时一起删掉用到它的规则。
CREATE TABLE notify_channels (
    id              BIGSERIAL PRIMARY KEY,
    name            TEXT        NOT NULL,
    kind            TEXT        NOT NULL,
    enabled         BOOLEAN     NOT NULL DEFAULT TRUE,
    settings        JSONB       NOT NULL DEFAULT '{}',
    secret_sealed   TEXT        NOT NULL DEFAULT '',
    secret_hint     TEXT        NOT NULL DEFAULT '',
    last_test_at    TIMESTAMPTZ,
    last_test_error TEXT        NOT NULL DEFAULT '',
    created_by      TEXT        NOT NULL DEFAULT '',
    updated_by      TEXT        NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX notify_channels_name ON notify_channels (lower(name));

CREATE TABLE notify_rules (
    id          BIGSERIAL PRIMARY KEY,
    project_id  TEXT        NOT NULL,
    environment TEXT        NOT NULL,
    channel_id  BIGINT      NOT NULL REFERENCES notify_channels (id) ON DELETE CASCADE,
    events      JSONB       NOT NULL DEFAULT '[]',
    recipients  JSONB       NOT NULL DEFAULT '[]',
    enabled     BOOLEAN     NOT NULL DEFAULT TRUE,
    position    INT         NOT NULL DEFAULT 0,
    updated_by  TEXT        NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX notify_rules_scope ON notify_rules (project_id, environment);
