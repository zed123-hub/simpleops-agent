package rag

import (
	"archive/zip"
	"bytes"
	"sort"
	"strings"
	"testing"
)

// 这个文件里的测试不需要数据库。

func buildZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for name, content := range files {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		f.Write([]byte(content))
	}
	w.Close()
	return buf.Bytes()
}

func TestTokenize(t *testing.T) {
	got := strings.Join(tokenize("磁盘满了 node_exporter 10.0.0.1"), " ")
	for _, want := range []string{"磁盘", "盘满", "满了", "node_exporter", "node", "exporter", "10.0.0.1"} {
		if !strings.Contains(" "+got+" ", " "+want+" ") {
			t.Errorf("分词结果里应该有 %q：%s", want, got)
		}
	}
	vec := buildTSVector("磁盘", "磁盘满")
	if !strings.Contains(vec, "'磁盘':1A,2") {
		t.Errorf("标题里的词要带 A 权重和位置：%s", vec)
	}
	if q := buildTSQuery("it's ok"); !strings.Contains(q, `'it''s'`) && !strings.Contains(q, `'it'`) {
		t.Errorf("单引号要转义：%s", q)
	}
}

func TestDetectSensitive(t *testing.T) {
	content := strings.Join([]string{
		"普通的一行",
		"password: hunter2hunter2",
		"连接串 postgres://app:S3cret@db:5432/app",
		"key AKIAIOSFODNN7EXAMPLE",
		"password: <your-password>", // 占位符不算
	}, "\n")
	findings, masked := DetectSensitive(content)
	if len(findings) != 3 {
		t.Fatalf("应该发现 3 处敏感信息，实际 %+v", findings)
	}
	for _, secret := range []string{"hunter2hunter2", "S3cret", "AKIAIOSFODNN7EXAMPLE"} {
		if strings.Contains(masked, secret) {
			t.Errorf("打码后不应该还有 %q：%s", secret, masked)
		}
		for _, f := range findings {
			if strings.Contains(f.Preview, secret) {
				t.Errorf("预览里不应该有原文 %q", secret)
			}
		}
	}
	if !strings.Contains(masked, "<your-password>") {
		t.Error("占位符不应该被打码")
	}
}

func TestWalkZip(t *testing.T) {
	data := buildZip(t, map[string]string{
		"手册/磁盘.md":         "内容",
		"../evil.md":       "越界",
		"__MACOSX/._磁盘.md": "垃圾",
		"图片.png":           "x",
		"演示.mp4":           "x",
	})
	var files []UploadedFile
	skipped, err := WalkZip(bytes.NewReader(data), int64(len(data)), func(f UploadedFile) { files = append(files, f) })
	if err != nil {
		t.Fatal(err)
	}
	// 图片交给上传时的解析判断（配置了图片理解模型才收），视频直接跳过。buildZip 用 map，压缩包里的顺序不固定，按名字排好再比。
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	if len(files) != 2 || files[0].Name != "图片.png" || files[1].Name != "手册/磁盘.md" {
		t.Fatalf("应该导入 手册/磁盘.md 和 图片.png：%+v", files)
	}
	if len(skipped) < 2 {
		t.Fatalf("越界路径和不支持的文件要列在跳过里：%+v", skipped)
	}
}

func TestFuseRRF(t *testing.T) {
	fused := fuseRRF([]rankedList{
		{name: "keyword", ids: []uint{1, 2, 3}},
		{name: "vector", ids: []uint{3, 4, 1}},
	})
	// 1 在两路分别排第 1、3；3 排第 3、1：分数相同，按先出现的顺序；都比只在一路出现的高。
	if fused[0].id != 1 || fused[1].id != 3 || len(fused[0].matchedBy) != 2 {
		t.Fatalf("两路都命中的应该排在前面：%+v", fused)
	}
}

func TestChunkerHardLimit(t *testing.T) {
	long := strings.Repeat("很长的一行没有空行。\n", 600) // 约 6000 字，没有空行
	chunks := splitIntoChunks(long)
	if len(chunks) < 2 {
		t.Fatalf("没有空行的超长内容也要切开，实际 %d 段", len(chunks))
	}
	for _, c := range chunks {
		if n := len([]rune(c.Content)); n > hardLimitRunes+50 {
			t.Fatalf("每段不应该超过约 %d 字，实际 %d", hardLimitRunes, n)
		}
	}
}

// 工具输出打码只打机密，不打个人信息（输出里的长数字多是字节数、时间戳）。
func TestMaskSecrets(t *testing.T) {
	in := "DB_PASSWORD=Hunter2xyz\nexport TOKEN: ghp_abcdefghijklmnopqrstuvwxyz0123456789\nrx_bytes 13912345678\nuser zhangsan"
	out, n := MaskSecrets(in)
	if n != 2 || strings.Contains(out, "Hunter2xyz") || strings.Contains(out, "ghp_abcdefghijklmnop") {
		t.Fatalf("密码和令牌应打码（2 处），得到 %d：%s", n, out)
	}
	if !strings.Contains(out, "13912345678") || !strings.Contains(out, "user zhangsan") {
		t.Fatalf("个人信息规则不应用在工具输出上：%s", out)
	}
	if out, n := MaskSecrets("load average: 0.15, 0.20"); n != 0 || out != "load average: 0.15, 0.20" {
		t.Fatalf("没有机密时原样返回：%d %s", n, out)
	}
}
