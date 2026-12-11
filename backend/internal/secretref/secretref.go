// Package secretref 负责把“凭据引用”换成真正的凭据。
//
// 为什么要有“引用”这一层？
//
//	资源登记文件（inventory.json）和服务配置文件（config.yaml）经常会被复制、
//	分享、提交到代码仓库。如果里面直接写密码，很容易泄露。
//	所以这两个文件里只写“去哪里拿密码”，真正的密码放在环境变量或单独的文件里。
//
// 支持两种写法：
//
//	env:变量名     —— 从环境变量读取，例如 env:SIMPLEOPS_GRAFANA_PASSWORD
//	file:文件路径   —— 从文件读取（去掉首尾空白），例如 file:/etc/simpleops-agent/credentials/vm-01_ed25519
//
// 故意不支持直接写明文，写了会在校验时报错。
package secretref

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

// 两种引用的前缀。
const (
	prefixEnv  = "env:"
	prefixFile = "file:"
)

// ErrEmptyRef 表示没有填写引用。调用方可以据此判断“这个凭据本来就是可选的”。
var ErrEmptyRef = errors.New("凭据引用为空")

// Validate 只检查引用的写法是否正确，不去真正读取凭据。
// 用于启动时快速发现配置错误（例如有人把明文密码写进了 JSON）。
func Validate(ref string) error {
	switch {
	case ref == "":
		return ErrEmptyRef
	case strings.HasPrefix(ref, prefixEnv):
		if strings.TrimPrefix(ref, prefixEnv) == "" {
			return fmt.Errorf("凭据引用 %q 缺少环境变量名", ref)
		}
		return nil
	case strings.HasPrefix(ref, prefixFile):
		if strings.TrimPrefix(ref, prefixFile) == "" {
			return fmt.Errorf("凭据引用 %q 缺少文件路径", ref)
		}
		return nil
	default:
		// 注意：错误信息里不能回显 ref 本身，因为它可能就是被误填的明文密码。
		return errors.New("凭据引用必须以 env: 或 file: 开头，不能直接填写明文密码")
	}
}

// Resolve 读取引用指向的真实凭据。
// 返回的字符串是敏感信息：调用方不要打印、不要写日志、不要发给大模型。
func Resolve(ref string) (string, error) {
	if err := Validate(ref); err != nil {
		return "", err
	}

	if strings.HasPrefix(ref, prefixEnv) {
		name := strings.TrimPrefix(ref, prefixEnv)
		value, ok := os.LookupEnv(name)
		if !ok || value == "" {
			return "", fmt.Errorf("环境变量 %s 未设置或为空", name)
		}
		return value, nil
	}

	path := strings.TrimPrefix(ref, prefixFile)
	content, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("读取凭据文件 %s 失败: %w", path, err)
	}
	value := strings.TrimSpace(string(content))
	if value == "" {
		return "", fmt.Errorf("凭据文件 %s 是空的", path)
	}
	return value, nil
}

// ResolveOptional 和 Resolve 一样，但引用为空时返回空字符串而不是错误。
// 适合“可以不配”的凭据，例如安装令牌在开发环境可以留空。
func ResolveOptional(ref string) (string, error) {
	if ref == "" {
		return "", nil
	}
	return Resolve(ref)
}
