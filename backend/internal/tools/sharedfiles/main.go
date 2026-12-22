// 提醒“两个仓库共有的文件不要只改一边”。
//
// SimpleOps Agent 和 SimpleOps Knowledge 是从一个程序拆出来的，账号、数据库、任务队列、文件解析、界面组件等
// 一百来个文件两边各有一份，内容相同或只差几行。只改一边不会有任何报错，修复就漏在另一边了。
//
// shared.txt 记下这些文件现在的内容（哈希）。改了其中一个，go test ./... 会失败并说明要做什么：
//
//  1. 到另一个仓库看同名文件要不要做同样的修改；
//  2. 在这边运行 cd backend && go run ./internal/tools/sharedfiles -update，把 shared.txt 一起提交。
//
// 两个仓库都在手边时，可以直接列出两边现在差在哪，以及该加进名单、该去掉的文件：
//
//	cd backend && go run ./internal/tools/sharedfiles -other ../../simpleops-knowledge
//
// 这个工具本身也是共有的，两边内容一样，shared.txt 各记各的。
package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// 路径都相对仓库根目录，用 / 分隔。这个程序在 backend 目录里运行。
const (
	repoRoot = ".."
	listFile = "backend/internal/tools/sharedfiles/shared.txt"
)

const listHeader = `# 和另一个仓库（SimpleOps Agent / SimpleOps Knowledge）共有的文件，以及它们现在的内容哈希。
# 不要手改哈希：确认另一边也改好（或不用改）以后，运行 cd backend && go run ./internal/tools/sharedfiles -update
# 某个文件以后两边各走各的，就删掉它那一行。说明见同目录的 main.go。
`

// moduleName 是两个仓库各自的模块路径，比较内容时当成一样的。
var moduleName = regexp.MustCompile(`github\.com/zed123-hub/simpleops-(agent|knowledge)`)

func main() {
	update := flag.Bool("update", false, "按现在的内容更新 shared.txt")
	other := flag.String("other", "", "另一个仓库的根目录：列出两边的差别")
	flag.Parse()
	log.SetFlags(0)

	var err error
	switch {
	case *other != "":
		err = compare(repoRoot, *other, *update)
	case *update:
		err = updateList(repoRoot)
	default:
		err = report(repoRoot)
	}
	if err != nil {
		log.Fatal(err)
	}
}

// report 检查名单，有改过的就列出来。
func report(root string) error {
	changed, err := changedFiles(root)
	if err != nil {
		return err
	}
	if len(changed) > 0 {
		return errors.New(reminder(changed))
	}
	log.Print("共有文件和 shared.txt 一致")
	return nil
}

// reminder 是有共有文件改了却没确认时给开发者看的话。
func reminder(changed []string) string {
	return "这些文件和另一个仓库（SimpleOps Agent / SimpleOps Knowledge）共有，内容改了：\n  " +
		strings.Join(changed, "\n  ") +
		"\n请看看另一个仓库的同名文件要不要做同样的修改，然后在这边运行\n" +
		"  cd backend && go run ./internal/tools/sharedfiles -update\n" +
		"并把 shared.txt 一起提交。"
}

// changedFiles 列出名单里内容和记录不一样的文件，不见了的也算。
func changedFiles(root string) ([]string, error) {
	list, err := readList(root)
	if err != nil {
		return nil, err
	}
	var changed []string
	for _, name := range sortedNames(list) {
		data, err := readNormalized(root, name)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			changed = append(changed, name+"（文件不见了）")
		case err != nil:
			return nil, err
		case digest(data) != list[name]:
			changed = append(changed, name)
		}
	}
	return changed, nil
}

// updateList 重新计算名单里每个文件的哈希，不见了的去掉。
func updateList(root string) error {
	list, err := readList(root)
	if err != nil {
		return err
	}
	return writeList(root, sortedNames(list))
}

// compare 列出两个仓库里共有文件的差别，以及该加进名单、该从名单去掉的文件。
// update 为真时按结果更新这边的名单（另一边要到那个仓库里再运行一次）。
func compare(root, other string, update bool) error {
	list, err := readList(root)
	if err != nil {
		return err
	}
	names, err := sourceFiles(root)
	if err != nil {
		return err
	}
	var shared []string
	for _, name := range names {
		theirs, err := readNormalized(other, name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		ours, err := readNormalized(root, name)
		if err != nil {
			return err
		}
		if !similar(ours, theirs) {
			continue
		}
		shared = append(shared, name)
		if n := differentLines(ours, theirs); n > 0 {
			log.Printf("差 %d 行  %s", n, name)
		}
		if _, ok := list[name]; !ok {
			log.Printf("该加进名单  %s", name)
		}
	}
	for _, name := range sortedNames(list) {
		if !slices.Contains(shared, name) {
			log.Printf("该从名单去掉（另一边没有了，或者已经不像了）  %s", name)
		}
	}
	log.Printf("共有 %d 个文件", len(shared))
	if update {
		return writeList(root, shared)
	}
	return nil
}

// sourceFiles 列出参加比较的文件：后端、前端的代码和安装脚本。
// 测试不算（改了代码自然会想到测试）；文档、配置、依赖清单两边本来就各写各的。
func sourceFiles(root string) ([]string, error) {
	kinds := []string{".go", ".ts", ".vue", ".css", ".sh"}
	var names []string
	for _, dir := range []string{"backend", "frontend/src", "deploy"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			name := filepath.ToSlash(rel)
			if slices.Contains(kinds, path.Ext(name)) && !strings.HasSuffix(name, "_test.go") {
				names = append(names, name)
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("列出 %s 里的文件失败：%w", dir, err)
		}
	}
	return names, nil
}

// similar 判断两个同名文件是不是同一份代码：较短的那个，八成以上的行另一个里也有。
// 按较短的算，是因为常见的差别是一边比另一边多几个函数。
func similar(a, b []byte) bool {
	la, lb := codeLines(a), codeLines(b)
	return commonLines(la, lb)*10 >= min(len(la), len(lb))*8
}

// differentLines 数两个文件里对不上的行（多的、少的都算）。只有行的顺序不同时也报 1，免得当成一样。
func differentLines(a, b []byte) int {
	if bytes.Equal(a, b) {
		return 0
	}
	la, lb := codeLines(a), codeLines(b)
	return max(1, len(la)+len(lb)-2*commonLines(la, lb))
}

// codeLines 是去掉空行、只有括号的行以后剩下的行。
func codeLines(data []byte) []string {
	var lines []string
	for line := range strings.Lines(string(data)) {
		if line = strings.TrimSpace(line); len(line) > 2 {
			lines = append(lines, line)
		}
	}
	return lines
}

// commonLines 数两边都有的行，重复的行按出现次数算。
func commonLines(a, b []string) int {
	count := map[string]int{}
	for _, line := range a {
		count[line]++
	}
	n := 0
	for _, line := range b {
		if count[line] > 0 {
			count[line]--
			n++
		}
	}
	return n
}

// readNormalized 读文件，把两个仓库必然不同的地方抹平：模块路径、Windows 检出时换成的 CRLF。
func readNormalized(root, name string) ([]byte, error) {
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
	if err != nil {
		return nil, err
	}
	data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	return moduleName.ReplaceAll(data, []byte("MODULE")), nil
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:8])
}

// readList 读名单：路径到哈希。
func readList(root string) (map[string]string, error) {
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(listFile)))
	if err != nil {
		return nil, fmt.Errorf("读共有文件的名单失败：%w", err)
	}
	list := map[string]string{}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		sum, name, ok := strings.Cut(line, "  ")
		if !ok {
			return nil, fmt.Errorf("%s 里这一行看不懂：%q", listFile, line)
		}
		list[name] = sum
	}
	return list, scanner.Err()
}

// writeList 按现在的内容写名单。
func writeList(root string, names []string) error {
	var b strings.Builder
	b.WriteString(listHeader)
	n := 0
	for _, name := range names {
		data, err := readNormalized(root, name)
		if errors.Is(err, fs.ErrNotExist) {
			log.Printf("文件不见了，从名单里去掉：%s", name)
			continue
		}
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "%s  %s\n", digest(data), name)
		n++
	}
	if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(listFile)), []byte(b.String()), 0o644); err != nil {
		return fmt.Errorf("写共有文件的名单失败：%w", err)
	}
	log.Printf("已更新 %s：%d 个文件", listFile, n)
	return nil
}

func sortedNames(list map[string]string) []string {
	names := make([]string, 0, len(list))
	for name := range list {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}
