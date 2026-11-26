package response

import "github.com/tokenplatform/gateway/internal/model"

// ResponseFormatter converts a StandardResponse into the client's inbound protocol format.
// The format depends on which endpoint the client called, NOT which provider served the request.
// Design ref: token运营平台-网关架构设计.md Layer 6 — 响应格式取决于入站协议
type ResponseFormatter interface {
	// FormatResponse converts a non-streaming StandardResponse to client format bytes.
	FormatResponse(std *model.StandardResponse) ([]byte, error)
	// FormatEvent converts an internal stream event to client format bytes
	// (including "data: " prefix and newlines when applicable).
	FormatEvent(event *model.StandardStreamEvent) ([]byte, error)
	// ContentType returns the response Content-Type header.
	ContentType() string
	// Name returns the formatter name.
	Name() string
}

// FormatterRegistry maps response contracts to formatters.
type FormatterRegistry struct {
	formatters map[string]ResponseFormatter
}

func NewFormatterRegistry() *FormatterRegistry {
	return &FormatterRegistry{formatters: make(map[string]ResponseFormatter)}
}

func (r *FormatterRegistry) Register(contract string, f ResponseFormatter) {
	if contract == "" {
		panic("response: formatter contract must not be empty")
	}
	if f == nil {
		panic("response: formatter must not be nil")
	}
	if _, exists := r.formatters[contract]; exists {
		panic("response: duplicate formatter contract: " + contract)
	}
	r.formatters[contract] = f
}

func (r *FormatterRegistry) Get(contract string) ResponseFormatter {
	return r.formatters[contract]
}
