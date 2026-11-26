package protocol

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

// JoinURL appends pathSuffix to baseURL, deduping any overlap so that
// configuring BaseURL with the full official endpoint (e.g.
// "https://open.bigmodel.cn/api/paas/v4") does not produce a doubled path
// when the adapter appends "/api/paas/v4/chat/completions".
//
// Examples:
//
//	JoinURL("https://api.x.com",                  "/v1/chat/completions")
//	  → "https://api.x.com/v1/chat/completions"
//	JoinURL("https://api.x.com/v1/chat/completions", "/v1/chat/completions")
//	  → "https://api.x.com/v1/chat/completions"
//	JoinURL("https://my-proxy.com/llm-gw",        "/v1/chat/completions")
//	  → "https://my-proxy.com/llm-gw/v1/chat/completions" (proxy prefix preserved)
//
// Mirror: internal/upstream.joinAPIPath. Kept as a duplicate (rather than
// shared dep) until PR-4 cuts dispatch over and the legacy file is removed.
func JoinURL(baseURL, pathSuffix string) string {
	base := strings.TrimRight(baseURL, "/")
	suffix := pathSuffix
	if !strings.HasPrefix(suffix, "/") {
		suffix = "/" + suffix
	}
	segments := strings.Split(strings.TrimPrefix(suffix, "/"), "/")
	for i := len(segments); i > 0; i-- {
		prefix := "/" + strings.Join(segments[:i], "/")
		if cut, ok := strings.CutSuffix(base, prefix); ok {
			base = cut
			break
		}
	}
	return base + suffix
}

// StripBaseSuffix removes a known suffix from baseURL if present. Useful
// for protocols whose URL contains a variable segment that JoinURL can't
// dedupe by tail matching (Azure embeds the deployment ID in the path).
//
// Example:
//
//	StripBaseSuffix("https://x.openai.azure.com/openai", "/openai")
//	  → "https://x.openai.azure.com"
//	StripBaseSuffix("https://x.openai.azure.com",        "/openai")
//	  → "https://x.openai.azure.com"
//
// Mirror: internal/upstream.stripBaseSuffix.
func StripBaseSuffix(baseURL, suffix string) string {
	base := strings.TrimRight(baseURL, "/")
	if cut, ok := strings.CutSuffix(base, suffix); ok {
		base = cut
	}
	return base
}

type RequestTargetOptions struct {
	DefaultMethod        string
	DefaultPathPrefix    string
	DefaultPathTemplate  string
	DefaultQueryTemplate string
	StripBaseSuffix      string
	Vars                 map[string]string
}

// BuildRequestTarget assembles the outbound URL from the planner-stamped
// OutboundSpec plus protocol defaults. Protocol adapters supply only runtime
// variables; path/query shape stays data-driven by binding/spec templates.
func BuildRequestTarget(plan model.AttemptPlan, opts RequestTargetOptions) (string, string) {
	method := opts.DefaultMethod
	if method == "" {
		method = http.MethodPost
	}
	pathPrefix := opts.DefaultPathPrefix
	pathTemplate := opts.DefaultPathTemplate
	queryTemplate := opts.DefaultQueryTemplate
	if plan.OutboundSpec != nil {
		if plan.OutboundSpec.Method != "" {
			method = plan.OutboundSpec.Method
		}
		if plan.OutboundSpec.PathPrefix != "" {
			pathPrefix = plan.OutboundSpec.PathPrefix
		}
		if plan.OutboundSpec.PathTemplate != "" {
			pathTemplate = plan.OutboundSpec.PathTemplate
		}
		if plan.OutboundSpec.QueryTemplate != "" {
			queryTemplate = plan.OutboundSpec.QueryTemplate
		}
	}
	vars := map[string]string{
		"upstream_model": plan.UpstreamModel,
		"api_version":    plan.APIVersion,
	}
	for k, v := range opts.Vars {
		vars[k] = v
	}
	path := JoinURL(renderTemplate(pathPrefix, vars), renderTemplate(pathTemplate, vars))
	base := plan.BaseURL
	if opts.StripBaseSuffix != "" {
		base = StripBaseSuffix(base, opts.StripBaseSuffix)
	}
	target := JoinURL(base, path)
	if query := renderQueryTemplate(queryTemplate, vars); query != "" {
		target += "?" + query
	}
	return method, target
}

func renderTemplate(template string, vars map[string]string) string {
	out := template
	for k, v := range vars {
		out = strings.ReplaceAll(out, "{"+k+"}", v)
	}
	return out
}

func renderQueryTemplate(template string, vars map[string]string) string {
	template = strings.TrimPrefix(strings.TrimSpace(template), "?")
	if template == "" {
		return ""
	}
	values := url.Values{}
	for _, part := range strings.Split(template, "&") {
		if part == "" {
			continue
		}
		key, value, _ := strings.Cut(part, "=")
		key = renderTemplate(key, vars)
		value = renderTemplate(value, vars)
		values.Add(key, value)
	}
	return values.Encode()
}

// ZhipuJWT signs an HS256 JWT per the智谱 (Zhipu / GLM) authentication
// spec for keys in the "id.secret" format. Used by both chat and embed
// adapters when the API key contains exactly one "." separator.
//
// Spec reference: https://docs.bigmodel.cn/cn/guide/develop/http/auth
// Header:    {"alg":"HS256","sign_type":"SIGN"}
// Payload:   {"api_key":id, "exp": now+3600s_ms, "timestamp": now_ms}
// Signature: HMAC-SHA256(headerB64 + "." + payloadB64, secret)
//
// Tokens are regenerated per request (no caching) — JWT generation is
// cheap enough and the 1-hour exp leaves ample skew tolerance.
func ZhipuJWT(apiKey string) (string, error) {
	parts := strings.SplitN(apiKey, ".", 2)
	if len(parts) != 2 {
		return "", fmt.Errorf("invalid zhipu api key format, expected 'id.secret'")
	}
	id, secret := parts[0], parts[1]

	now := time.Now().UnixMilli()
	exp := now + 3600*1000

	header := map[string]any{"alg": "HS256", "sign_type": "SIGN"}
	headerJSON, _ := json.Marshal(header)
	headerB64 := base64.RawURLEncoding.EncodeToString(headerJSON)

	payload := map[string]any{"api_key": id, "exp": exp, "timestamp": now}
	payloadJSON, _ := json.Marshal(payload)
	payloadB64 := base64.RawURLEncoding.EncodeToString(payloadJSON)

	signingInput := headerB64 + "." + payloadB64
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(signingInput))
	signature := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return signingInput + "." + signature, nil
}

// SSEDataPayload joins all `data:` lines in a single SSE event frame per
// the SSE spec — multiple `data:` lines are concatenated with "\n" between
// them. Returns (nil, false) when the frame has no data line at all.
//
// Mirror: internal/upstream.extractSSEDataPayload.
func SSEDataPayload(event []byte) ([]byte, bool) {
	lines := bytes.Split(event, []byte("\n"))
	var payload bytes.Buffer
	found := false
	for _, raw := range lines {
		line := bytes.TrimRight(raw, "\r")
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		data := line[len("data:"):]
		if len(data) > 0 && data[0] == ' ' {
			data = data[1:]
		}
		if found {
			payload.WriteByte('\n')
		}
		payload.Write(data)
		found = true
	}
	if !found {
		return nil, false
	}
	return payload.Bytes(), true
}
