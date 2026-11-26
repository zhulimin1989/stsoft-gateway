package auth

import "time"

func retryAfterMsFromReset(resetAt time.Time, fallbackMs int64) int64 {
	if !resetAt.IsZero() {
		if ms := time.Until(resetAt).Milliseconds(); ms > 0 {
			return ms
		}
	}
	if fallbackMs > 0 {
		return fallbackMs
	}
	return 0
}
