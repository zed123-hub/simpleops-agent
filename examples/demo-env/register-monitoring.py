#!/usr/bin/env python3
"""把演示项目自己的 Prometheus / Alertmanager 登记给 SimpleOps Agent（项目管理者做的事）。

只改 Agent 资源登记里 demo/dev 的这几项，其他内容（包括你在网页上改过的地方）保持不变：
  - 中间件 prometheus、alertmanager、grafana 的地址、名称、说明；
  - 告警来源 alert_sources（按 id 新增或更新）。
改之前先备份原文件。

    python3 register-monitoring.py [登记文件，默认 /var/lib/simpleops-agent/inventory.json]

inventory.demo.json 里浏览器打开用的地址（browser_url、link_template）写的是示例地址 192.0.2.10，登记时换成本机的第一个 IP
（环境变量 PUBLIC_HOST 可以指定）。
故障通知发给谁不在登记文件里：在 Agent 网页“设定 › 通知”里加渠道（例如邮件），再到“资源管理”的环境卡片上设通知规则。

改完需要重启 Agent：systemctl restart simpleops-agent
"""
import json
import os
import shutil
import subprocess
import sys
import time

HERE = os.path.dirname(os.path.abspath(__file__))
target = sys.argv[1] if len(sys.argv) > 1 else "/var/lib/simpleops-agent/inventory.json"

with open(os.path.join(HERE, "inventory.demo.json"), encoding="utf-8") as f:
    demo = json.load(f)
with open(target, encoding="utf-8") as f:
    current = json.load(f)


def local_host():
    """浏览器访问演示服务用的地址：PUBLIC_HOST，没给就取本机第一个 IP。"""
    host = os.environ.get("PUBLIC_HOST", "").strip()
    if host:
        return host
    try:
        out = subprocess.run(["hostname", "-I"], capture_output=True, text=True, timeout=5).stdout.split()
        return out[0] if out else "127.0.0.1"
    except (OSError, subprocess.SubprocessError):
        return "127.0.0.1"


def find(items, key, value):
    for item in items:
        if item.get(key) == value:
            return item
    return None


demo_env = find(find(demo["projects"], "id", "demo")["environments"], "id", "dev")
project = find(current["projects"], "id", "demo")
env = find(project["environments"], "id", "dev") if project else None
if env is None:
    sys.exit("登记里没有 demo/dev 环境，先按 README 的“把演示登记交给 Agent”换上演示登记")

HOST = local_host()
for item in demo_env["middlewares"]:
    for key in ("browser_url", "link_template"):
        if key in item:
            item[key] = item[key].replace("192.0.2.10", HOST)

changed = []
for mid in ("prometheus", "alertmanager", "grafana"):
    wanted = find(demo_env["middlewares"], "id", mid)
    existing = find(env["middlewares"], "id", mid)
    if existing is None:
        env["middlewares"].append(wanted)
        changed.append("新增 " + mid)
        continue
    for field in ("name", "url", "browser_url", "link_template", "description"):
        if field in wanted and existing.get(field) != wanted[field]:
            existing[field] = wanted[field]
            changed.append("%s.%s" % (mid, field))

for wanted in demo_env.get("alert_sources", []):
    sources = env.setdefault("alert_sources", [])
    existing = find(sources, "id", wanted["id"])
    if existing is None:
        sources.append(wanted)
        changed.append("新增告警来源 " + wanted["id"])
    elif existing != wanted:
        existing.clear()
        existing.update(wanted)
        changed.append("告警来源 " + wanted["id"])

if not changed:
    print("登记已经是最新的，没有改动")
    sys.exit(0)

# 新文件的属主和权限必须和原文件一样：Agent 以 simpleops-agent 账号运行，读不到登记文件就起不来。
# （备份文件是 root 新建的，属主是 root，所以要以原文件为准，不能从备份上取。）
original = os.stat(target)
backup = "%s.bak.%s" % (target, time.strftime("%Y%m%d%H%M%S"))
shutil.copy2(target, backup)
os.chown(backup, original.st_uid, original.st_gid)
tmp = target + ".tmp"
with open(tmp, "w", encoding="utf-8") as f:
    json.dump(current, f, ensure_ascii=False, indent=2)
    f.write("\n")
os.chmod(tmp, original.st_mode & 0o7777)
os.chown(tmp, original.st_uid, original.st_gid)
os.replace(tmp, target)
print("已备份到 %s" % backup)
print("已更新：" + "、".join(changed))
print("重启 Agent 生效：systemctl restart simpleops-agent")
