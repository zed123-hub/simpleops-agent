package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// load 把一段 YAML 写进临时文件再读取。
func load(t *testing.T, text string) (*Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(path)
}

// dbSection 是最小的数据库设置（第五阶段起只支持 PostgreSQL，必须填连接串）。
const dbSection = "database:\n  url_ref: env:SIMPLEOPS_DATABASE_URL\n"

func TestDefaultsHaveNoNotices(t *testing.T) {
	cfg, err := load(t, "data_dir: data\n"+dbSection)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SSH.MaxConcurrentPerHost != 2 || cfg.SSH.CommandTimeoutSeconds != 30 {
		t.Fatalf("SSH 默认值不对: %+v", cfg.SSH)
	}
}

func TestDatabaseDefaults(t *testing.T) {
	cfg, err := load(t, dbSection)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Database.Mode != DatabaseExternal || cfg.Database.MaxOpenConns != 10 || cfg.Database.MaxIdleConns != 2 {
		t.Fatalf("数据库默认值不对: %+v", cfg.Database)
	}
}

// 官方文档默认开、默认从项目的 GitHub 仓库联网取；写了 enabled: false 就关掉。
func TestProductDocsDefaults(t *testing.T) {
	cfg, err := load(t, dbSection)
	if err != nil {
		t.Fatal(err)
	}
	pd := cfg.ProductDocs
	if !pd.Enabled || pd.BaseURL != defaultProductDocsURL || pd.LocalDir != "docs/manual" || pd.Offline || cfg.ProductDocsTimeout().Seconds() != 5 {
		t.Fatalf("官方文档默认值不对: %+v", pd)
	}
	cfg, err = load(t, dbSection+"\nproduct_docs:\n  enabled: false\n  timeout_seconds: 0\n")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ProductDocs.Enabled || cfg.ProductDocs.LocalDir != "docs/manual" || cfg.ProductDocsTimeout().Seconds() != 5 {
		t.Fatalf("enabled: false 应关掉，其余保持默认: %+v", cfg.ProductDocs)
	}
}

// 开发助手（Beta）不写就是打开；写了 enabled: false 才关掉。
func TestDevAssistantSwitch(t *testing.T) {
	cfg, err := load(t, dbSection)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.DevAssistant.On() {
		t.Fatal("没写 dev_assistant 时应默认打开")
	}
	cfg, err = load(t, dbSection+"\ndev_assistant:\n  enabled: false\n")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DevAssistant.On() {
		t.Fatal("enabled: false 应关掉开发助手")
	}
}

// TestShippedConfigsLoad 确认随代码发布的三份配置（开发示例、安装包模板、容器模板）都能通过校验。
func TestShippedConfigsLoad(t *testing.T) {
	for _, path := range []string{"../../../configs/config.example.yaml", "../../../configs/config.default.yaml", "../../../deploy/docker/config.yaml"} {
		cfg, err := Load(path)
		if err != nil {
			t.Errorf("%s 加载失败: %v", path, err)
			continue
		}
		if cfg.Database.URLRef == "" {
			t.Errorf("%s 没有 database.url_ref", path)
		}
	}
}

// 没有安装令牌只能监听本机；对外监听必须配令牌。
func TestCheckListenToken(t *testing.T) {
	cases := []struct {
		listen   string
		hasToken bool
		ok       bool
	}{
		{"127.0.0.1:18800", false, true},
		{"127.8.0.1:18800", false, true},
		{"[::1]:18800", false, true},
		{"localhost:18800", false, true},
		{"LocalHost:18800", false, true},
		{"0.0.0.0:18800", false, false},
		{":18800", false, false},
		{"[::]:18800", false, false},
		{"192.0.2.10:18800", false, false},
		{"myhost:18800", false, false},
		{"18800", false, false},
		{"0.0.0.0:18800", true, true},
		{":18800", true, true},
	}
	for _, c := range cases {
		err := CheckListenToken(c.listen, c.hasToken)
		if (err == nil) != c.ok {
			t.Errorf("listen=%q token=%v：期望通过=%v，得到 %v", c.listen, c.hasToken, c.ok, err)
		}
	}
}

// server.trusted_proxies 只收 IP 或网段。
func TestTrustedProxiesValidation(t *testing.T) {
	for _, p := range []string{"127.0.0.1", "10.0.0.0/24", "::1", "fd00::/8"} {
		if !validProxy(p) {
			t.Fatalf("%s 应该算合法", p)
		}
	}
	for _, p := range []string{"", "nginx", "10.0.0.0/33", "10.0.0.1:80"} {
		if validProxy(p) {
			t.Fatalf("%q 不应该算合法", p)
		}
	}
}

// rc.8 的上限默认值：页面关掉后 50 轮 / 30 万 token，本地模型 10 分钟或 100 万 token 提醒，故障调查 30 万 token。
func TestUnattendedDefaults(t *testing.T) {
	cfg, err := load(t, dbSection)
	if err != nil {
		t.Fatal(err)
	}
	if u := cfg.Agent.Unattended; u.MaxIterations != 50 || u.MaxTokens != DefaultMaxTokens {
		t.Fatalf("页面关掉后的上限默认值不对：%+v", u)
	}
	if n := cfg.Agent.LocalModelNotice; n.Minutes != 10 || n.Tokens != 1000000 || cfg.LocalNoticeAfter().Minutes() != 10 {
		t.Fatalf("本地模型提醒线默认值不对：%+v", n)
	}
	if cfg.Incidents.MaxTokens != DefaultMaxTokens {
		t.Fatalf("故障调查默认 token 上限应为 %d，得到 %d", DefaultMaxTokens, cfg.Incidents.MaxTokens)
	}
	if cfg.Server.TLS.Enabled() {
		t.Fatal("默认不开 HTTPS")
	}
}

// 写错的上限和只填一半的证书，启动时就报错。
func TestLimitAndTLSValidation(t *testing.T) {
	bad := map[string]string{
		"页面关掉后的轮数是负数": "agent:\n  unattended:\n    max_iterations: -1\n",
		"提醒线是负数":      "agent:\n  local_model_notice:\n    tokens: -5\n",
		"证书只填一项":      "server:\n  tls:\n    cert_file: /etc/x.crt\n",
	}
	for name, text := range bad {
		if _, err := load(t, dbSection+text); err == nil {
			t.Errorf("%s：应该报错", name)
		}
	}
	cfg, err := load(t, dbSection+"server:\n  tls:\n    cert_file: /etc/x.crt\n    key_file: /etc/x.key\n")
	if err != nil || !cfg.Server.TLS.Enabled() {
		t.Fatalf("两项都填应开 HTTPS：%v", err)
	}
	cfg, err = load(t, dbSection+"agent:\n  unattended:\n    max_iterations: 0\n    max_tokens: 0\n")
	if err != nil || cfg.Agent.Unattended.MaxIterations != 0 {
		t.Fatalf("写 0 表示不限这一项，应能启动、不被默认值盖掉：%v %+v", err, cfg.Agent.Unattended)
	}
}

// ssh.credential_paths：本站额外的凭据路径。写错时启动报错并指出是哪一项。
func TestCredentialPathsValidation(t *testing.T) {
	cfg, err := load(t, dbSection+"ssh:\n  credential_paths:\n    - /opt/app/conf/prod\n    - /srv/keys/master.txt\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.SSH.CredentialPaths) != 2 || cfg.SSH.CredentialPaths[0] != "/opt/app/conf/prod" {
		t.Fatalf("credential_paths 没读进来：%+v", cfg.SSH.CredentialPaths)
	}
	bad := map[string]string{
		"相对路径":   "opt/app/conf",
		"带通配符":   "/opt/app/*.yml",
		"波浪线":    "~/.config/app",
		"空字符串":   "\"\"",
		"只写一个 /": "/",
		"前面有空格":  "\" /opt/app/conf\"",
		"后面有空格":  "\"/opt/app/conf \"",
		"带控制字符":  "\"/opt/app\\tconf\"",
	}
	for name, value := range bad {
		_, err := load(t, dbSection+"ssh:\n  credential_paths:\n    - /ok/path\n    - "+value+"\n")
		if err == nil {
			t.Errorf("%s（%s）：应该报错", name, value)
			continue
		}
		if !strings.Contains(err.Error(), "ssh.credential_paths 第 2 项") {
			t.Errorf("%s：报错要指出是第几项，实际：%v", name, err)
		}
	}
	// ~ 只有写在开头才会被 shell 展开；路径中间的 ~ 是普通字符，可以登记。
	if _, err := load(t, dbSection+"ssh:\n  credential_paths:\n    - /srv/backup~old/keys\n"); err != nil {
		t.Errorf("路径中间的 ~ 应该可以登记：%v", err)
	}
}
