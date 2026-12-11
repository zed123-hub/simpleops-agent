package docparse

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
)

// Word、Excel、PPT 的新格式（OOXML）都是 zip 包，里面是一堆 XML。这里是公共的读包工具。
//
// 安全：文件来自上传，按不可信输入处理——
//   - 解压时按声明大小和实际读到的字节双重限制，防止“压缩炸弹”；
//   - Go 的 encoding/xml 不解析外部实体（没有 XXE 问题），也不展开 DTD 里的实体；
//   - 宏（vbaProject.bin）、外部链接只当数据，不执行、不下载。

const maxPartBytes = 64 << 20 // 单个 XML 部件最多 64MB

// ooxmlPackage 是打开的 zip 包。
type ooxmlPackage struct {
	files  map[string]*zip.File
	budget int64 // 还能解压多少字节
}

func openPackage(data []byte, limits Limits) (*ooxmlPackage, error) {
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, errors.New("文件已损坏，无法打开")
	}
	pkg := &ooxmlPackage{files: map[string]*zip.File{}, budget: limits.MaxUnzipBytes}
	for _, f := range reader.File {
		pkg.files[f.Name] = f
	}
	if pkg.files["EncryptedPackage"] != nil {
		return nil, ErrEncrypted
	}
	return pkg, nil
}

// has 判断包里有没有某个部件。
func (p *ooxmlPackage) has(name string) bool { return p.files[name] != nil }

// open 打开一个部件，返回的 Reader 读超过限制时报错。
func (p *ooxmlPackage) open(name string) (io.ReadCloser, error) {
	f := p.files[name]
	if f == nil {
		return nil, fmt.Errorf("缺少 %s", name)
	}
	size := int64(f.UncompressedSize64)
	if size > maxPartBytes || size > p.budget {
		return nil, errors.New("文件解压后太大（可能是压缩炸弹），已拒绝")
	}
	rc, err := f.Open()
	if err != nil {
		return nil, errors.New("文件已损坏，无法读取")
	}
	limit := min(maxPartBytes, p.budget)
	return &limitedReadCloser{r: io.LimitReader(rc, limit+1), c: rc, limit: limit, onRead: func(n int) { p.budget -= int64(n) }}, nil
}

type limitedReadCloser struct {
	r      io.Reader
	c      io.Closer
	limit  int64
	read   int64
	onRead func(int)
}

func (l *limitedReadCloser) Read(b []byte) (int, error) {
	n, err := l.r.Read(b)
	l.read += int64(n)
	l.onRead(n)
	if l.read > l.limit {
		return n, errors.New("文件解压后太大（可能是压缩炸弹），已拒绝")
	}
	return n, err
}

func (l *limitedReadCloser) Close() error { return l.c.Close() }

// decoder 打开一个 XML 部件并返回解码器。调用方读完后要 close。
func (p *ooxmlPackage) decoder(name string) (*xml.Decoder, func(), error) {
	rc, err := p.open(name)
	if err != nil {
		return nil, nil, err
	}
	dec := xml.NewDecoder(rc)
	dec.Strict = false // 容忍少量不规范的 XML（一些第三方软件导出的文件）
	return dec, func() { rc.Close() }, nil
}

// relationship 是 .rels 文件里的一条关系。
type relationship struct {
	ID         string `xml:"Id,attr"`
	Type       string `xml:"Type,attr"`
	Target     string `xml:"Target,attr"`
	TargetMode string `xml:"TargetMode,attr"`
}

// rels 读某个部件的关系表（例如 ppt/presentation.xml 对应 ppt/_rels/presentation.xml.rels），
// 返回 Id → 关系（Target 已经换成包内的绝对路径；外部链接保持原样）。
func (p *ooxmlPackage) rels(part string) map[string]relationship {
	relsName := path.Join(path.Dir(part), "_rels", path.Base(part)+".rels")
	out := map[string]relationship{}
	if !p.has(relsName) {
		return out
	}
	rc, err := p.open(relsName)
	if err != nil {
		return out
	}
	defer rc.Close()
	var doc struct {
		Items []relationship `xml:"Relationship"`
	}
	if err := xml.NewDecoder(rc).Decode(&doc); err != nil {
		return out
	}
	for _, r := range doc.Items {
		if r.TargetMode != "External" {
			if strings.HasPrefix(r.Target, "/") {
				r.Target = strings.TrimPrefix(r.Target, "/")
			} else {
				r.Target = path.Clean(path.Join(path.Dir(part), r.Target))
			}
		}
		out[r.ID] = r
	}
	return out
}

// loader 返回按关系 ID 读出图片文件的函数；关系不存在、是外部链接或文件太大时返回 nil（只留占位）。
func (p *ooxmlPackage) loader(rels map[string]relationship, id string) func() ([]byte, error) {
	rel, ok := rels[id]
	if !ok || id == "" || rel.TargetMode == "External" || !p.has(rel.Target) {
		return nil
	}
	target := rel.Target
	return func() ([]byte, error) {
		rc, err := p.open(target)
		if err != nil {
			return nil, err
		}
		defer rc.Close()
		return io.ReadAll(rc)
	}
}

// attr 取元素的属性（按本地名，不管命名空间前缀）。
func attr(se xml.StartElement, local string) string {
	for _, a := range se.Attr {
		if a.Name.Local == local {
			return a.Value
		}
	}
	return ""
}

// relAttr 取 r:id / r:embed 这类关系属性（命名空间是 officeDocument relationships）。
func relAttr(se xml.StartElement, local string) string {
	for _, a := range se.Attr {
		if a.Name.Local == local && strings.Contains(a.Name.Space, "relationships") {
			return a.Value
		}
	}
	return ""
}

// readText 读元素里的文字，直到这个元素结束。
func readText(dec *xml.Decoder) string {
	var b strings.Builder
	depth := 1
	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
		case xml.EndElement:
			depth--
		case xml.CharData:
			if depth == 1 {
				b.Write(t)
			}
		}
	}
	return b.String()
}

// collapseSpaces 把连续空白压成一个空格（单元格、标题等单行文字用）。
func collapseSpaces(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
