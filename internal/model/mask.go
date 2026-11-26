package model

// MaskAPIKey produces a short fingerprint of an API key safe to surface
// to operators / logs / events. Keeps the first and last few characters
// so the value can be matched against KMS records, while obscuring the
// middle.
//
// Sizing:
//   - "" → "" (no value to render)
//   - 1 char → input verbatim (front == back, nothing to mask)
//   - 2..8 chars → 1 prefix + "..." + 1 suffix (keeps front/back chars
//     for debugging — per ops feedback "至少保留前后一个字母")
//   - >8 chars → 4 prefix + "..." + 4 suffix (richer fingerprint for
//     production-shape keys like "sk-abcd...wxyz")
//
// Callers that need the *original* key for transport should keep it
// alongside; MaskAPIKey is for diagnostic surfacing only.
func MaskAPIKey(key string) string {
	n := len(key)
	switch {
	case n == 0:
		return ""
	case n == 1:
		return key
	case n <= 8:
		return key[:1] + "..." + key[n-1:]
	default:
		return key[:4] + "..." + key[n-4:]
	}
}
