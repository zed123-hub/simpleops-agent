-- 0014 对话里发图片（设计见 docs/design/18-图片理解.md 第 7 节）。
--
-- 聊天附件可以是图片：上传时交给图片理解模型（和知识库同一个设置、同一份识别结果缓存）识别，
-- 识别出的文字存在 content 里发给对话模型；原件照常存在 stored_files，页面上显示缩略图、点开放大。
--   width / height：原图尺寸（页面排版缩略图用）；
--   described_by：谁识别的，例如“DeepSeek · deepseek-flash”（来源卡片和放大查看时写明）。
-- 只加列，已有的附件不受影响。
ALTER TABLE chat_attachments
    ADD COLUMN width        int  NOT NULL DEFAULT 0,
    ADD COLUMN height       int  NOT NULL DEFAULT 0,
    ADD COLUMN described_by text NOT NULL DEFAULT '';
