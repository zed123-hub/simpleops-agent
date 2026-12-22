-- 0034 多 Agent 编排和人机协作（设计第 0、1、2、4 步）。
--
-- messages 加三列：
--   interjection：回答途中又说的一句（补充、改口、“先不查这个”、打字回答询问卡片），存成一条用户消息，夹在问题和答复之间；
--   to_agent：用户点进一个子 Agent 直接对它说的话，记下是对谁说的（例如 "m42/A1 查 db01"），页面上显示“→ 查 db01”；
--   resumable：这条阶段性答复存了进度（到上限停下的），页面上显示“接着查”，点了从进度接着走、不重查。
ALTER TABLE messages ADD COLUMN interjection BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE messages ADD COLUMN to_agent VARCHAR(120) NOT NULL DEFAULT '';
ALTER TABLE messages ADD COLUMN resumable BOOLEAN NOT NULL DEFAULT FALSE;

-- run_traces：每次回答的运行记录（谁派了谁、每次调用模型的输入输出 token 和思考、每次工具调用、往来的消息、插话、卡片、计划），
-- 右侧“协作”面板和以后分析 Agent 的边界、攒微调数据都从这里读。一条答复一行。
--   nodes：运行记录树（agent.TraceNode 列表，证据编号已经换成答复里的编号）；
--   agents：这次的子 Agent 答完时的样子（agent.AgentSnapshot，含查过的原始结果），之后能重启它们接着查；
--   checkpoint：到上限停下时存的进度（agent.Checkpoint），点“接着查”时用；没停在上限时为 NULL。
-- 保留 30 天，过期由程序每天清理（答复本身和小字提示不受影响，只是不能再点开看细节、不能再重启和接着查）。
CREATE TABLE run_traces (
    message_id      BIGINT PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,
    conversation_id BIGINT NOT NULL,
    nodes           JSONB,
    agents          JSONB,
    checkpoint      JSONB,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX run_traces_conversation_idx ON run_traces (conversation_id, message_id DESC);
CREATE INDEX run_traces_created_idx ON run_traces (created_at);
