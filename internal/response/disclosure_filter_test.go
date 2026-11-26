package response

import "testing"

// Test-Audit-Findings #15: the empty-body upstream error path in
// responder.go (responder.go:189) calls anonymizeUpstreamErrorMessage to
// strip URL/IP/port from net/http error strings before they reach the
// customer. The function is also the canonical place to map low-level
// transport errors to stable customer-facing phrasings — both of these
// are supply-chain leakage surfaces that need to be pinned.
//
// Inputs intentionally include the full noisy `Post "http://1.2.3.4:80/path":
// XYZ` shape that net/http produces; the test asserts the output is the
// stable, leak-free phrasing and never carries the raw input through.

func TestAnonymizeUpstreamErrorMessage_Timeout(t *testing.T) {
	for _, raw := range []string{
		`Post "http://18.141.210.162:3000/api/v1/chat/completions": context deadline exceeded`,
		`net/http: request canceled (Client.Timeout exceeded while awaiting headers)`,
	} {
		got := anonymizeUpstreamErrorMessage(raw, 504)
		if got != "Upstream request timed out" {
			t.Fatalf("raw=%q want stable timeout phrasing, got %q", raw, got)
		}
		assertNoLeak(t, raw, got)
	}
}

func TestAnonymizeUpstreamErrorMessage_ConnectionRefused(t *testing.T) {
	raw := `Post "http://gw.internal:8080/v1": dial tcp 10.0.5.7:8080: connect: connection refused`
	got := anonymizeUpstreamErrorMessage(raw, 502)
	if got != "Upstream connection refused" {
		t.Fatalf("want stable connection-refused phrasing, got %q", got)
	}
	assertNoLeak(t, raw, got)
}

func TestAnonymizeUpstreamErrorMessage_NoSuchHost(t *testing.T) {
	raw := `Post "https://nonexistent.example.com/v1": dial tcp: lookup nonexistent.example.com: no such host`
	got := anonymizeUpstreamErrorMessage(raw, 502)
	if got != "Upstream host unreachable" {
		t.Fatalf("want stable host-unreachable phrasing, got %q", got)
	}
	assertNoLeak(t, raw, got)
}

func TestAnonymizeUpstreamErrorMessage_TLSHandshake(t *testing.T) {
	raw := `Post "https://api.example.com/v1": tls handshake failure`
	got := anonymizeUpstreamErrorMessage(raw, 502)
	if got != "Upstream TLS handshake failed" {
		t.Fatalf("want stable tls phrasing, got %q", got)
	}
	assertNoLeak(t, raw, got)
}

func TestAnonymizeUpstreamErrorMessage_EOF(t *testing.T) {
	raw := `Post "https://api.openai.com/v1/chat/completions": EOF`
	got := anonymizeUpstreamErrorMessage(raw, 502)
	if got != "Upstream closed connection unexpectedly" {
		t.Fatalf("want stable EOF phrasing, got %q", got)
	}
	assertNoLeak(t, raw, got)
}

func TestAnonymizeUpstreamErrorMessage_EmptyRaw_FallsToStatusText(t *testing.T) {
	got := anonymizeUpstreamErrorMessage("", 503)
	if got != "Upstream returned Service Unavailable" {
		t.Fatalf("want HTTP status fallback for empty raw, got %q", got)
	}
}

func TestAnonymizeUpstreamErrorMessage_GenericFallback_NeverLeaksRaw(t *testing.T) {
	// A net/http error with no matching keyword — generic fallback path.
	// Critical assertion: the raw URL must NOT appear in the output, or
	// resale-mode customers would see provider IPs / hostnames.
	raw := `Post "http://192.168.99.250:9090/v1/messages": some-novel-unknown-error`
	got := anonymizeUpstreamErrorMessage(raw, 502)
	if got != "Upstream request failed" {
		t.Fatalf("want generic fallback phrasing, got %q", got)
	}
	assertNoLeak(t, raw, got)
}

// assertNoLeak verifies the anonymized output carries no fragment of the
// raw upstream error that could fingerprint the supply chain (URL host,
// IP, port, internal hostnames). The whitelist tokens are the deliberate
// stable phrasings we test for; anything beyond that signals leakage.
func assertNoLeak(t *testing.T, raw, anonymized string) {
	t.Helper()
	leaks := []string{
		"192.168.", "10.0.", "18.141.", "172.", // IP fragments
		"gw.internal", "api.openai.com", "api.example.com", "nonexistent.example.com",
		"8080", "9090", "3000", // port fragments
		"Post ", `://`, // net/http error scaffold
	}
	for _, frag := range leaks {
		if contains(anonymized, frag) {
			t.Fatalf("anonymized output leaked fragment %q from raw %q: result=%q",
				frag, raw, anonymized)
		}
	}
}

func contains(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}
