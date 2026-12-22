package httpapi

import (
	"bytes"
	"compress/gzip"
	"io"
	"io/fs"
	"net/http"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"
)

// 本文件是网页文件的压缩和缓存。
//
// 只压缩网页文件，不压缩接口的回答：回答里有用户的数据，和请求内容一起压缩会泄漏长度信息（BREACH 攻击）；
// 逐字推送的答复压缩后也会攒着不出来。网页文件人人一样、没有秘密，没有这些问题。
//
// 不在编译时先压好放进程序：那样要么存两份，要么浏览器不认 gzip 时还得解开。第一次有人要这个文件时压缩一次、
// 记在内存里（全部加起来 2MB 左右），以后直接用。

// gzipMinSize 以下的文件压缩省不了多少，照原样传。
const gzipMinSize = 1024

// gzipExt 是值得压缩的文件类型。图片、字体、pdf.js 的字符表本身已经压缩过。
var gzipExt = map[string]bool{".html": true, ".js": true, ".mjs": true, ".css": true, ".svg": true, ".json": true, ".map": true, ".txt": true}

// gzipCache 记下压缩过的文件。文件变了（开发时读目录）就重新压缩。
type gzipCache struct {
	mu    sync.Mutex
	files map[string]gzipFile
}

type gzipFile struct {
	modified time.Time
	size     int64
	data     []byte
}

// open 返回压缩后的内容；这个文件不该压缩、或浏览器不认 gzip 时返回 nil，照原样传。
func (g *gzipCache) open(r *http.Request, name string, file io.ReadSeeker, info fs.FileInfo) io.ReadSeeker {
	// 只要一段（断点续传）时照原样传：范围是按原来的内容算的。
	if !acceptsGzip(r) || r.Header.Get("Range") != "" {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if hit, ok := g.files[name]; ok && hit.modified.Equal(info.ModTime()) && hit.size == info.Size() {
		return bytes.NewReader(hit.data)
	}
	var buf bytes.Buffer
	w, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression) // 级别是固定的常量，不会出错
	_, err := io.Copy(w, file)
	if closeErr := w.Close(); err != nil || closeErr != nil {
		_, _ = file.Seek(0, io.SeekStart)
		return nil
	}
	if g.files == nil {
		g.files = map[string]gzipFile{}
	}
	g.files[name] = gzipFile{modified: info.ModTime(), size: info.Size(), data: buf.Bytes()}
	return bytes.NewReader(buf.Bytes())
}

// compressible 判断一个网页文件值不值得压缩。
func compressible(name string, size int64) bool {
	return size >= gzipMinSize && gzipExt[strings.ToLower(path.Ext(name))]
}

// acceptsGzip 判断浏览器认不认 gzip（Accept-Encoding: gzip, br；gzip;q=0 是明确不要）。
func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
			continue
		}
		q := strings.ReplaceAll(strings.ToLower(params), " ", "")
		return q != "q=0" && q != "q=0.0" && q != "q=0.00" && q != "q=0.000"
	}
	return false
}

// hashedAsset 认出前端打包时文件名带内容哈希的文件，例如 assets/index-DfGh12_a.js：内容变了名字就变。
// 只看 assets/ 这一层，下面 pdfjs/ 里的文件是原样复制的，名字不变。
var hashedAsset = regexp.MustCompile(`^assets/[^/]+-[A-Za-z0-9_-]{8}\.[a-z0-9]+$`)

// webCacheControl 决定浏览器能缓存多久：
//   - 名字带内容哈希的：一直缓存，内容变了名字就不同；
//   - 其它（主页面、预览页、字体表）：每次先问有没有变（没变回 304）。不写的话浏览器会自己猜一个期限，
//     升级后可能还打开旧的主页面，旧页面再去要新版本里已经没有的脚本。
func webCacheControl(name string) string {
	if hashedAsset.MatchString(name) {
		return "public, max-age=31536000, immutable"
	}
	return "no-cache"
}
