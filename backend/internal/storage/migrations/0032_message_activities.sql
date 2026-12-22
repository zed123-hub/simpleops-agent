-- 0032 答复正文里的小字提示（activities）。
--
-- 回答过程中发生的事（压缩了前面的对话、记住了一条、子 Agent 派活和回话……）在正文里画成一行小一号的浅色字，
-- 整行可点、点开在右侧面板看详情（用户 12-21 要求：记忆和多 Agent 用同一种提示）。
-- 每条：{id, type, direction, title, status, ref: {kind, id}, pos, data}，见 internal/event/event.go 的 Activity。
-- 回答进行中按 id 合并，答完随答复存进这一列；答完以后改某一行（例如撤销一条记忆）也改这一列。没有提示时为 NULL。
ALTER TABLE messages ADD COLUMN activities JSONB;
