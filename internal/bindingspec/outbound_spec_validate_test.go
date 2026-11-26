package bindingspec

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// TestOutboundSpec_FieldsValidatedAgainstEnums is the contract between
// model.OutboundSpec (plain strings, to avoid a model->bindingspec import
// cycle) and the bindingspec controlled enums: a well-formed spec uses only
// registered values, and the validators reject the wrong-namespace / not-
// chosen variants. This is where OutboundSpec's stringly-typed fields get
// their guarantee back.
func TestOutboundSpec_FieldsValidatedAgainstEnums(t *testing.T) {
	good := model.OutboundSpec{
		BindingName:      "openai-chat-to-glm",
		OutboundProtocol: OutboundGLM,
		PathPrefix:       "/api/paas/v4",
		Method:           "POST",
		PathTemplate:     "/chat/completions",
		AuthScheme:       AuthJWTOrBearer,
		TranslatorKey:    TranslatorPassthrough,
		FormatterKey:     "openai",
	}
	if !IsOutboundProtocol(good.OutboundProtocol) {
		t.Errorf("good OutboundProtocol %q rejected", good.OutboundProtocol)
	}
	if !IsAuthScheme(good.AuthScheme) {
		t.Errorf("good AuthScheme %q rejected", good.AuthScheme)
	}
	if !IsTranslator(good.TranslatorKey) {
		t.Errorf("good TranslatorKey %q rejected", good.TranslatorKey)
	}
	// Scalar fields round-trip (type sanity) — all 8 fields touched.
	if good.BindingName != "openai-chat-to-glm" || good.PathPrefix != "/api/paas/v4" ||
		good.Method != "POST" || good.PathTemplate != "/chat/completions" ||
		good.FormatterKey != "openai" {
		t.Errorf("OutboundSpec scalar fields lost: %+v", good)
	}

	// Wrong-namespace / not-chosen variants must be rejected.
	bad := model.OutboundSpec{
		OutboundProtocol: "responses",      // inbound protocol, not an outbound one
		AuthScheme:       "azure-api-key",  // §21.4.1 variant we did NOT pick
		TranslatorKey:    "standard_chat",  // §21.4.1 variant we did NOT pick
	}
	if IsOutboundProtocol(bad.OutboundProtocol) {
		t.Errorf("bad OutboundProtocol %q should be rejected", bad.OutboundProtocol)
	}
	if IsAuthScheme(bad.AuthScheme) {
		t.Errorf("bad AuthScheme %q should be rejected", bad.AuthScheme)
	}
	if IsTranslator(bad.TranslatorKey) {
		t.Errorf("bad TranslatorKey %q should be rejected", bad.TranslatorKey)
	}
}
