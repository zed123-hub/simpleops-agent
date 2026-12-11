-- 0005 模型配置加“用哪种接口”（见 docs/design/11“换模型不用改代码”）。
-- 空字符串 = Chat Completions（/chat/completions，各家兼容 OpenAI 的接口都支持，默认）；
-- responses = OpenAI 的 Responses 接口（/responses）。OpenAI 的部分新模型只有在这个接口里才能同时用推理和工具调用，
-- 碰到这种报错时程序会自动切过去并保存，一般不用手工改。
ALTER TABLE model_profiles ADD COLUMN api text NOT NULL DEFAULT '';
