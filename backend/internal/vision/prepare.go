// Package vision 调用图片理解模型（视觉模型），把一张图片变成可检索的文字：图里的文字、描述、流程图的 Mermaid。
//
// 设计见 docs/design/18-图片理解.md。这里只管“一张图 → 一段文字”：
//   - prepare.go：送出去之前先处理图片（长边缩到 2048 以内、透明背景铺白、统一成 JPEG 或 PNG）；
//   - client.go：OpenAI 兼容的 /chat/completions 接口，图片用 base64 放进 image_url；
//   - prompt.go：让模型按固定格式输出，并把输出整理成适合放进文档的样子；
//   - testimage.go：设定页“测试”用的图片（每次随机一个数字，确认模型真的看了图）。
//
// 不碰数据库、不记用量、不排队，这些由调用方（知识库、聊天附件）负责。
package vision

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	stddraw "image/draw"
	_ "image/gif"
	"image/jpeg"
	"image/png"

	_ "golang.org/x/image/bmp"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

// 图片的限制。
const (
	MaxEdge     = 2048       // 送出去的图片长边最多这么多像素（再大模型也会自己缩，白白多花流量和 token）
	MaxPixels   = 40_000_000 // 原图超过 4000 万像素不处理（解码要占几百 MB 内存）
	maxPassJPEG = 4 << 20    // 尺寸合适、不超过 4MB 的 JPEG 原样送出
)

// Image 是处理好、可以送给模型的图片。
type Image struct {
	Data   []byte
	MIME   string // image/jpeg 或 image/png
	Width  int    // 送出去的尺寸
	Height int
}

// ErrTooLarge 表示图片像素太多。
var ErrTooLarge = fmt.Errorf("图片超过 %d 万像素，太大了", MaxPixels/10000)

// Prepare 把原始图片处理成适合送给模型的样子：
//   - 长边超过 2048 时等比缩小；
//   - 透明背景铺成白色（很多模型把透明当黑色，黑字就看不见了）；
//   - JPEG 尺寸合适时原样送出，其余统一转成 PNG（截图、流程图转 JPEG 会糊字），PNG 太大时改成 JPEG。
func Prepare(raw []byte) (*Image, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, errors.New("图片读不出来（文件可能损坏，或者是不支持的格式）")
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, errors.New("图片尺寸不对")
	}
	if cfg.Width*cfg.Height > MaxPixels {
		return nil, ErrTooLarge
	}
	if format == "jpeg" && max(cfg.Width, cfg.Height) <= MaxEdge && len(raw) <= maxPassJPEG {
		return &Image{Data: raw, MIME: "image/jpeg", Width: cfg.Width, Height: cfg.Height}, nil
	}
	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, errors.New("图片解码失败（文件可能损坏）")
	}
	img := flatten(scaleDown(src))
	b := img.Bounds()
	out := &Image{Width: b.Dx(), Height: b.Dy()}
	var buf bytes.Buffer
	if format != "jpeg" {
		if err := png.Encode(&buf, img); err != nil {
			return nil, err
		}
		if buf.Len() <= maxPassJPEG {
			out.Data, out.MIME = buf.Bytes(), "image/png"
			return out, nil
		}
		buf.Reset() // 照片存成 PNG 太大：改用 JPEG
	}
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 88}); err != nil {
		return nil, err
	}
	out.Data, out.MIME = buf.Bytes(), "image/jpeg"
	return out, nil
}

// scaleDown 把长边缩到 MaxEdge 以内（双线性，缩小时按比例取样，文字不会出锯齿）。
func scaleDown(src image.Image) image.Image {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if max(w, h) <= MaxEdge {
		return src
	}
	if w >= h {
		h, w = max(1, h*MaxEdge/w), MaxEdge
	} else {
		w, h = max(1, w*MaxEdge/h), MaxEdge
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.BiLinear.Scale(dst, dst.Bounds(), src, b, draw.Over, nil)
	return dst
}

// flatten 把图片铺在白底上（去掉透明），得到不透明的 RGBA 图。
func flatten(src image.Image) image.Image {
	if opaque, ok := src.(interface{ Opaque() bool }); ok && opaque.Opaque() {
		return src
	}
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	stddraw.Draw(dst, dst.Bounds(), image.NewUniform(color.White), image.Point{}, stddraw.Src)
	stddraw.Draw(dst, dst.Bounds(), src, b.Min, stddraw.Over)
	return dst
}
