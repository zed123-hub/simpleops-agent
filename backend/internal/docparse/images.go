package docparse

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/gif" // 注册解码器：只读尺寸、算哈希，真正的缩放在 vision 包里
	_ "image/jpeg"
	_ "image/png"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

// 图片（设计见 docs/design/18-图片理解.md）。
//
// 文件里的图片和单独上传的图片都在这里登记，解析完再统一换成文字：
//   - 没配置图片理解模型时（ImageOptions.Enabled 为 false）和第一期一样，原位置留“[图片：说明]”；
//   - 配置了以后，每张图编号“图 N”（同一张图出现多次只编一个号，后面的写“[同图 N]”），
//     原位置写“[图 N：说明]”，识别出的文字（ImageOptions.Text 给的）放在这一段（或这张表、这串列表）后面；
//     还没识别的写“[图 N：说明 · 等待图片理解]”，交给调用方（ImageOptions.Collect）送去识别；
//   - 小于 64×64 的图（图标、项目符号）、读不出来的格式（EMF/WMF 矢量图等）、超过 4000 万像素的图
//     不送识别，仍然留“[图片：说明]”，并在提示里说明有几张。
//
// docparse 只负责找图、编号、把文字放回原位置，不调模型、不碰数据库。

// ImageOptions 是解析时对图片的处理方式。
type ImageOptions struct {
	// Enabled 为 true 表示配置了图片理解模型：单独的图片、没有文字层的 PDF 也收，文件里的图片编号等待识别。
	Enabled bool
	// Text 按图片内容的 SHA-256 返回已经识别好的文字，没有时返回 false。可以为空。
	Text func(sha string) (string, bool)
	// Collect 收到每一张还没有文字的图片（同一张图只给一次）。data 是图片原始字节，调用返回后就不再使用。可以为空。
	Collect func(ref ImageRef, data []byte)
	// MaxImages 是一个文件最多识别几张图，0 表示默认 300。
	MaxImages int
}

// ImageRef 是文件里的一张图片（去重后）。
type ImageRef struct {
	No     int    `json:"no"`     // 图 N（文件里第几张，从 1 开始）
	SHA256 string `json:"sha256"` // 图片内容的 SHA-256，识别结果按它缓存
	Format string `json:"format"` // png / jpeg / gif / webp / bmp / tiff
	Width  int    `json:"width"`
	Height int    `json:"height"`
	Label  string `json:"label,omitempty"` // 原文里的说明文字（替代文字）
	Where  string `json:"where,omitempty"` // 在原件里的位置：“第 3 页”“第 2 张幻灯片”“工作表 容量表 B5”
	Done   bool   `json:"done"`            // 已经有识别好的文字
}

// 图片的限制。
const (
	minImageEdge     = 64         // 宽或高小于这个的当图标，不送识别
	maxImagePixels   = 40_000_000 // 超过 4000 万像素的不送识别（解码要占几百 MB 内存）
	defaultMaxImages = 300
)

// ErrImageTooLarge 表示单独上传的图片太大。
var ErrImageTooLarge = fmt.Errorf("图片超过 %d 万像素，太大了，请缩小后再上传", maxImagePixels/10000)

// imageSlot 是解析时登记的一处图片：先在正文里写一个标记，解析完再换成文字。
type imageSlot struct {
	label string
	where string
	// load 读出图片的原始字节；为空表示这处不是能识别的图片（例如图表、SmartArt），只留占位。
	load func() ([]byte, error)
}

// imageCollector 收集一个文件里的图片。
type imageCollector struct {
	opts       ImageOptions
	standalone bool // 单独上传的一张图片：正文就是识别出的文字，不加“图 1”
	slots      []*imageSlot
	refs       []ImageRef
	pending    int
	skipped    map[string]int // 不送识别的原因 → 张数
}

func newImageCollector(opts ImageOptions) *imageCollector {
	if opts.MaxImages <= 0 {
		opts.MaxImages = defaultMaxImages
	}
	return &imageCollector{opts: opts, skipped: map[string]int{}}
}

// 正文里的图片标记：私用区字符包住序号，正常文字里不会出现，collapseSpaces 也不会拆开。
const (
	markerOpen  = ""
	markerClose = ""
)

// add 登记一处图片，返回写进正文的文字：没启用图片理解时直接是“[图片：说明]”，启用时是标记。
// load 可以为空（以后用 setLoad 补上，例如 Word 里先读到说明、后读到图片引用）。
func (c *imageCollector) add(label, where string, load func() ([]byte, error)) (string, *imageSlot) {
	slot := &imageSlot{label: meaningfulLabel(label), where: where, load: load}
	if c == nil || !c.opts.Enabled {
		return imagePlaceholderLabel(slot.label), slot
	}
	c.slots = append(c.slots, slot)
	return markerOpen + strconv.Itoa(len(c.slots)-1) + markerClose, slot
}

// genericImageName 匹配 Office 和截图工具自动起的名字（“图片 3”“Picture 2”“image1.png”“IMG_2034.JPG”），它们不说明内容。
var genericImageName = regexp.MustCompile(`(?i)^(image|img|picture|pic|photo|图片|圖片|图像|截图|屏幕截图|screenshot)[\s_\-]*\d*$`)

// imageFileExt 是图片的扩展名：替代文字是文件名时去掉扩展名（“拓扑.png”→“拓扑”）。
var imageFileExt = regexp.MustCompile(`(?i)\.(png|jpe?g|gif|bmp|webp|tiff?|emf|wmf|svg)$`)

// meaningfulLabel 整理图片的替代文字：去掉图片扩展名，自动起的名字当作没有。
func meaningfulLabel(label string) string {
	label = imageFileExt.ReplaceAllString(strings.TrimSpace(label), "")
	if genericImageName.MatchString(label) {
		return ""
	}
	return label
}

// imagePlaceholderLabel 是没送识别的图片的占位（和第一期一样）。
func imagePlaceholderLabel(label string) string {
	if label = collapseSpaces(label); label == "" {
		return "[图片]"
	}
	return "[图片：" + label + "]"
}

// fill 把正文里的标记换成文字：原位置写“[图 N：说明]”，识别出的文字放在这一块后面。
// 一块 = 两个空行之间的内容（一段、一张表、一串列表），文字插在块后面才不会把表格、列表拆开。
func (c *imageCollector) fill(content string) string {
	if c == nil || len(c.slots) == 0 {
		return content
	}
	resolved := c.resolveAll()
	blocks := strings.Split(content, "\n\n")
	var out strings.Builder
	for i, block := range blocks {
		if i > 0 {
			out.WriteString("\n\n")
		}
		if !strings.Contains(block, markerOpen) {
			out.WriteString(block)
			continue
		}
		var after []string
		for {
			start := strings.Index(block, markerOpen)
			if start < 0 {
				break
			}
			end := strings.Index(block[start:], markerClose)
			if end < 0 {
				break
			}
			end += start
			idx, _ := strconv.Atoi(block[start+len(markerOpen) : end])
			r := resolved[idx]
			block = block[:start] + r.inline + block[end+len(markerClose):]
			if r.block != "" {
				after = append(after, r.block)
			}
		}
		out.WriteString(block)
		for _, a := range after {
			out.WriteString("\n\n" + a)
		}
	}
	return out.String()
}

// resolvedImage 是一处图片换成的文字：原位置的 inline，块后面的 block（可以为空）。
type resolvedImage struct {
	inline string
	block  string
}

// resolveAll 按出现顺序读每一处图片：检查尺寸和格式、去重编号、查识别结果，没有结果的交给 Collect。
func (c *imageCollector) resolveAll() []resolvedImage {
	out := make([]resolvedImage, len(c.slots))
	byHash := map[string]int{} // SHA-256 → 图 N
	for i, slot := range c.slots {
		placeholder := resolvedImage{inline: imagePlaceholderLabel(slot.label)}
		if slot.load == nil {
			out[i] = placeholder
			continue
		}
		data, err := slot.load()
		if err != nil || len(data) == 0 {
			c.skipped["读不出来"]++
			out[i] = placeholder
			continue
		}
		cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
		switch {
		case err != nil:
			c.skipped["格式不支持（例如 EMF/WMF 矢量图）"]++
			out[i] = placeholder
			continue
		case cfg.Width*cfg.Height > maxImagePixels:
			c.skipped[fmt.Sprintf("超过 %d 万像素", maxImagePixels/10000)]++
			out[i] = placeholder
			continue
		case !c.standalone && (cfg.Width < minImageEdge || cfg.Height < minImageEdge):
			out[i] = placeholder // 图标、项目符号：不提示
			continue
		}
		sum := sha256.Sum256(data)
		sha := hex.EncodeToString(sum[:])
		if no, seen := byHash[sha]; seen {
			out[i] = resolvedImage{inline: fmt.Sprintf("[同图 %d]", no)}
			continue
		}
		if len(c.refs) >= c.opts.MaxImages {
			c.skipped[fmt.Sprintf("超过每个文件 %d 张的上限", c.opts.MaxImages)]++
			out[i] = placeholder
			continue
		}
		ref := ImageRef{No: len(c.refs) + 1, SHA256: sha, Format: format, Width: cfg.Width, Height: cfg.Height,
			Label: slot.label, Where: slot.where}
		byHash[sha] = ref.No
		text := ""
		if c.opts.Text != nil {
			text, ref.Done = c.opts.Text(sha)
		}
		if !ref.Done {
			c.pending++
			if c.opts.Collect != nil {
				c.opts.Collect(ref, data)
			}
		}
		c.refs = append(c.refs, ref)
		out[i] = c.render(ref, text)
	}
	return out
}

// render 生成一张图在正文里的样子。
func (c *imageCollector) render(ref ImageRef, text string) resolvedImage {
	name := "图 " + strconv.Itoa(ref.No)
	label := collapseSpaces(ref.Label)
	if c.standalone {
		if !ref.Done {
			return resolvedImage{inline: "[图片：" + label + " · 等待图片理解]"}
		}
		return resolvedImage{inline: strings.TrimSpace(text)}
	}
	ref.Label = label
	if !ref.Done {
		if label != "" {
			return resolvedImage{inline: "[" + name + "：" + label + " · 等待图片理解]"}
		}
		return resolvedImage{inline: "[" + name + " · 等待图片理解]"}
	}
	inline := "[" + name + "]"
	if label != "" {
		inline = "[" + name + "：" + label + "]"
	}
	return resolvedImage{inline: inline, block: "**" + name + " · 图片理解**\n\n" + strings.TrimSpace(text)}
}

// finish 把图片的统计写进解析结果。
func (c *imageCollector) finish(res *Result) {
	if c == nil {
		return
	}
	res.ImageRefs = c.refs
	res.ImagesPending = c.pending
	if len(c.skipped) == 0 {
		return
	}
	reasons := make([]string, 0, len(c.skipped))
	for reason, n := range c.skipped {
		reasons = append(reasons, fmt.Sprintf("%d 张%s", n, reason))
	}
	sort.Strings(reasons)
	res.Warnings = append(res.Warnings, "有图片没有送去识别："+strings.Join(reasons, "，"))
}

// ---- 单独上传的图片 ----

// imageExtFormats 是单独上传时收的图片扩展名（SVG、HEIC 等先不收）。
var imageExtFormats = setOf(".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp", ".tif", ".tiff")

// ImageInfo 是一张单独图片的基本信息。
type ImageInfo struct {
	Format string // png、jpeg、gif、webp、bmp、tiff
	MIME   string
	Width  int
	Height int
}

// CheckImage 检查一张单独的图片（聊天里发的图片）：格式能不能读、像素有没有超。
// 不支持的格式（SVG、HEIC、ICO……）返回 ErrImageFormat，扩展名是图片但内容不是时返回 *MismatchError。
func CheckImage(name string, data []byte) (*ImageInfo, error) {
	if !imageExtFormats[strings.ToLower(path.Ext(name))] && !isImage(data) {
		return nil, ErrImageFormat
	}
	if !isImage(data) {
		return nil, &MismatchError{Name: name, Actual: "不是图片"}
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("图片读不出来（文件可能损坏，或者是不支持的格式）")
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, errors.New("图片尺寸不对")
	}
	if cfg.Width*cfg.Height > maxImagePixels {
		return nil, ErrImageTooLarge
	}
	return &ImageInfo{Format: format, MIME: "image/" + format, Width: cfg.Width, Height: cfg.Height}, nil
}

// parseImage 把一张单独上传的图片变成一篇文档：正文是识别出的文字（还没识别时是占位）。
func parseImage(name string, data []byte, opts ImageOptions) (*Result, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("图片读不出来（文件可能损坏，或者是不支持的格式）")
	}
	if cfg.Width*cfg.Height > maxImagePixels {
		return nil, ErrImageTooLarge
	}
	c := newImageCollector(opts)
	c.standalone = true
	label := strings.TrimSuffix(path.Base(name), path.Ext(name))
	marker, _ := c.add(label, "", func() ([]byte, error) { return data, nil })
	res := &Result{Format: FormatMarkdown, Images: 1, MIME: "image/" + format}
	res.Content = c.fill(marker)
	c.finish(res)
	return res, nil
}
