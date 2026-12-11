package webui

import (
	"testing"
	"testing/fstest"
)

// 有 index.html 才算编进了网页；只有占位文件时返回 nil，后端据此不提供网页。
func TestPick(t *testing.T) {
	built := fstest.MapFS{"dist/index.html": {Data: []byte("<html></html>")}, "dist/assets/main.js": {Data: []byte("1")}}
	web := pick(built, "dist")
	if web == nil {
		t.Fatal("打包过前端时应返回网页文件")
	}
	if _, err := web.Open("assets/main.js"); err != nil {
		t.Errorf("根目录应是 index.html 所在的目录：%v", err)
	}
	if pick(fstest.MapFS{"dist/.gitkeep": {}}, "dist") != nil {
		t.Error("只有占位文件时应返回 nil")
	}
}
