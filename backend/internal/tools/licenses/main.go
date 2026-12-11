// 生成 THIRD_PARTY_LICENSES：列出编进安装包的第三方组件，以及它们的许可证原文。
//
//	cd backend && go run ./internal/tools/licenses -o ../THIRD_PARTY_LICENSES
//
// 依赖变了（改了 go.mod 或 frontend/package.json）就重新运行一次，把生成的文件一起提交；
// CI 会检查这个文件是不是最新的。运行前要先在 frontend 里执行过 npm ci。
//
// 清单的范围是“真正随安装包发出去的东西”：
//   - 后端：go list -deps 列出的、编进程序的模块。只有测试用到的模块不算。
//   - 前端：package-lock.json 里不是开发依赖、也不是可选依赖的包。构建工具（vite 等）不算。
//
// 原文完全相同的许可证（例如很多模块共用的 Apache-2.0）只印一次，上面列出用它的所有组件。
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// component 是一个第三方组件。
type component struct {
	Kind    string   // “Go 模块”或“npm 包”
	Name    string   // 模块路径或包名
	Version string   // 版本号
	License string   // 许可证的简称（SPDX 写法），认不出来时是“见原文”
	Texts   []string // 许可证和 NOTICE 文件的原文，一个文件一段
}

// licenseFile 匹配包根目录下的许可证、版权声明文件：LICENSE、LICENCE.md、COPYING、NOTICE.txt……
var licenseFile = regexp.MustCompile(`(?i)^(licen[sc]e|copying|notice)([.-].*)?$`)

func main() {
	out := flag.String("o", "../THIRD_PARTY_LICENSES", "生成的文件")
	frontend := flag.String("frontend", "../frontend", "前端目录（里面要有 node_modules）")
	flag.Parse()
	log.SetFlags(0)

	components := append(goModules(), npmPackages(*frontend)...)
	components = append(components, goRuntime())
	sort.Slice(components, func(i, j int) bool {
		a, b := components[i], components[j]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		return a.Name < b.Name
	})

	missing := 0
	for _, c := range components {
		if len(c.Texts) == 0 {
			missing++
			log.Printf("注意：%s %s 的包里没有许可证文件，清单里只写了许可证名称", c.Name, c.Version)
		}
	}
	if err := os.WriteFile(*out, render(components), 0o644); err != nil {
		log.Fatalf("写 %s 失败：%v", *out, err)
	}
	log.Printf("已生成 %s：%d 个组件（%d 个没有附许可证文件）", *out, len(components), missing)
}

// goModules 列出编进三个程序（cmd/ 下面）的第三方 Go 模块。
func goModules() []component {
	const format = `{{with .Module}}{{if not .Main}}{{.Path}}	{{.Version}}	{{.Dir}}{{end}}{{end}}`
	lines := run(".", "go", "list", "-deps", "-f", format, "./cmd/...")
	var list []component
	for _, line := range unique(lines) {
		parts := strings.Split(line, "\t")
		if len(parts) != 3 {
			continue
		}
		texts := readLicenses(parts[2])
		license := guessLicense(texts)
		if len(texts) == 0 {
			license = headerLicense(parts[2])
		}
		list = append(list, component{Kind: "Go 模块", Name: parts[0], Version: parts[1], License: license, Texts: texts})
	}
	return list
}

// goRuntime 是 Go 自己的标准库和运行时：它们也编进了程序。不写具体版本，免得换一个小版本编译清单就变。
func goRuntime() component {
	// 问 go 命令要它自己的安装目录（runtime.GOROOT 记的是编译这个工具时的目录，换台机器就不对了）。
	root, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		log.Fatalf("找不到 Go 的安装目录（go env GOROOT）：%v", err)
	}
	texts := readLicenses(strings.TrimSpace(string(root)))
	return component{Kind: "Go 模块", Name: "Go 标准库和运行时", Version: "随编译用的 Go 版本", License: guessLicense(texts), Texts: texts}
}

// npmPackages 列出打包进网页的 npm 依赖（含间接依赖）。
// 名单从 package-lock.json 里取，不看这台机器实际装了什么：锁文件在哪台机器上都一样，
// 而按操作系统装的可选原生包（optional）每台机器不同，它们也不会打进网页。
func npmPackages(frontend string) []component {
	var lock struct {
		Packages map[string]struct {
			Version     string          `json:"version"`
			License     json.RawMessage `json:"license"`
			Dev         bool            `json:"dev"`
			Optional    bool            `json:"optional"`
			DevOptional bool            `json:"devOptional"`
		} `json:"packages"`
	}
	raw, err := os.ReadFile(filepath.Join(frontend, "package-lock.json"))
	if err != nil || json.Unmarshal(raw, &lock) != nil {
		log.Fatalf("读不了 %s 里的 package-lock.json：%v", frontend, err)
	}
	var list []component
	seen := map[string]bool{}
	for path, pkg := range lock.Packages {
		at := strings.LastIndex(path, "node_modules/")
		if at < 0 || pkg.Dev || pkg.Optional || pkg.DevOptional {
			continue // 前端项目自己、构建工具、可选原生包
		}
		name := path[at+len("node_modules/"):]
		if key := name + "@" + pkg.Version; seen[key] {
			continue
		} else {
			seen[key] = true
		}
		dir := filepath.Join(frontend, filepath.FromSlash(path))
		if _, err := os.Stat(filepath.Join(dir, "package.json")); err != nil {
			log.Fatalf("%s 没有安装，先在 frontend 里运行 npm ci", path)
		}
		texts := readLicenses(dir)
		license := npmLicense(pkg.License)
		if license == "" {
			license = guessLicense(texts)
		}
		list = append(list, component{Kind: "npm 包", Name: name, Version: pkg.Version, License: license, Texts: texts})
	}
	return list
}

// npmLicense 取锁文件里记的 license：一般是字符串，老包可能写成 {"type": "MIT"}。
func npmLicense(raw json.RawMessage) string {
	var name string
	if json.Unmarshal(raw, &name) == nil {
		return name
	}
	var object struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(raw, &object)
	return object.Type
}

// readLicenses 读出目录第一层的许可证、NOTICE 文件，按文件名排序，换行统一成 \n。
func readLicenses(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var texts []string
	for _, entry := range entries {
		if entry.IsDir() || !licenseFile.MatchString(entry.Name()) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		text := strings.TrimSpace(strings.ReplaceAll(string(raw), "\r\n", "\n"))
		if text != "" {
			texts = append(texts, text)
		}
	}
	return texts
}

// guessLicense 从原文里认出常见的许可证，一个包带几份就都列出来。认不出来就让读者直接看原文，不乱猜。
func guessLicense(texts []string) string {
	var names []string
	for _, text := range texts {
		if name := recognize(text); name != "" {
			names = append(names, name)
		}
	}
	switch names = unique(names); len(names) {
	case 0:
		if len(texts) == 0 {
			return "包里没有附许可证文件"
		}
		return "见原文"
	default:
		return strings.Join(names, " + ")
	}
}

// recognize 认一段许可证原文，认不出来返回空（NOTICE 之类的文件也返回空）。
func recognize(text string) string {
	flat := strings.Join(strings.Fields(text), " ") // 原文里的换行位置各不相同，先压成一行再找
	switch {
	case strings.Contains(flat, "Apache License") && strings.Contains(flat, "Version 2.0") && strings.Contains(flat, "TERMS AND CONDITIONS"):
		return "Apache-2.0"
	case strings.Contains(flat, "Mozilla Public License Version 2.0"):
		return "MPL-2.0"
	case strings.Contains(flat, "Permission is hereby granted, free of charge"):
		return "MIT"
	case strings.Contains(flat, "Permission to use, copy, modify, and/or distribute this software"):
		return "ISC"
	case strings.Contains(flat, "Redistribution and use in source and binary forms"):
		if strings.Contains(flat, "Neither the name") || strings.Contains(flat, "may be used to endorse") {
			return "BSD-3-Clause"
		}
		return "BSD-2-Clause"
	}
	return ""
}

// headerLicense 用在模块自己没带许可证文件的时候（大仓库里的子模块常这样，许可证放在仓库根目录）：
// 看源文件头部的声明。只认最常见的 Apache-2.0 写法，别的如实说没有。
func headerLicense(dir string) string {
	files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		head := string(raw[:min(len(raw), 2000)])
		if strings.Contains(head, "Licensed under the Apache License, Version 2.0") {
			return "Apache-2.0，声明在源文件头部，模块里没有单独的许可证文件"
		}
	}
	return "包里没有附许可证文件"
}

// render 排出整份文件：先是清单，再是许可证原文（相同的原文合并）。
func render(components []component) []byte {
	var b bytes.Buffer
	b.WriteString("SimpleOps Agent 使用的第三方组件\n")
	b.WriteString("================================\n\n")
	b.WriteString("SimpleOps Agent 自己按 Apache License 2.0 发布（见 LICENSE）。\n")
	b.WriteString("安装包里还包含下面这些第三方组件，它们各自按自己的许可证发布，原文附在清单后面。\n")
	b.WriteString("这个文件由 backend/internal/tools/licenses 生成，不要手改。\n\n")

	b.WriteString("组件清单\n--------\n\n")
	for _, c := range components {
		fmt.Fprintf(&b, "%s  %s  %s  （%s）\n", c.Kind, c.Name, c.Version, c.License)
	}

	// 原文相同的合并：记下每段原文被哪些组件用到，按第一次出现的顺序输出。
	users := map[[32]byte][]string{}
	var order [][32]byte
	text := map[[32]byte]string{}
	for _, c := range components {
		for _, t := range c.Texts {
			key := sha256.Sum256([]byte(t))
			if _, ok := users[key]; !ok {
				order = append(order, key)
				text[key] = t
			}
			users[key] = append(users[key], c.Name+" "+c.Version)
		}
	}
	b.WriteString("\n\n许可证原文\n----------\n")
	for _, key := range order {
		b.WriteString("\n" + strings.Repeat("=", 80) + "\n")
		b.WriteString("适用于：\n")
		for _, user := range unique(users[key]) {
			b.WriteString("  " + user + "\n")
		}
		b.WriteString(strings.Repeat("=", 80) + "\n\n")
		b.WriteString(text[key] + "\n")
	}
	return b.Bytes()
}

// run 在 dir 里运行一条命令，返回输出的非空行。命令失败就退出。
func run(dir, name string, args ...string) []string {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		log.Fatalf("运行 %s %s 失败：%v", name, strings.Join(args, " "), err)
	}
	var lines []string
	for _, line := range strings.Split(string(out), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// unique 去掉重复的行，保持原来的顺序。
func unique(lines []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, line := range lines {
		if !seen[line] {
			seen[line] = true
			out = append(out, line)
		}
	}
	return out
}
