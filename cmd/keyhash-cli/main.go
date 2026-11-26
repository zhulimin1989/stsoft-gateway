// Command keyhash-cli prints the HMAC-SHA256 hash that the gateway
// uses to look up KeyMeta from a raw user API key.
//
// Usage:
//
//	go run ./cmd/keyhash-cli -secret <hmac-secret> -key <raw-key>
//	go run ./cmd/keyhash-cli -key tk-abc123        # reads secret from GATEWAY_HMAC_SECRET env
//
// Output: lowercase hex string (64 chars), one per line. No surrounding
// JSON / labels — pipe-friendly.
//
// This is a thin wrapper around internal/auth/keyhash.Compute so the
// algorithm is guaranteed to match production. If gateway boots with a
// different GATEWAY_HMAC_SECRET than what was used when issuing the key,
// the hashes will not match and lookups fail — use this tool to verify
// expected vs actual hash when debugging "Invalid API key" rejections.
//
// Security: the tool reads the raw key from -key flag and the secret
// from -secret or env. NEVER pass either via shell history if your
// terminal logs commands. The output (hash) is safe to log / share;
// raw inputs are NOT.
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/tokenplatform/gateway/internal/auth/keyhash"
)

func main() {
	secret := flag.String("secret", "", "HMAC secret (or read from GATEWAY_HMAC_SECRET env)")
	rawKey := flag.String("key", "", "raw user API key, e.g. tk-abc123")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "keyhash-cli: compute the gateway's HMAC-SHA256 lookup hash for a raw API key")
		fmt.Fprintln(os.Stderr, "")
		flag.PrintDefaults()
		fmt.Fprintln(os.Stderr, "")
		fmt.Fprintln(os.Stderr, "Examples:")
		fmt.Fprintln(os.Stderr, "  keyhash-cli -secret s3cr3t -key tk-abc123")
		fmt.Fprintln(os.Stderr, "  GATEWAY_HMAC_SECRET=s3cr3t keyhash-cli -key tk-abc123")
	}
	flag.Parse()

	resolvedSecret := strings.TrimSpace(*secret)
	if resolvedSecret == "" {
		resolvedSecret = strings.TrimSpace(os.Getenv("GATEWAY_HMAC_SECRET"))
	}
	if resolvedSecret == "" {
		fmt.Fprintln(os.Stderr, "error: HMAC secret required (use -secret or set GATEWAY_HMAC_SECRET)")
		os.Exit(2)
	}
	if strings.TrimSpace(*rawKey) == "" {
		fmt.Fprintln(os.Stderr, "error: -key is required")
		flag.Usage()
		os.Exit(2)
	}

	// Note: pass the key VERBATIM (no trim) — the gateway also passes the
	// raw header value as-is to keyhash.Compute. A trim here would diverge
	// from production behavior and produce a different hash for keys with
	// inadvertent leading/trailing whitespace.
	fmt.Println(keyhash.Compute(*rawKey, resolvedSecret))
}
