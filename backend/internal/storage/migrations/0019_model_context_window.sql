-- 0019 模型的上下文长度（本地开源模型，docs/design/24-本地开源模型.md）。
--
-- 本地开源模型（Ollama、vLLM、LM Studio、llama.cpp、Xinference）的上下文长度由启动参数决定，常常只有 8k～32k，
-- 而 Agent 每次提问光说明和工具定义就有四五千 token。测试连接时去读服务自己的接口查到实际长度（也可以手填），
-- 保存在这里；对话时据此缩小“最近原话”和“工具结果”的预算，不让提问内容超出上下文被截掉。
-- 0 表示不知道（云端大模型一般足够长），按原来的预算。
ALTER TABLE model_profiles ADD COLUMN context_window integer NOT NULL DEFAULT 0;
