// gateway-local-decrypt: 独立调试工具,本地复现 gateway 的 LocalKMSDecryptor。
//
// 用法:
//
//	go run ./cmd/gateway-local-decrypt <ciphertext> <secret>
//
// 成功:stdout 打印明文,退出码 0。
// 失败:stderr 打印错误,退出码非 0。
//
// 算法对齐 internal/infra/local_kms.go 的 LocalKMSDecryptor;两边变更时
// 同步改这里(刻意保持自包含,方便丢到任意机器单文件 go run)。
package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/crypto/hkdf"
)

const (
	localKMSOuterPrefix = "enc:"
	localKMSSubPrefix   = "local:"
	localKMSSalt        = "gw-vendor-key-v1"
	localKMSInfo        = "aes-256-gcm"
	localKMSNonceLen    = 12
	localKMSTagLen      = 16
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: gateway-local-decrypt <ciphertext> <secret>")
		os.Exit(2)
	}
	ciphertext := os.Args[1]
	secret := os.Args[2]

	plain, err := decryptLocalKMS(secret, ciphertext)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(3)
	}
	fmt.Println(plain)
}

func decryptLocalKMS(secret, ciphertext string) (string, error) {
	if secret == "" {
		return "", errors.New("empty secret")
	}
	payload := strings.TrimPrefix(ciphertext, localKMSOuterPrefix)
	if !strings.HasPrefix(payload, localKMSSubPrefix) {
		return "", fmt.Errorf("ciphertext missing 'local:' sub-prefix (head=%q) — not produced by LocalKMSDecryptor (likely AWS KMS blob or plaintext)", safeHead(ciphertext, 16))
	}
	payload = strings.TrimPrefix(payload, localKMSSubPrefix)

	blob, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return "", fmt.Errorf("base64 decode (payload_len=%d): %w", len(payload), err)
	}
	if len(blob) < localKMSNonceLen+localKMSTagLen {
		return "", fmt.Errorf("blob too short: got %d bytes, need >= %d (nonce+tag)", len(blob), localKMSNonceLen+localKMSTagLen)
	}
	nonce := blob[:localKMSNonceLen]
	ct := blob[localKMSNonceLen:]

	derived := make([]byte, 32) // AES-256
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
	plain, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		return "", fmt.Errorf("gcm open: %w (derived AES key does not match — secret almost certainly different from the one that encrypted this blob)", err)
	}
	return string(plain), nil
}

func safeHead(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
