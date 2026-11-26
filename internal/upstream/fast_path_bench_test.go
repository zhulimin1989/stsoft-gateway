package upstream

import (
	"encoding/json"
	"testing"

	"github.com/tokenplatform/gateway/internal/convert"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

// makeBenchStandardRequest builds a representative OpenAI-shape request used
// by the standard-path benchmarks.
func makeBenchStandardRequest() *model.StandardRequest {
	temp := 0.7
	return &model.StandardRequest{
		Model: "gpt-4o",
		Messages: []model.StandardMessage{
			{Role: "system", Content: json.RawMessage(`"You are a helpful assistant."`)},
			{Role: "user", Content: json.RawMessage(`"Hello, how are you today? I'd like to talk about Go performance."`)},
			{Role: "assistant", Content: json.RawMessage(`"I'm doing well! Go has excellent runtime performance characteristics."`)},
			{Role: "user", Content: json.RawMessage(`"Tell me more about JSON processing benchmarks."`)},
		},
		MaxTokens:   1024,
		Temperature: &temp,
		Stream:      true,
	}
}

func makeBenchRawBody() []byte {
	std := makeBenchStandardRequest()
	body, _ := json.Marshal(std)
	return body
}

func makeBenchFastPathEligibleRawBody() []byte {
	std := makeBenchStandardRequest()
	std.MaxCompletionTokens = std.MaxTokens
	std.MaxTokens = 0
	body, _ := json.Marshal(std)
	return body
}

// BenchmarkStandardPath_OpenAI measures the cost of the standard path:
// convert.StandardToOpenAI(std) → bytes → http.Request.
func BenchmarkStandardPath_OpenAI(b *testing.B) {
	std := makeBenchStandardRequest()
	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		BaseURL:       "https://api.example.com",
		UpstreamModel: "gpt-4o-2024-08-06",
		APIKey:        "sk-test",
		AuthType:      "bearer",
	})
	a := chat.NewOpenAI()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		req, err := a.BuildRequest(plan, std)
		if err != nil {
			b.Fatal(err)
		}
		_ = req
	}
}

// BenchmarkFastPath_ZeroCopy measures the zero-copy fast path: forward
// rc.RawBody directly via BuildRequestRaw, no JSON work at all.
func BenchmarkFastPath_ZeroCopy(b *testing.B) {
	rawBody := makeBenchRawBody()
	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		BaseURL:       "https://api.example.com",
		UpstreamModel: "gpt-4o",
		APIKey:        "sk-test",
		AuthType:      "bearer",
	})
	a := chat.NewOpenAI()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		req, err := a.BuildRequestRaw(plan, rawBody)
		if err != nil {
			b.Fatal(err)
		}
		_ = req
	}
}

// BenchmarkConvertStandardToOpenAI isolates the JSON-marshal cost of the
// standard path (no HTTP wrapping), so we can attribute fast-path savings
// specifically to skipped JSON work.
func BenchmarkConvertStandardToOpenAI(b *testing.B) {
	std := makeBenchStandardRequest()
	opts := convert.Options{UpstreamModel: "gpt-4o-2024-08-06"}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		body, err := convert.StandardToOpenAI(std, opts)
		if err != nil {
			b.Fatal(err)
		}
		_ = body
	}
}

// BenchmarkCanZeroCopyPassthrough measures the eligibility check itself —
// it fires on every request (including the cross-protocol case where it
// returns false) so it must be cheap.
func BenchmarkCanZeroCopyPassthrough(b *testing.B) {
	policy := DefaultFastPathPolicy()
	rc := &model.RequestContext{
		InboundProtocol: "openai",
		RawBody:         makeBenchFastPathEligibleRawBody(),
		Hints:           model.RoutingHints{Model: "gpt-4o"},
	}
	plan := withOpenAIOutboundSpec(model.AttemptPlan{ProviderID: "openai", UpstreamModel: "gpt-4o"})

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = policy.CanZeroCopyPassthrough(rc, plan, "openai")
	}
}

// BenchmarkFastPath_RealisticDispatch measures the production-realistic cost
// of the fast path end-to-end: eligibility check + raw HTTP wrap. This is
// what the transport actually pays for every fast-path-eligible request.
func BenchmarkFastPath_RealisticDispatch(b *testing.B) {
	policy := DefaultFastPathPolicy()
	rc := &model.RequestContext{
		InboundProtocol: "openai",
		RawBody:         makeBenchFastPathEligibleRawBody(),
		Hints:           model.RoutingHints{Model: "gpt-4o"},
	}
	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       "https://api.example.com",
		UpstreamModel: "gpt-4o",
		APIKey:        "sk-test",
		AuthType:      "bearer",
	})
	a := chat.NewOpenAI()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if !policy.CanZeroCopyPassthrough(rc, plan, "openai") {
			b.Fatal("eligibility regressed")
		}
		req, err := a.BuildRequestRaw(plan, rc.RawBody)
		if err != nil {
			b.Fatal(err)
		}
		_ = req
	}
}
