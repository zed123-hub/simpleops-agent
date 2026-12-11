// Package webui 把前端打包产物编进程序：部署时只有一个程序文件，不用另放网页目录。
//
// make web 会把 frontend/dist 复制到本目录的 dist/ 下，之后编译后端时一起编进去。
// 没打包过前端时 dist/ 里只有一个占位文件，Files 返回 nil，后端不提供网页
// （开发时前端由 Vite 单独运行，或用配置 server.web_dir 指到 frontend/dist）。
package webui

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var embedded embed.FS

// Files 返回编进程序的网页文件，根目录就是 index.html 所在的目录；没有编进网页时返回 nil。
func Files() fs.FS {
	return pick(embedded, "dist")
}

// pick 取出 dir 这一层；里面没有 index.html 说明前端没打包过，返回 nil。
func pick(files fs.FS, dir string) fs.FS {
	sub, err := fs.Sub(files, dir)
	if err != nil {
		return nil
	}
	if _, err := fs.Stat(sub, "index.html"); err != nil {
		return nil
	}
	return sub
}
