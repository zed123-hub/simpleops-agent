package app

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/config"
)

// HTTP 服务的超时：读请求头、空闲连接有时限；不设整体读超时和写超时（会误伤要等模型的接口和逐字推送的回答）。
func TestHTTPServerTimeouts(t *testing.T) {
	s := newHTTPServer(&config.Config{Server: config.ServerConfig{Listen: "127.0.0.1:0"}}, http.NotFoundHandler())
	if s.ReadHeaderTimeout != readHeaderTimeout || s.IdleTimeout != idleTimeout || s.MaxHeaderBytes != maxHeaderBytes {
		t.Fatalf("读请求头、空闲超时没设：%+v", s)
	}
	if s.ReadTimeout != 0 || s.WriteTimeout != 0 {
		t.Fatalf("不能设整体读超时和写超时：read=%s write=%s", s.ReadTimeout, s.WriteTimeout)
	}
}

// 配了 server.tls 就用 HTTPS 提供服务。
func TestServeTLS(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := writeSelfSigned(t, dir)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()

	cfg := &config.Config{Server: config.ServerConfig{Listen: addr, TLS: config.TLSConfig{CertFile: certFile, KeyFile: keyFile}}}
	server := newHTTPServer(cfg, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok"))
	}))
	done := make(chan error, 1)
	go func() { done <- serve(cfg, server) }()
	defer func() {
		server.Close()
		if err := <-done; err != nil {
			t.Errorf("正常停止时 serve 应返回 nil：%v", err)
		}
	}()

	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	var resp *http.Response
	for i := 0; i < 50; i++ { // 等服务起来
		if resp, err = client.Get("https://" + addr + "/"); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("HTTPS 请求失败：%v", err)
	}
	resp.Body.Close()
	if resp.TLS == nil || scheme(cfg) != "https" {
		t.Fatal("应该走 HTTPS")
	}
}

// writeSelfSigned 生成一张给 127.0.0.1 的自签证书。
func writeSelfSigned(t *testing.T, dir string) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "simpleops-test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, _ := x509.MarshalECPrivateKey(key)
	certFile, keyFile := filepath.Join(dir, "server.crt"), filepath.Join(dir, "server.key")
	os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600)
	os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600)
	return certFile, keyFile
}
