package config

import (
	"os"
	"path/filepath"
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
