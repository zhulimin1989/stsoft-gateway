package upstream

import (
	"net/http"
	"sort"
	"strings"

	"github.com/tokenplatform/gateway/internal/model"
)

func captureProviderResponseMeta(headers http.Header, rc *model.RequestContext) map[string]string {
	selected := make(map[string]string)
	if rc == nil {
		return selected
	}

	// Request identity precedence is a wire contract, not an accident of Go
	// map iteration order. Anthropic-compatible providers may return all three
	// aliases (and some proxies add X-Request-Id on top of the provider's own
	// ID). Prefer the most protocol-specific value while retaining every
	// candidate in ProviderResponseHeaders for later forensic matching.
	requestIDHeaders := []string{
		"Anthropic-Request-Id",
		"Request-Id",
		"X-Request-Id",
	}
	for _, name := range requestIDHeaders {
		values := headerValuesCaseInsensitive(headers, name)
		if len(values) == 0 {
			continue
		}
		value := strings.Join(values, ", ")
		selected[http.CanonicalHeaderKey(name)] = value
		if rc.UpstreamRequestID == "" {
			rc.UpstreamRequestID = values[0]
		}
	}

	for key := range headers {
		value := headers.Get(key)
		lower := strings.ToLower(key)
		switch {
		case lower == "retry-after":
			selected[key] = value
		case strings.HasPrefix(lower, "x-ratelimit-"):
			selected[key] = value
		}
	}

	if len(selected) == 0 {
		return nil
	}
	rc.ProviderResponseHeaders = selected
	return selected
}

// headerValuesCaseInsensitive reads a logical HTTP header even when a test,
// proxy adapter, or non-net/http caller constructed Header with non-canonical
// key casing. Matching physical keys are sorted so malformed duplicate casing
// still yields deterministic precedence. Empty values are not identity facts.
func headerValuesCaseInsensitive(headers http.Header, name string) []string {
	type physicalHeader struct {
		key    string
		values []string
	}
	matches := make([]physicalHeader, 0, 1)
	for key, values := range headers {
		if strings.EqualFold(key, name) {
			matches = append(matches, physicalHeader{key: key, values: values})
		}
	}
	sort.Slice(matches, func(i, j int) bool { return matches[i].key < matches[j].key })

	var out []string
	for _, match := range matches {
		for _, value := range match.values {
			if value = strings.TrimSpace(value); value != "" {
				out = append(out, value)
			}
		}
	}
	return out
}
