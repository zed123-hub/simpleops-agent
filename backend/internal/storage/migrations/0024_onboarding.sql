-- 0024 首次使用引导（docs/design/16 的“首次使用引导”一节）。
--
-- 装好后第一次打开网页，管理员走一遍：欢迎 → 1 接模型 → 2 登记这台机器 → 3 第一个问题 → 完成页。
-- 引导进度按账号存在服务器上（换浏览器、退出一半再回来都接着走），内容是 JSON：
--   step          走到哪一步：welcome / model / host / question / done
--   skipped       跳过了哪几步（完成页上显示成空心圈 + “去补上”）
--   started_at    点“开始”的时间
--   dismissed_at  点了“以后再说”或中途退出（不再自动弹，横幅上留“继续上手引导 →”）
--   done_at       走完的时间（上手检查页显示“YYYY-MM-DD 开始使用 SimpleOps Agent”）
--   hint_sources_seen  “点来源可以看原始数据”的一次性提示看过了
--   first_visit_seen   普通账号的首次小卡片看过了
--   upgraded      升级前就有的账号：系统早就在用了，不自动弹引导（还可以从上手检查页、头像菜单手动打开）
ALTER TABLE users ADD COLUMN onboarding jsonb NOT NULL DEFAULT '{}'::jsonb;

-- 已经在用的系统升级到这一版时，现有账号都标成 upgraded，不弹引导、也不弹普通账号的小卡片。
-- 新装的系统执行这条时还没有账号（根账号在迁移之后才建），不受影响。
UPDATE users SET onboarding = '{"upgraded": true, "first_visit_seen": true}'::jsonb;
