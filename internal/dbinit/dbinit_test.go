package dbinit

import (
	"context"
	"testing"
)

func TestValidIdent(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  bool
	}{
		{"plain", "tokenplatform", true},
		{"with_underscore", "tokenplatform_gateway", true},
		{"with_digits", "db_2026", true},
		{"upper", "TokenPlatform", true},
		{"empty", "", false},
		{"too_long", repeat("a", 64), false},
		{"exactly_63", repeat("a", 63), true},
		{"hyphen_rejected", "token-platform", false},
		{"dot_rejected", "token.platform", false},
		{"semicolon_injection", "platform;DROP TABLE x", false},
		{"quote_injection", `platform" CASCADE; --`, false},
		{"space_rejected", "token platform", false},
		{"unicode_rejected", "tokenplatfórm", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := validIdent(tc.input); got != tc.want {
				t.Errorf("validIdent(%q) = %v, want %v", tc.input, got, tc.want)
			}
		})
	}
}

func repeat(s string, n int) string {
	out := make([]byte, 0, len(s)*n)
	for i := 0; i < n; i++ {
		out = append(out, s...)
	}
	return string(out)
}

func TestEnsureDatabase_InvalidDSN(t *testing.T) {
	if err := EnsureDatabase(context.Background(), "not a url"); err == nil {
		t.Fatal("expected error for malformed dsn")
	}
}

func TestEnsureDatabase_DSNWithoutDatabase(t *testing.T) {
	// keyword/value DSN with no dbname — pgx.ParseConfig returns empty
	// Database; EnsureDatabase must refuse rather than CREATE "".
	err := EnsureDatabase(context.Background(),
		"host=127.0.0.1 port=5432 user=x password=y sslmode=disable")
	if err == nil {
		t.Fatal("expected error when DSN has no database name")
	}
}
