-- 0012 图片理解（知识库第二期，设计见 docs/design/18-图片理解.md）。

-- 图片理解模型的设置放在知识库设置那一行里（和重排模型一样，key 单独加密存）。
-- vision = {provider, base_url, model}；provider 为空表示没配置（默认不配置：图片不会发给任何厂商）。
ALTER TABLE kb_settings
    ADD COLUMN vision            jsonb NOT NULL DEFAULT '{}',
    ADD COLUMN vision_key_cipher text  NOT NULL DEFAULT '';

-- 每篇文档的图片识别进度（后台一张一张识别，页面显示“图片理解中 3/12”）。
--   image_status：''（没有要识别的图）、pending（排队中）、running（识别中）、done（识别完）、failed（出错，可重试）
--   image_total / image_done：这一版要识别几张、识别好了几张；image_error：最近一次出错的原因
ALTER TABLE kb_documents
    ADD COLUMN image_status text NOT NULL DEFAULT '',
    ADD COLUMN image_total  int  NOT NULL DEFAULT 0,
    ADD COLUMN image_done   int  NOT NULL DEFAULT 0,
    ADD COLUMN image_error  text NOT NULL DEFAULT '';

-- 图片识别结果的缓存：按图片内容（SHA-256）存，同一张图在多个文件里、重新上传同一个文件都不用再花钱识别。
-- “重新解析”会跳过缓存重新识别并覆盖。只存识别出的文字，不存图片本身（原件在 kb_files 里）。
CREATE TABLE kb_image_texts (
    sha256        text PRIMARY KEY,
    text          text NOT NULL,
    provider      text NOT NULL DEFAULT '',
    model         text NOT NULL DEFAULT '',
    width         int  NOT NULL DEFAULT 0,
    height        int  NOT NULL DEFAULT 0,
    input_tokens  int  NOT NULL DEFAULT 0,
    output_tokens int  NOT NULL DEFAULT 0,
    created_at    timestamptz NOT NULL DEFAULT now()
);

-- 版本的正文是不是“按原件解析出来的”（上传、图片理解完成、重新解析）。在线编辑过的正文为 false：
-- 后台识别完图片要按原件重新生成正文时，只替换解析出来的版本，不会盖掉有人手工改过的内容。
-- 已有的数据：上传产生的版本（备注“上传 …”）算解析出来的。
ALTER TABLE kb_versions ADD COLUMN parsed boolean NOT NULL DEFAULT false;
UPDATE kb_versions SET parsed = true WHERE file_sha256 IS NOT NULL AND note LIKE '上传 %';
