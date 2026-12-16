package tools

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/zed123-hub/simpleops-agent/internal/connector/sshexec"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// startFakeSSH 起一个只认 clientKey 的 SSH 服务，exec 请求按 outputs 回答（退出码 0）。返回端口和主机指纹。
func startFakeSSH(t *testing.T, clientKey ssh.PublicKey, outputs map[string]string) (int, string) {
	t.Helper()
	_, hostPriv, _ := ed25519.GenerateKey(rand.Reader)
	signer, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
		if string(key.Marshal()) == string(clientKey.Marshal()) {
			return nil, nil
		}
		return nil, os.ErrPermission
	}}
	config.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				_, chans, reqs, err := ssh.NewServerConn(conn, config)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for nc := range chans {
					ch, requests, err := nc.Accept()
					if err != nil {
						continue
					}
					go func() {
						defer ch.Close()
						for req := range requests {
							if req.Type != "exec" {
								req.Reply(false, nil)
								continue
							}
							req.Reply(true, nil)
							ch.Write([]byte(outputs[string(req.Payload[4:])]))
							status := make([]byte, 4)
							binary.BigEndian.PutUint32(status, 0)
							ch.SendRequest("exit-status", false, status)
							return
						}
					}()
				}
			}()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, ssh.FingerprintSHA256(signer.PublicKey())
}

// 两个环境的 web 主机：配置除了环境名、主机名以外只有 timeout 不一样，比对只报 timeout。
func TestCompareEnvironmentsDiff(t *testing.T) {
	pair, _ := sshexec.GenerateKeyPair("test")
	clientSigner, _ := ssh.ParsePrivateKey([]byte(pair.PrivatePEM))
	keyPath := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(keyPath, []byte(pair.PrivatePEM), 0o600); err != nil {
		t.Fatal(err)
	}
	conf := func(env, timeout string) string {
		return fmt.Sprintf("server_name %s-web01.example;\nupstream app-%s;\nproxy_read_timeout %s;\naccess_log /var/log/%s.log;\n", env, env, timeout, env)
	}
	devPort, devFP := startFakeSSH(t, clientSigner.PublicKey(), map[string]string{"cat /etc/nginx/nginx.conf": conf("dev", "30s")})
	stgPort, stgFP := startFakeSSH(t, clientSigner.PublicKey(), map[string]string{"cat /etc/nginx/nginx.conf": conf("stg", "60s")})
	host := func(env string, port int, fp string) string {
		return fmt.Sprintf(`{"id": "web-01", "name": "%s-web01", "address": "127.0.0.1", "ssh": {"port": %d, "user": "ro", "auth_method": "private_key", "credential_ref": "file:%s", "host_key_fingerprint": %q}}`,
			env, port, keyPath, fp)
	}
	inv, err := inventory.Parse([]byte(fmt.Sprintf(`{"version": 1, "projects": [{"id": "demo", "name": "演示", "environments": [
	  {"id": "dev", "name": "开发环境", "timezone": "Asia/Tokyo", "hosts": [%s]},
	  {"id": "stg", "name": "预发环境", "timezone": "Asia/Tokyo", "hosts": [%s]}]}]}`, host("dev", devPort, devFP), host("stg", stgPort, stgFP))))
	if err != nil {
		t.Fatal(err)
	}
	recorder := evidence.NewRecorder()
	ts, err := Build(context.Background(), Deps{Inventory: inv, SSH: sshexec.NewExecutor(10*time.Second, 65536, 2)},
		Turn{Scope: inventory.Scope{ProjectID: "demo", Environment: "dev"}, Recorder: recorder})
	if err != nil {
		t.Fatal(err)
	}
	out := callTool(t, ts, NameCompareEnvironments, `{"command":"cat /etc/nginx/nginx.conf","targets":[{"environment":"dev","host_id":"web-01"},{"environment":"stg","host_id":"web-01"}],"title":"比较 nginx 配置"}`)
	raw, _ := json.Marshal(out.Data)
	var data struct {
		Diffs []compareDiff `json:"diffs"`
	}
	_ = json.Unmarshal(raw, &data)
	if out.Status != "ok" || len(out.EvidenceIDs) != 3 || len(data.Diffs) != 1 {
		t.Fatalf("比对结果不对：%+v", out)
	}
	if d := data.Diffs[0]; d.Same || d.ChangedLines != 2 || d.Diff != "- proxy_read_timeout 30s;\n+ proxy_read_timeout 60s;" {
		t.Fatalf("只应报 timeout 的差异：%+v", d)
	}
	items := recorder.All()
	var stgEvidence bool
	for _, it := range items {
		if it.Environment == "stg" && strings.Contains(it.Target, "demo/stg/web-01") {
			stgEvidence = true
		}
	}
	if !stgEvidence || !strings.Contains(items[len(items)-1].Summary, "1 台有差异") {
		t.Fatalf("证据不对：%+v", items)
	}
}
