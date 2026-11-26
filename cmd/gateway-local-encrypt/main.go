// gateway-local-encrypt: 独立调试工具,本地复现 gateway 的 LocalKMSEncrypt
// (与 admin encryptGatewayLocalSecret 字节对齐)。
//
// 用法:
//
//	go run ./cmd/gateway-local-encrypt <plaintext> <secret>
//
// 成功:stdout 打印密文 (enc:local:<base64>),退出码 0。
// 失败:stderr 打印错误,退出码非 0。
//
// 算法对齐 internal/infra/local_kms.go 的 LocalKMSEncrypt;两边变更时
// 同步改这里(刻意保持自包含,方便丢到任意机器单文件 go run)。
package main

import (
	"crypto/aes"
	"crypto/cipher"
	crand "crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/crypto/hkdf"
)

const (
	localKMSOuterPrefix = "enc:"
	localKMSSubPrefix   = "local:"
	localKMSSalt        = "gw-vendor-key-v1"
	localKMSInfo        = "aes-256-gcm"
	localKMSNonceLen    = 12
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: gateway-local-encrypt <plaintext> <secret>")
		os.Exit(2)
	}
	plaintext := os.Args[1]
	secret := os.Args[2]

	ct, err := encryptLocalKMS(secret, plaintext)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(3)
	}
	fmt.Println(ct)
}

func encryptLocalKMS(secret, plaintext string) (string, error) {
	if secret == "" {
		return "", errors.New("empty secret")
	}
	derived := make([]byte, 32)
	r := hkdf.New(sha256.New, []byte(secret), []byte(localKMSSalt), []byte(localKMSInfo))
	if _, err := io.ReadFull(r, derived); err != nil {
		return "", fmt.Errorf("hkdf derive: %w", err)
	}
	block, err := aes.NewCipher(derived)
	if err != nil {
		return "", fmt.Errorf("aes cipher init: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("gcm init: %w", err)
	}
	nonce := make([]byte, localKMSNonceLen)
	if _, err := io.ReadFull(crand.Reader, nonce); err != nil {
		return "", fmt.Errorf("nonce: %w", err)
	}
	ct := gcm.Seal(nil, nonce, []byte(plaintext), nil)
	blob := append(append([]byte{}, nonce...), ct...)
	return localKMSOuterPrefix + localKMSSubPrefix + base64.StdEncoding.EncodeToString(blob), nil
}
