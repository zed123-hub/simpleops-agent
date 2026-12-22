#!/usr/bin/env python3
"""把演示项目的示例文档和评估题导入知识库平台 SimpleOps Knowledge（演示项目一侧的脚本，不属于 SimpleOps）。

在装了知识库平台的机器上以 root 执行（读 /etc/simpleops-knowledge/knowledge.env 里的安装令牌，令牌不显示）：

    python3 knowledge/seed-knowledge.py

平台上要先有项目 demo 和环境 dev（在平台的“项目和库”里建），项目、环境、地址可以用环境变量
SIMPLEOPS_PROJECT、SIMPLEOPS_ENV、SIMPLEOPS_KNOWLEDGE_URL 改。

做的事：
  1. 把 docs/ 打成 zip 上传到项目 demo 的 dev 环境库（知识库按环境分库；目录结构原样保留；
     已经有同名文档时内容变了才更新成新版本）；
  2. 按 eval-cases.json 在 dev 环境库建评估题（按标题找文档；同样的问题已经有了就跳过）。
可以重复执行。只用 Python 标准库，兼容 Python 3.6。
"""

import io
import json
import os
import sys
import urllib.parse
import urllib.request
import uuid
import zipfile

HERE = os.path.dirname(os.path.abspath(__file__))
BASE = os.environ.get("SIMPLEOPS_KNOWLEDGE_URL", "http://127.0.0.1:18900")
PROJECT = os.environ.get("SIMPLEOPS_PROJECT", "demo")
ENVIRONMENT = os.environ.get("SIMPLEOPS_ENV", "dev")
ENV_FILE = "/etc/simpleops-knowledge/knowledge.env"


def read_token():
    token = os.environ.get("SIMPLEOPS_KNOWLEDGE_TOKEN", "")
    if token or not os.path.exists(ENV_FILE):
        return token
    with open(ENV_FILE, encoding="utf-8") as f:
        for line in f:
            if line.startswith("SIMPLEOPS_KNOWLEDGE_TOKEN="):
                return line.split("=", 1)[1].strip()
    return ""


TOKEN = read_token()


def call(method, path, body=None, headers=None):
    req = urllib.request.Request(BASE + path, data=body, method=method)
    if TOKEN:
        req.add_header("Authorization", "Bearer " + TOKEN)
    req.add_header("X-Operator", urllib.parse.quote("示例数据导入"))
    for k, v in (headers or {}).items():
        req.add_header(k, v)
    try:
        with urllib.request.urlopen(req, timeout=120) as resp:
            return json.loads(resp.read().decode("utf-8") or "{}")
    except urllib.error.HTTPError as e:
        detail = e.read().decode("utf-8", "replace")
        sys.exit("请求 {} {} 失败（HTTP {}）：{}".format(method, path, e.code, detail))


def build_zip():
    buf = io.BytesIO()
    with zipfile.ZipFile(buf, "w", zipfile.ZIP_DEFLATED) as z:
        root = os.path.join(HERE, "docs")
        for dirpath, _, files in os.walk(root):
            for name in sorted(files):
                full = os.path.join(dirpath, name)
                arc = os.path.relpath(full, root).replace(os.sep, "/")
                info = zipfile.ZipInfo(arc)
                info.flag_bits |= 0x800  # 文件名按 UTF-8 存，中文目录名不会乱码
                info.compress_type = zipfile.ZIP_DEFLATED
                with open(full, "rb") as f:
                    z.writestr(info, f.read())
    return buf.getvalue()


def upload(data):
    boundary = uuid.uuid4().hex
    parts = []
    for key, value in (("project_id", PROJECT), ("environment", ENVIRONMENT), ("sensitive", "mask"), ("owner", "演示项目负责人")):
        parts.append('--{}\r\nContent-Disposition: form-data; name="{}"\r\n\r\n{}\r\n'.format(boundary, key, value).encode("utf-8"))
    parts.append(
        '--{}\r\nContent-Disposition: form-data; name="files"; filename="demo-docs.zip"\r\nContent-Type: application/zip\r\n\r\n'.format(boundary).encode("utf-8")
        + data + b"\r\n"
    )
    parts.append("--{}--\r\n".format(boundary).encode("utf-8"))
    return call("POST", "/api/v1/knowledge/upload", b"".join(parts), {"Content-Type": "multipart/form-data; boundary=" + boundary})


def main():
    res = upload(build_zip())
    for item in res.get("items", []):
        print("  {:<28} {}{}".format(item["name"], item["action"], "：" + item["reason"] if item.get("reason") else ""))

    library = urllib.parse.urlencode({"project_id": PROJECT, "environment": ENVIRONMENT})
    docs = call("GET", "/api/v1/knowledge/documents?" + library)["documents"]
    by_title = {d["title"]: d["id"] for d in docs}
    existing = {c["question"] for c in call("GET", "/api/v1/knowledge/eval-cases?" + library)["cases"]}
    with open(os.path.join(HERE, "eval-cases.json"), encoding="utf-8") as f:
        cases = json.load(f)
    added = 0
    for c in cases:
        if c["question"] in existing:
            continue
        ids = [by_title[t] for t in c["expected"] if t in by_title]
        if not ids:
            print("  跳过评估题（找不到文档）：" + c["question"])
            continue
        body = {"project_id": PROJECT, "environment": ENVIRONMENT, "question": c["question"],
                "expected_doc_ids": ids, "note": c.get("note", "")}
        call("POST", "/api/v1/knowledge/eval-cases", json.dumps(body).encode("utf-8"), {"Content-Type": "application/json"})
        added += 1
    print("评估题：新增 {} 道，已有 {} 道。".format(added, len(existing)))


if __name__ == "__main__":
    main()
