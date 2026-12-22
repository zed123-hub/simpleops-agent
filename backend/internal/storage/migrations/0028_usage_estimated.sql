-- 0028 用量记录里单独记下“估算”的 token。
--
-- 模型的输出读到一半断掉（网络断开、长时间没有输出被掐断）时，厂商放在流最后一块里的用量收不到，
-- 以前这次调用一个 token 都不记，可厂商照样计费。现在按发出去的内容和收到的部分估一个数，
-- 计入 input_tokens / output_tokens，同时在这一列记下其中估算了多少，“设定 › 用量”上写明“含估算”。
-- 以前的记录都是厂商报告的真实值，为 0。
ALTER TABLE token_usage ADD COLUMN estimated_tokens integer NOT NULL DEFAULT 0;
