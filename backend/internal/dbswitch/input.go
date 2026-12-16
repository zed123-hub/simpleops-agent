package dbswitch

import (
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/zed123-hub/simpleops-agent/internal/storage"
)

// Input 是页面上填的新地址：要么整串连接串（URL），要么分项填。分项时由这里拼成连接串，
// 账号、密码里的特殊字符会正确转义。
type Input struct {
	URL      string `json:"url"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Database string `json:"database"`
	User     string `json:"user"`
	Password string `json:"password"`
	SSLMode  string `json:"sslmode"` // disable / prefer / require / verify-ca / verify-full，空 = prefer
}

var sslModes = map[string]bool{"disable": true, "allow": true, "prefer": true, "require": true, "verify-ca": true, "verify-full": true}

// ConnString 返回 Agent 用的连接串（库名不填就是 simpleops）。
func (in Input) ConnString() (string, error) { return in.ConnStringFor(storage.AgentDatabase) }

// ConnStringFor 返回连接串；分项填写时库名不填就用 defaultDB（知识库平台是 simpleops_knowledge）。
// 整串填的连接串原样返回（没写库名时由 storage.Open 补上程序自己的库名）。
func (in Input) ConnStringFor(defaultDB string) (string, error) {
	if u := strings.TrimSpace(in.URL); u != "" {
		if _, err := Describe(u); err != nil {
			return "", err
		}
		return u, nil
	}
	host := strings.TrimSpace(in.Host)
	switch {
	case host == "":
		return "", errors.New("请填主机（IP、域名或数据库集群的 VIP）")
	case strings.ContainsAny(host, "/@?# "):
		return "", errors.New("主机里不能有 / @ ? # 或空格：只填 IP、域名或 VIP，端口单独填")
	case strings.TrimSpace(in.User) == "":
		return "", errors.New("请填账号")
	}
	// 库名不填就用程序自己的库名；库不存在时连接时会自动建（账号要有建库权限）。
	if strings.TrimSpace(in.Database) == "" {
		in.Database = defaultDB
	}
	port := in.Port
	if port == 0 {
		port = 5432
	}
	if port < 1 || port > 65535 {
		return "", errors.New("端口应该在 1～65535 之间")
	}
	mode := strings.TrimSpace(in.SSLMode)
	if mode == "" {
		mode = "prefer"
	}
	if !sslModes[mode] {
		return "", errors.New("SSL 方式只能是 disable、prefer、require、verify-ca、verify-full 之一")
	}
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(strings.TrimSpace(in.User), in.Password),
		Host:     net.JoinHostPort(host, strconv.Itoa(port)),
		Path:     "/" + strings.TrimSpace(in.Database),
		RawQuery: url.Values{"sslmode": {mode}}.Encode(),
	}
	if in.Password == "" {
		u.User = url.User(strings.TrimSpace(in.User))
	}
	conn := u.String()
	if _, err := Describe(conn); err != nil {
		return "", err
	}
	return conn, nil
}
