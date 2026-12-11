-- 0022 联网查官方资料（docs/design/28-联网查官方资料.md）。
--
-- Agent 按实际版本去官方来源（GitHub Releases、变更记录文件、按版本的发布说明页、漏洞库 OSV.dev）读发布说明
-- 和已知漏洞。设置（开关、停用的来源、管理员加的来源）存在 app_settings 的 name='vendor_docs' 一行里，不用新表；
-- 这里只建取回内容的缓存：同一个地址在有效期内不再出站，少连外网、也少吃 GitHub 每小时 60 次的额度。

CREATE TABLE vendor_doc_cache (
    key         TEXT PRIMARY KEY,           -- 方法 + 地址（+ 请求体的哈希），例如 GET https://api.github.com/repos/nginx/nginx/releases?page=1
    url         TEXT NOT NULL,
    status      INTEGER NOT NULL,           -- 上次的 HTTP 状态码（404 也缓存，免得反复去问不存在的版本页）
    etag        TEXT NOT NULL DEFAULT '',
    body        TEXT NOT NULL DEFAULT '',   -- 取回的正文（最多 4MB）
    fetched_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at  TIMESTAMPTZ NOT NULL
);

CREATE INDEX vendor_doc_cache_expires ON vendor_doc_cache (expires_at);
