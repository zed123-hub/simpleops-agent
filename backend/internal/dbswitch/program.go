package dbswitch

import "github.com/zed123-hub/simpleops-agent/internal/storage"

// Program 说明是哪个程序在换库：Agent 和知识库平台各有自己的库名、迁移脚本，知识库平台还要 pgvector。
// 测试新地址时按它检查“是不是这个程序的库”、表结构版本和同名表。
type Program struct {
	Name       string      // 页面上显示的名字
	Database   string      // 程序自己的库名（地址里没写库名时用它）
	NeedVector bool        // 知识库平台要 pgvector
	Set        storage.Set // 程序自己的迁移脚本
}

// AgentProgram 是 SimpleOps Agent（simpleops-server）。
var AgentProgram = Program{Name: "SimpleOps Agent", Database: storage.AgentDatabase, Set: storage.AgentSet}

// program 返回 Switcher 换的是哪个程序的库（没设时是 Agent）。
func (s *Switcher) program() Program {
	if s.Program.Database == "" {
		return AgentProgram
	}
	return s.Program
}
