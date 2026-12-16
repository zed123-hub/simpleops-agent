-- 接口令牌可以限定项目：一个知识库平台给几套 SimpleOps Agent（一套管一个项目）共用时，
-- 每套的令牌只能查、写自己的项目。空数组 = 不限（能看到平台上所有项目）。
ALTER TABLE access_tokens ADD COLUMN projects jsonb NOT NULL DEFAULT '[]'::jsonb;
