// Package kbapi 是 Agent 和自家知识库平台（SimpleOps Knowledge，另一个仓库 simpleops-knowledge）之间
// 来回传的数据结构：知识库平台的 HTTP 接口和 MCP 检索结果按这些格式解析。
//
// 知识库平台是单独安装的程序，Agent 不编进它的代码，只按接口约定说话。约定写在仓库根目录的
// contract/knowledge-api.json（两个仓库各放一份一模一样的），本包的 contract_test.go 用它核对：
// 改了字段名或类型，测试会失败。改接口时先改那份样例，两边测试都通过，再把文件复制到另一个仓库。
//
// 这里只放 Agent 用得到的字段；知识库平台多给的字段解析时忽略。
package kbapi
