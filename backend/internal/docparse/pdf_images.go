package docparse

import (
	"bytes"
	"compress/zlib"
	"encoding/ascii85"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"

	"github.com/carlos7ags/folio/core"
	"github.com/carlos7ags/folio/reader"
	"golang.org/x/image/ccitt"
)

// PDF 里的图片（图片 XObject）：给图片理解用，扫描件的每一页通常就是一张大图。
//
// folio 读流的时候已经解开了 FlateDecode / ASCII85Decode（前面几道没解开的见 pdfImageFilter）；剩下几种情况：
//   - DCTDecode：流里就是 JPEG 文件，原样拿出来；
//   - CCITTFaxDecode：黑白传真格式（黑白扫描件常见），用 x/image/ccitt 解成灰度图再存 PNG；
//   - 没有压缩（或已解开）的像素：按颜色空间（灰度、RGB、CMYK、ICC、索引色）拼成图片再存 PNG；
//   - JPXDecode（JPEG 2000）、JBIG2Decode：Go 里没有解码器，不识别（提示里会说有几张读不出来）。
// 蒙版（ImageMask）不是内容，跳过。

var errPDFImageUnsupported = errors.New("PDF 图片的编码方式不支持")

// pdfPageImages 记下一页上画了哪些图片 XObject（按名字去重，保持出现顺序），返回读取函数。
type pdfPageImages struct {
	doc   *reader.PdfReader
	index int // 第几页（从 0 开始）
	// 同一页的图片挨着读，资源字典缓存一下，不用每张图都重新取一遍。
	res *core.PdfDictionary
}

func (p *pdfPageImages) loader(name string) func() ([]byte, error) {
	return func() ([]byte, error) {
		if p.res == nil {
			page, err := p.doc.Page(p.index)
			if err != nil {
				return nil, err
			}
			if p.res, err = page.Resources(); err != nil {
				return nil, err
			}
		}
		xobjects, ok := p.resolve(p.res.Get("XObject")).(*core.PdfDictionary)
		if !ok {
			return nil, errPDFImageUnsupported
		}
		stream, ok := p.resolve(xobjects.Get(name)).(*core.PdfStream)
		if !ok {
			return nil, errPDFImageUnsupported
		}
		return pdfImageBytes(stream, p.resolve)
	}
}

func (p *pdfPageImages) resolve(obj core.PdfObject) core.PdfObject {
	if obj == nil {
		return nil
	}
	resolved, err := p.doc.ResolveObject(obj)
	if err != nil {
		return nil
	}
	return resolved
}

// pdfImageBytes 把一个图片 XObject 变成能识别的图片文件（JPEG 原样，其余存 PNG）。
func pdfImageBytes(stream *core.PdfStream, resolve func(core.PdfObject) core.PdfObject) ([]byte, error) {
	dict := stream.Dict
	if name(resolve(dict.Get("Subtype"))) != "Image" {
		return nil, errPDFImageUnsupported // Form XObject 等
	}
	if b, ok := resolve(dict.Get("ImageMask")).(*core.PdfBoolean); ok && b.Bool() {
		return nil, errPDFImageUnsupported
	}
	width, height := intOf(resolve(dict.Get("Width"))), intOf(resolve(dict.Get("Height")))
	if width <= 0 || height <= 0 || width*height > maxImagePixels {
		return nil, errPDFImageUnsupported
	}
	filter, data, err := pdfImageFilter(stream, resolve)
	if err != nil {
		return nil, err
	}
	switch filter {
	case "":
		// 已经解开的像素
	case "DCTDecode":
		return data, nil
	case "CCITTFaxDecode":
		return pdfCCITT(data, width, height, pdfLastParms(resolve(dict.Get("DecodeParms")), resolve))
	default:
		return nil, errPDFImageUnsupported
	}
	img, err := pdfRawImage(data, width, height, intOf(resolve(dict.Get("BitsPerComponent"))),
		resolve(dict.Get("ColorSpace")), resolve)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// pdfCCITT 解黑白传真格式（K<0 是 Group 4，K=0 是 Group 3 一维；Group 3 二维不支持）。
func pdfCCITT(data []byte, width, height int, parms *core.PdfDictionary) ([]byte, error) {
	k := 0
	columns := 1728
	if parms != nil {
		k = intOf(parms.Get("K"))
		if c := intOf(parms.Get("Columns")); c > 0 {
			columns = c
		}
	}
	sf := ccitt.Group3
	switch {
	case k < 0:
		sf = ccitt.Group4
	case k > 0:
		return nil, errPDFImageUnsupported
	}
	if columns != width {
		width = columns
	}
	img := image.NewGray(image.Rect(0, 0, width, height))
	if err := ccitt.DecodeIntoGray(img, bytes.NewReader(data), ccitt.MSB, sf, &ccitt.Options{Align: false}); err != nil {
		return nil, fmt.Errorf("黑白扫描图解码失败：%w", err)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// pdfRawImage 按颜色空间把像素拼成图片。支持 1/8 位灰度、8 位 RGB、8 位 CMYK、ICC（按分量数）、8 位索引色。
func pdfRawImage(data []byte, width, height, bpc int, cs core.PdfObject, resolve func(core.PdfObject) core.PdfObject) (image.Image, error) {
	if bpc == 0 {
		bpc = 8
	}
	space, comps, palette := pdfColorSpace(cs, resolve)
	if comps == 0 {
		return nil, errPDFImageUnsupported
	}
	rowBytes := (width*comps*bpc + 7) / 8
	if len(data) < rowBytes*height {
		return nil, errors.New("PDF 图片数据不完整")
	}
	rect := image.Rect(0, 0, width, height)
	switch {
	case space == "Indexed" && bpc == 8:
		img := image.NewRGBA(rect)
		for y := 0; y < height; y++ {
			row := data[y*rowBytes:]
			for x := 0; x < width; x++ {
				i := int(row[x])
				if i < len(palette) {
					img.Set(x, y, palette[i])
				}
			}
		}
		return img, nil
	case comps == 1 && bpc == 8:
		img := image.NewGray(rect)
		for y := 0; y < height; y++ {
			copy(img.Pix[y*img.Stride:y*img.Stride+width], data[y*rowBytes:])
		}
		return img, nil
	case comps == 1 && bpc == 1:
		img := image.NewGray(rect)
		for y := 0; y < height; y++ {
			row := data[y*rowBytes:]
			for x := 0; x < width; x++ {
				if row[x/8]&(0x80>>(x%8)) != 0 {
					img.Pix[y*img.Stride+x] = 0xFF
				}
			}
		}
		return img, nil
	case comps == 3 && bpc == 8:
		img := image.NewRGBA(rect)
		for y := 0; y < height; y++ {
			row := data[y*rowBytes:]
			for x := 0; x < width; x++ {
				o := y*img.Stride + x*4
				img.Pix[o], img.Pix[o+1], img.Pix[o+2], img.Pix[o+3] = row[x*3], row[x*3+1], row[x*3+2], 0xFF
			}
		}
		return img, nil
	case comps == 4 && bpc == 8:
		img := image.NewCMYK(rect)
		for y := 0; y < height; y++ {
			copy(img.Pix[y*img.Stride:y*img.Stride+width*4], data[y*rowBytes:])
		}
		return img, nil
	}
	return nil, errPDFImageUnsupported
}

// pdfColorSpace 返回颜色空间的名字、每个像素几个分量，索引色另外返回调色板。
func pdfColorSpace(cs core.PdfObject, resolve func(core.PdfObject) core.PdfObject) (string, int, []color.Color) {
	switch v := cs.(type) {
	case *core.PdfName:
		switch v.Value {
		case "DeviceGray", "CalGray", "G":
			return v.Value, 1, nil
		case "DeviceRGB", "CalRGB", "RGB":
			return v.Value, 3, nil
		case "DeviceCMYK", "CMYK":
			return v.Value, 4, nil
		}
	case *core.PdfArray:
		if v.Len() == 0 {
			return "", 0, nil
		}
		switch name(resolve(v.At(0))) {
		case "ICCBased":
			if v.Len() > 1 {
				if s, ok := resolve(v.At(1)).(*core.PdfStream); ok {
					n := intOf(resolve(s.Dict.Get("N")))
					return "ICCBased", n, nil
				}
			}
		case "CalGray":
			return "CalGray", 1, nil
		case "CalRGB":
			return "CalRGB", 3, nil
		case "Indexed":
			if v.Len() < 4 {
				return "", 0, nil
			}
			_, baseComps, _ := pdfColorSpace(resolve(v.At(1)), resolve)
			var lookup []byte
			switch l := resolve(v.At(3)).(type) {
			case *core.PdfString:
				lookup = []byte(l.Text())
			case *core.PdfStream:
				lookup = l.Data
			}
			if baseComps != 3 && baseComps != 1 {
				return "", 0, nil
			}
			var palette []color.Color
			for i := 0; i+baseComps <= len(lookup); i += baseComps {
				if baseComps == 3 {
					palette = append(palette, color.RGBA{lookup[i], lookup[i+1], lookup[i+2], 0xFF})
				} else {
					palette = append(palette, color.Gray{lookup[i]})
				}
			}
			return "Indexed", 1, palette
		}
	}
	return "", 0, nil
}

// pdfImageFilter 返回图片最后一道“图片格式”的压缩方式和它前面几道解开后的数据。
// folio 只解 FlateDecode / ASCII85Decode / ASCIIHexDecode：全是这几种时流里已经是像素；
// 遇到别的（例如 [/ASCII85Decode /DCTDecode]）它整段原样返回，前面几道要自己解。
func pdfImageFilter(stream *core.PdfStream, resolve func(core.PdfObject) core.PdfObject) (string, []byte, error) {
	var filters []string
	switch v := resolve(stream.Dict.Get("Filter")).(type) {
	case *core.PdfName:
		filters = []string{v.Value}
	case *core.PdfArray:
		for i := 0; i < v.Len(); i++ {
			filters = append(filters, name(resolve(v.At(i))))
		}
	}
	if len(filters) == 0 || allGeneric(filters) {
		return "", stream.Data, nil
	}
	last, prefix := filters[len(filters)-1], filters[:len(filters)-1]
	if !allGeneric(prefix) {
		return "", nil, errPDFImageUnsupported
	}
	data := stream.Data
	for _, f := range prefix {
		var err error
		if data, err = genericDecode(f, data); err != nil {
			return "", nil, fmt.Errorf("%w：%v", errPDFImageUnsupported, err)
		}
	}
	return last, data, nil
}

func allGeneric(filters []string) bool {
	for _, f := range filters {
		if f != "FlateDecode" && f != "ASCII85Decode" && f != "ASCIIHexDecode" {
			return false
		}
	}
	return true
}

// genericDecode 解一道通用压缩（只用在图片格式压缩前面那几道上，图片本身最大 40M 像素）。
func genericDecode(filter string, data []byte) ([]byte, error) {
	switch filter {
	case "FlateDecode":
		r, err := zlib.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		defer r.Close()
		return io.ReadAll(io.LimitReader(r, maxImagePixels*4))
	case "ASCII85Decode":
		data = bytes.TrimSpace(data)
		data = bytes.TrimPrefix(data, []byte("<~"))
		if i := bytes.Index(data, []byte("~>")); i >= 0 {
			data = data[:i]
		}
		out := make([]byte, 4*len(data)+4) // 5 个字符解出 4 个字节，“z”一个字符解出 4 个 0
		n, _, err := ascii85.Decode(out, data, true)
		if err != nil {
			return nil, err
		}
		return out[:n], nil
	case "ASCIIHexDecode":
		var clean []byte
		for _, c := range data {
			if c == '>' {
				break
			}
			if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') {
				clean = append(clean, c)
			}
		}
		if len(clean)%2 == 1 {
			clean = append(clean, '0')
		}
		out := make([]byte, len(clean)/2)
		_, err := hex.Decode(out, clean)
		return out, err
	}
	return nil, errPDFImageUnsupported
}

// pdfLastParms 取最后一道压缩的参数（DecodeParms 可能是字典，也可能是和 Filter 对应的数组）。
func pdfLastParms(obj core.PdfObject, resolve func(core.PdfObject) core.PdfObject) *core.PdfDictionary {
	if arr, ok := obj.(*core.PdfArray); ok && arr.Len() > 0 {
		return dictOf(resolve(arr.At(arr.Len()-1)), resolve)
	}
	return dictOf(obj, resolve)
}

func name(obj core.PdfObject) string {
	if n, ok := obj.(*core.PdfName); ok {
		return n.Value
	}
	return ""
}

func intOf(obj core.PdfObject) int {
	if n, ok := obj.(*core.PdfNumber); ok {
		return n.IntValue()
	}
	return 0
}

func dictOf(obj core.PdfObject, resolve func(core.PdfObject) core.PdfObject) *core.PdfDictionary {
	switch v := obj.(type) {
	case *core.PdfDictionary:
		return v
	case *core.PdfArray:
		if v.Len() > 0 {
			if d, ok := resolve(v.At(0)).(*core.PdfDictionary); ok {
				return d
			}
		}
	}
	return nil
}
