-- 0031 查询模型：查的过程用它，最后写结论用默认模型或会话选的模型。
--
-- 用户 12-20 选的“按阶段选模型”：每一步决定查什么、调哪个工具，用快的（或本地的、不花钱的）模型；
-- 查完以后由强的模型读全部结果写结论。和默认模型一样，整个系统最多一个，不设就和以前一样只用一个模型。
ALTER TABLE model_profiles ADD COLUMN is_query boolean NOT NULL DEFAULT false;
