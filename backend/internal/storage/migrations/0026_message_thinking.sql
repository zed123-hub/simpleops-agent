-- 0026 助手消息记下这一轮模型一共思考了多久（毫秒）。
--
-- 思考型模型（GLM-5.3、本地 Qwen3 等）先想一阵再写答复或决定查什么。页面在思考时显示“模型正在思考 N 秒”，
-- 想完以后在答复上方留一行“思考了 N 秒”，回看历史时也能看到。以前的消息没有记录，为 0（不显示）。
ALTER TABLE messages ADD COLUMN thinking_ms bigint NOT NULL DEFAULT 0;
