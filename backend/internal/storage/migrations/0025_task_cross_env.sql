-- 0025 任务可以打开“允许查别的环境”（环境比对、漂移检查用）。
--
-- 没人看着的回答（任务、故障自动调查）默认只查自己的环境；打开了这一项的任务可以带 environment 参数
-- 查同一项目别的环境（那个环境设了“不允许别的环境来查”时照样不行），每次都记操作日志。
ALTER TABLE tasks ADD COLUMN cross_env boolean NOT NULL DEFAULT false;
