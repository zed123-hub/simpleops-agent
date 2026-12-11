"""演示项目的“网店前台”storefront：一个正常运行、能访问的小应用，扮演被运维项目里的业务系统。

它不属于 SimpleOps Agent，只用 Python 标准库，放在 ConfigMap 里由 python:alpine 镜像直接运行。

接口：
  GET  /                 网店首页（HTML）
  GET  /api/products     商品列表（JSON）
  POST /api/orders       下单（JSON，订单只存在内存里）
  GET  /healthz          健康检查，Prometheus 的 blackbox 探测它判断“应用端口是否挂了”
  GET  /metrics          Prometheus 指标：请求数、耗时、订单数
  GET  /download?mb=N    返回 N MB 数据，只给告警演练“网络负载过高”用（最多 4096 MB）
"""

import json
import os
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlparse

PORT = int(os.environ.get("PORT", "8080"))
STARTED_AT = time.time()

PRODUCTS = [
    {"id": 1, "name": "机械键盘", "price": 399},
    {"id": 2, "name": "27 寸显示器", "price": 1299},
    {"id": 3, "name": "降噪耳机", "price": 899},
]

HOME_PAGE = """<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><title>Demo Shop</title>
<style>body{font-family:sans-serif;max-width:640px;margin:40px auto;color:#222}li{margin:6px 0}</style></head>
<body><h1>Demo Shop 网店</h1><p>这是演示项目的应用，用来模拟被运维的业务系统。</p><ul>%s</ul></body></html>"""

# 指标：{(方法, 路径, 状态码): 次数} 和 {路径: 累计耗时秒}
lock = threading.Lock()
request_count = {}
request_seconds = {}
orders = []

# 只统计这些路径，其余归到 "other"，避免指标数量无限增长
KNOWN_PATHS = {"/", "/api/products", "/api/orders", "/healthz", "/metrics", "/download"}

CHUNK = b"\0" * (1 << 20)  # 1 MB，/download 反复发送它


class Handler(BaseHTTPRequestHandler):
    server_version = "demo-storefront/1.0"

    def log_message(self, fmt, *args):  # 只打印非探测请求，日志不刷屏
        if not self.path.startswith(("/healthz", "/metrics")):
            print("%s %s" % (self.address_string(), fmt % args), flush=True)

    def send_body(self, status, body, content_type):
        data = body.encode() if isinstance(body, str) else body
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)
        return status

    def handle_one(self, method):
        started = time.time()
        url = urlparse(self.path)
        path = url.path
        status = 500
        try:
            if method == "GET" and path == "/":
                items = "".join("<li>%s　¥%d</li>" % (p["name"], p["price"]) for p in PRODUCTS)
                status = self.send_body(200, HOME_PAGE % items, "text/html; charset=utf-8")
            elif method == "GET" and path == "/api/products":
                status = self.send_body(200, json.dumps(PRODUCTS, ensure_ascii=False), "application/json; charset=utf-8")
            elif method == "POST" and path == "/api/orders":
                length = int(self.headers.get("Content-Length") or 0)
                body = json.loads(self.rfile.read(length) or b"{}")
                with lock:
                    order = {"id": len(orders) + 1, "product_id": body.get("product_id", 1), "at": int(time.time())}
                    orders.append(order)
                status = self.send_body(201, json.dumps(order), "application/json")
            elif method == "GET" and path == "/healthz":
                status = self.send_body(200, "ok\n", "text/plain")
            elif method == "GET" and path == "/metrics":
                status = self.send_body(200, metrics_text(), "text/plain; version=0.0.4")
            elif method == "GET" and path == "/download":
                mb = min(int(parse_qs(url.query).get("mb", ["10"])[0]), 4096)
                self.send_response(200)
                self.send_header("Content-Type", "application/octet-stream")
                self.send_header("Content-Length", str(mb << 20))
                self.end_headers()
                for _ in range(mb):
                    self.wfile.write(CHUNK)
                status = 200
            else:
                status = self.send_body(404, "not found\n", "text/plain")
        except (BrokenPipeError, ConnectionResetError):
            status = 499  # 客户端提前断开
        except Exception as exc:  # 演示应用：出错时返回 500 并打印原因
            print("处理 %s %s 出错：%s" % (method, path, exc), flush=True)
            try:
                status = self.send_body(500, "internal error\n", "text/plain")
            except Exception:
                pass
        finally:
            key_path = path if path in KNOWN_PATHS else "other"
            with lock:
                key = (method, key_path, status)
                request_count[key] = request_count.get(key, 0) + 1
                request_seconds[key_path] = request_seconds.get(key_path, 0.0) + (time.time() - started)

    def do_GET(self):
        self.handle_one("GET")

    def do_POST(self):
        self.handle_one("POST")


def metrics_text():
    """Prometheus 文本格式的指标"""
    lines = [
        "# HELP demo_shop_http_requests_total 处理的 HTTP 请求数",
        "# TYPE demo_shop_http_requests_total counter",
    ]
    with lock:
        for (method, path, status), n in sorted(request_count.items()):
            lines.append('demo_shop_http_requests_total{method="%s",path="%s",code="%d"} %d' % (method, path, status, n))
        lines += ["# HELP demo_shop_http_request_seconds_total 处理请求累计耗时（秒）",
                  "# TYPE demo_shop_http_request_seconds_total counter"]
        for path, seconds in sorted(request_seconds.items()):
            lines.append('demo_shop_http_request_seconds_total{path="%s"} %.6f' % (path, seconds))
        lines += ["# HELP demo_shop_orders_total 创建的订单数", "# TYPE demo_shop_orders_total counter",
                  "demo_shop_orders_total %d" % len(orders)]
    lines += ["# HELP demo_shop_start_time_seconds 应用启动时间", "# TYPE demo_shop_start_time_seconds gauge",
              "demo_shop_start_time_seconds %.0f" % STARTED_AT]
    return "\n".join(lines) + "\n"


if __name__ == "__main__":
    print("Demo Shop storefront 监听 0.0.0.0:%d" % PORT, flush=True)
    ThreadingHTTPServer(("0.0.0.0", PORT), Handler).serve_forever()
