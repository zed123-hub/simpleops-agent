-- 0009 知识库文档记下原件在本地的位置。
-- source_path：原件在运维电脑或共享盘上的位置（例如 D:\运维资料\应急预案\主库切换.docx、\\fileserver\ops\值班手册.docx），
-- 方便运维想看原始资料时知道去哪找。浏览器拿不到文件的完整本地路径，所以由上传的人填“本地位置”，
-- 再接上文件夹 / 压缩包里的相对目录；没填时只记文件夹或压缩包里的相对路径，单个文件为空。文档详情里可以修改。
-- 文件名（带扩展名）不另存：每个版本的 kb_versions.source_name 一直记着上传时的文件名。
ALTER TABLE kb_documents ADD COLUMN source_path text NOT NULL DEFAULT '';
