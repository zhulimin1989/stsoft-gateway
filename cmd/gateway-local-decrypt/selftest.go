//go:build selftest

// Quick round-trip sanity check that this tool's decrypt path agrees with
// gateway's LocalKMSEncrypt — run once after edits, then delete (file is
// gated behind the `selftest` build tag so it never ships in `go build`).
//
//	go run -tags selftest ./cmd/gateway-local-decrypt
package main

import (
	"fmt"
	"os"

	"github.com/tokenplatform/gateway/internal/infra"
)

func init() {
	if len(os.Args) > 1 && os.Args[1] != "-test" {
		return // normal invocation, fall through to main()
	}
	const secret = "test-secret-please-do-not-use-in-production-12345"
	const plain = "sk-abcdef0123456789-vendor-key"
	ct, err := infra.LocalKMSEncrypt(secret, plain)
	if err != nil {
		fmt.Fprintln(os.Stderr, "encrypt:", err)
		os.Exit(1)
	}
	got, err := decryptLocalKMS(secret, "enc:"+ct)
	if err != nil {
		fmt.Fprintln(os.Stderr, "decrypt:", err)
		os.Exit(1)
	}
	if got != plain {
		fmt.Fprintf(os.Stderr, "MISMATCH want=%q got=%q\n", plain, got)
		os.Exit(1)
	}
	fmt.Println("SELFTEST OK — round-trip matches gateway LocalKMSEncrypt")
	os.Exit(0)
}
