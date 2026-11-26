package chat

import (
	"bytes"
	"net/http"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/upstream/protocol"
)

// Doubao implements protocol.ChatAdapter for ByteDance Volcano Ark
// (豆包) chat-completion protocol.
//
// Wire-level shape:
//   - URL: `{baseURL}/api/v3/chat/completions` (NOT /v1/chat/completions)
//   - Auth: `Authorization: Bearer <key>` only — Doubao doesn't expose
//     an x-api-key variant in the official SDK
//   - Body + response + SSE stream: byte-for-byte OpenAI-compatible
//
// Because the wire shape is OpenAI ON THE WIRE for body / response / SSE
// — only URL and auth diverge — this struct delegates all response-side
// parsing to an embedded *OpenAI. Doing it this way keeps the "one
// concrete adapter per protocol" pattern (chat.Doubao IS a full
// protocol.ChatAdapter) while avoiding 100+ lines of duplicated
// response-parsing code.
//
// Issue ref: docs/2026-05-17-adapter-architecture-refactor.md.
type Doubao struct {
	// Embedded for method promotion: ParseResponse / ParseSSEEvent /
	// ParseSSEEvents (and the ParseEvent / ParseEvents legacy aliases)
	// come from OpenAI without us re-declaring them. Name(), BuildRequest,
	// BuildRequestRaw are overridden below.
	*OpenAI
}

func NewDoubao() *Doubao { return &Doubao{OpenAI: NewOpenAI()} }

var (
	_ protocol.ChatAdapter        = (*Doubao)(nil)
	_ protocol.RawChatPassthrough = (*Doubao)(nil)
	_ protocol.MultiChat          = (*Doubao)(nil)
)

func (a *Doubao) Name() string { return "doubao_ark_chat" }

func (a *Doubao) BuildRequest(plan model.AttemptPlan, std *model.StandardRequest) (*http.Request, error) {
	body, err := translatedChatRequestBody(plan, std, bindingspec.TranslatorStandardToOpenAI)
	if err != nil {
		return nil, err
	}
	return a.BuildRequestRaw(plan, body)
}

func (a *Doubao) BuildRequestRaw(plan model.AttemptPlan, body []byte) (*http.Request, error) {
	method, url := doubaoRequestTarget(plan)
	req, err := http.NewRequest(method, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+plan.APIKey)
	return req, nil
}

func doubaoRequestTarget(plan model.AttemptPlan) (string, string) {
	return protocol.BuildRequestTarget(plan, protocol.RequestTargetOptions{
		DefaultMethod:       http.MethodPost,
		DefaultPathTemplate: "/api/v3/chat/completions",
	})
}
