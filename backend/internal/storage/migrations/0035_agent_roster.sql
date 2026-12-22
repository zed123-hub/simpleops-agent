-- 0035 子 Agent 名册的置顶 + 网页提醒发给谁（docs/design/33、30）。

-- agent_pins：用户在一个会话里置顶的子 Agent（右侧“协作”面板的“置顶”一组，可以置顶多个，只在这个会话里用）。
--   message_id、agent_id：它是哪条答复里的几号（面板和主管提示词里写成 m42/A1）；
--   snapshot：它答完时的样子（agent.AgentSnapshot：派活内容、报告、用过的查法），另存一份，
--     不跟着运行记录（run_traces，30 天）一起清，过了保留期还能看、还能让它接着干；
--   answered_at：它交报告的时间（重启时告诉它上次是什么时候查的）。
-- 置顶的被重启、又交了新报告时，这一行改成新的那次。取消置顶、删除会话时删掉。
CREATE TABLE agent_pins (
    id              BIGSERIAL PRIMARY KEY,
    conversation_id BIGINT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    message_id      BIGINT NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    agent_id        VARCHAR(16) NOT NULL,
    question        TEXT NOT NULL DEFAULT '',
    snapshot        JSONB NOT NULL,
    answered_at     TIMESTAMPTZ NOT NULL,
    pinned_by       TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (conversation_id, message_id, agent_id)
);

-- 网页提醒加“发给谁”（登录的用户名），空 = 所有登录的人都看得到（以前都是这样）。
-- 故障页里的追问答完、提问的人不在页面上时，只提醒他自己。
ALTER TABLE inbox_messages ADD COLUMN recipient TEXT NOT NULL DEFAULT '';
