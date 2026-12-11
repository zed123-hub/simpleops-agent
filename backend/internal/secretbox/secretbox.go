// Package secretbox 负责把 API Key 这类短文本加密后存进数据库（对话模型、向量模型、重排模型的 key 都用它）。
package secretbox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// 为什么要加密？数据库可能被备份、拷走；只要密钥文件 secret.key 不跟着走，
// 拿到数据库的人也看不到 key。密钥文件在数据目录里，权限 600，第一次用到时自动生成。

// keyFileName 是本机加密密钥的文件名（放在 data_dir 下）。
const keyFileName = "secret.key"

// Sealer 用 AES-256-GCM 加密和解密短文本。
type Sealer struct {
	aead cipher.AEAD
}

// New 读取（没有则生成）数据目录下的密钥文件。
func New(dataDir string) (*Sealer, error) {
	key, err := loadOrCreateKey(filepath.Join(dataDir, keyFileName))
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Sealer{aead: aead}, nil
}

// Seal 加密，结果是 base64(随机数 + 密文)。
func (s *Sealer) Seal(plain string) (string, error) {
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := s.aead.Seal(nonce, nonce, []byte(plain), nil)
	return base64.StdEncoding.EncodeToString(sealed), nil
}

// Open 解密 Seal 的结果。
func (s *Sealer) Open(encoded string) (string, error) {
	sealed, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(sealed) < s.aead.NonceSize() {
		return "", errors.New("加密内容已损坏")
	}
	nonce, ciphertext := sealed[:s.aead.NonceSize()], sealed[s.aead.NonceSize():]
	plain, err := s.aead.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", errors.New("解密失败（密钥文件 secret.key 可能被更换过，请在网页上重新填写 API Key）")
	}
	return string(plain), nil
}

// loadOrCreateKey 读取 32 字节的密钥文件，不存在时生成一个（权限 600）。
func loadOrCreateKey(path string) ([]byte, error) {
	key, err := os.ReadFile(path)
	if err == nil {
		if len(key) != 32 {
			return nil, fmt.Errorf("密钥文件 %s 长度不对", path)
		}
		return key, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("读取密钥文件失败：%w", err)
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("创建数据目录失败：%w", err)
	}
	key = make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	// O_EXCL：两个进程同时生成时只有一个能成功，另一个重新读取。
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return loadOrCreateKey(path)
	}
	if err != nil {
		return nil, fmt.Errorf("生成密钥文件失败：%w", err)
	}
	defer file.Close()
	if _, err := file.Write(key); err != nil {
		return nil, fmt.Errorf("写密钥文件失败：%w", err)
	}
	return key, nil
}
