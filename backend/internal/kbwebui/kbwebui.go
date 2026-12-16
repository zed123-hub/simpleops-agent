// Package kbwebui 把知识库平台的网页编进 simpleops-knowledge（和 Agent 的网页分开，两个程序各带各的）。
//
// make web 会把 frontend/dist-knowledge 复制到本目录的 dist/ 下，之后编译知识库平台时一起编进去。
// 没打包过前端时 dist/ 里只有一个占位文件，Files 返回 nil，只提供接口。
package kbwebui

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var embedded embed.FS

// Files 返回编进程序的网页文件（根目录就是 index.html 所在的目录）；没有编进网页时返回 nil。
func Files() fs.FS {
	sub, err := fs.Sub(embedded, "dist")
	if err != nil {
		return nil
	}
	if _, err := fs.Stat(sub, "index.html"); err != nil {
		return nil
	}
	return sub
}
