package vision

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	stddraw "image/draw"
	"image/png"
	"math/rand/v2"
	"strings"
	"time"

	"golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

// 设定页的“测试”：画一张带随机 4 位数字的小图让模型识别。
// 数字每次都不一样，模型答对了才说明它真的看了图（不支持看图的模型会编一段话，或者直接报错）。

// TestResult 是测试的结果。
type TestResult struct {
	Code      string `json:"code"`       // 图里的数字
	Found     bool   `json:"found"`      // 模型的回答里有这个数字
	Reply     string `json:"reply"`      // 模型回答的开头（给人看）
	LatencyMS int64  `json:"latency_ms"` // 用了多久
	Tokens    int    `json:"tokens"`     // 这次用了多少 token
}

// Test 用一张测试图片调用模型。模型没认出图里的数字时返回错误，说明可能不支持看图。
func (c *Client) Test(ctx context.Context) (*TestResult, error) {
	code := fmt.Sprintf("%04d", rand.IntN(9000)+1000)
	img, err := TestImage(code)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	res, err := c.Describe(ctx, img, "这是连接测试图片。")
	if err != nil {
		return nil, err
	}
	out := &TestResult{
		Code: code, Found: strings.Contains(res.Text, code), Reply: preview(res.Text, 160),
		LatencyMS: time.Since(start).Milliseconds(), Tokens: res.InputTokens + res.OutputTokens,
	}
	if !out.Found {
		return out, fmt.Errorf("模型回答了，但没认出测试图片里的数字 %s，这个模型可能不支持看图。它的回答：%s", code, out.Reply)
	}
	return out, nil
}

// TestImage 画一张测试图片：白底，一个方框里写着 “SimpleOps” 和数字，下面一个箭头指向第二个方框 “OK”。
func TestImage(code string) (*Image, error) {
	// 先用 7×13 的点阵字画一张小图，再放大 4 倍（点阵字直接放大还是清楚的）。
	small := image.NewRGBA(image.Rect(0, 0, 160, 80))
	stddraw.Draw(small, small.Bounds(), image.NewUniform(color.White), image.Point{}, stddraw.Src)
	black := image.NewUniform(color.Black)
	rect := func(x0, y0, x1, y1 int) {
		for x := x0; x <= x1; x++ {
			small.Set(x, y0, color.Black)
			small.Set(x, y1, color.Black)
		}
		for y := y0; y <= y1; y++ {
			small.Set(x0, y, color.Black)
			small.Set(x1, y, color.Black)
		}
	}
	text := func(x, y int, s string) {
		d := &font.Drawer{Dst: small, Src: black, Face: basicfont.Face7x13, Dot: fixed.P(x, y)}
		d.DrawString(s)
	}
	rect(8, 6, 100, 40)
	text(16, 20, "SimpleOps")
	text(16, 34, "CODE "+code)
	for y := 41; y < 54; y++ { // 箭头
		small.Set(54, y, color.Black)
	}
	small.Set(53, 52, color.Black)
	small.Set(55, 52, color.Black)
	rect(30, 54, 80, 74)
	text(48, 68, "OK")

	big := image.NewRGBA(image.Rect(0, 0, 640, 320))
	draw.NearestNeighbor.Scale(big, big.Bounds(), small, small.Bounds(), draw.Src, nil)
	var buf bytes.Buffer
	if err := png.Encode(&buf, big); err != nil {
		return nil, err
	}
	return &Image{Data: buf.Bytes(), MIME: "image/png", Width: 640, Height: 320}, nil
}

func preview(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
