package httpapi

import (
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// serveWeb 让后端顺便提供前端网页，部署时只需开放一个端口。
//
// web 是网页文件：正式安装包里是编进程序的那一份（webui 包），开发时可以是 frontend/dist 目录。
// 为 nil 或里面没有 index.html 时不提供网页（例如开发时前端由 Vite 单独运行）。
//
// 前端是单页应用：/knowledge/3 这样的地址并没有对应文件，
// 所以找不到文件时返回 index.html，交给前端自己处理。只有 /assets/ 下找不到时回 404：
// 那是升级后还开着的旧页面来要已经没有的脚本，回网页的话浏览器会把它当脚本执行。
//
// 文字类文件压缩后再传，见 static_gzip.go。
//
// 主页面（index.html）带一条 CSP（见 mainCSP）：脚本只能来自本站，图片只能是本站或页面自己生成的 blob:/data:，
// 模型答复或文档里就算混进了外站图片、脚本，浏览器也不会加载。
//
// 原件预览页 viewer.html 在隔离 iframe 里打开（来源是“null”），所以：
//   - 它加载的 /assets/ 下的脚本、样式、pdf.js 字体文件要允许跨来源读取（都是公开的静态文件，不含数据）；
//   - 它自己加一条严格的 CSP：只能运行本站脚本，不能联网取别的东西，文档里的外部图片、链接都不加载。
func serveWeb(router *gin.Engine, web fs.FS) {
	if web == nil {
		return
	}
	if _, err := fs.Stat(web, "index.html"); err != nil {
		return
	}
	// 编进程序的文件没有修改时间。用启动时间代替：浏览器照常做“没变就不重新下载”的检查，
	// 升级后程序重启，时间变了，浏览器会重新取。
	started := time.Now()
	compressed := &gzipCache{}

	router.NoRoute(func(c *gin.Context) {
		method := c.Request.Method
		if strings.HasPrefix(c.Request.URL.Path, "/api/") || (method != http.MethodGet && method != http.MethodHead) {
			errorJSON(c, http.StatusNotFound, "接口不存在")
			return
		}
		// path.Clean 去掉 ../ 等；fs.FS 本身也只认网页目录以内的相对路径，读不到别处的文件。
		name := strings.TrimPrefix(path.Clean("/"+c.Request.URL.Path), "/")
		file, info := openWebFile(web, name)
		if file == nil {
			if strings.HasPrefix(name, "assets/") {
				errorJSON(c, http.StatusNotFound, "文件不存在：SimpleOps 可能刚升级过，请刷新页面")
				return
			}
			name = "index.html"
			if file, info = openWebFile(web, name); file == nil {
				errorJSON(c, http.StatusNotFound, "页面不存在")
				return
			}
		}
		defer file.Close()

		switch {
		case name == "index.html":
			mainPageHeaders(c)
		case name == "viewer.html":
			c.Header("Content-Security-Policy", viewerCSP)
			c.Header("X-Content-Type-Options", "nosniff")
		case strings.HasPrefix(name, "assets/"):
			c.Header("Access-Control-Allow-Origin", "*")
		}
		modified := info.ModTime()
		if modified.IsZero() {
			modified = started
		}
		c.Header("Cache-Control", webCacheControl(name))
		var content io.ReadSeeker = file
		if compressible(name, info.Size()) {
			c.Header("Vary", "Accept-Encoding")
			if small := compressed.open(c.Request, name, file, info); small != nil {
				c.Header("Content-Encoding", "gzip")
				content = small
			}
		}
		// 文件类型按 name 的后缀定，压缩后也不会认错。
		http.ServeContent(c.Writer, c.Request, name, modified, content)
	})
}

// openWebFile 打开网页目录里的一个文件；不存在或是目录时返回 nil。
func openWebFile(web fs.FS, name string) (io.ReadSeekCloser, fs.FileInfo) {
	file, err := web.Open(name)
	if err != nil {
		return nil, nil
	}
	info, err := file.Stat()
	seeker, ok := file.(io.ReadSeekCloser) // 编进程序的文件和磁盘上的文件都支持按位置读
	if err != nil || info.IsDir() || !ok {
		file.Close()
		return nil, nil
	}
	return seeker, info
}

// mainPageHeaders 给主页面加上安全相关的响应头。
func mainPageHeaders(c *gin.Context) {
	c.Header("Content-Security-Policy", mainCSP)
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Referrer-Policy", "same-origin")
}

// mainCSP 是主页面的内容安全策略：
//   - 脚本、接口请求只能是本站（connect-src 'self'：页面只调自己的接口，取原件、图片也走接口）；
//   - 图片只能是本站文件或页面自己生成的 blob:/data:（聊天图片、知识库图片、简图都是先带令牌取回来再变成 blob:）；
//   - 样式允许内联：Vue 的 :style 和图表库会写 style 属性；
//   - 右侧内置浏览器要能内嵌来源链接（Grafana、GitHub 上的手册等），所以 frame-src 放行 http/https；
//     对方网站让不让内嵌由对方决定；
//   - 不能被别的网站内嵌（frame-ancestors 'self'），防点击劫持。
const mainCSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' blob: data:; font-src 'self' data:; connect-src 'self'; frame-src 'self' http: https:; " +
	"worker-src 'self' blob:; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'self'"

// viewerCSP 是原件预览页的内容安全策略：脚本只能来自本站；图片、字体只能是页面自己生成的 blob:/data:；
// 只允许取本站的 pdf.js 字体文件（connect-src 'self'）；不能被别的网站内嵌。
const viewerCSP = "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"img-src blob: data:; font-src 'self' blob: data:; connect-src 'self'; worker-src 'none'; " +
	"base-uri 'none'; form-action 'none'; frame-ancestors 'self'"
